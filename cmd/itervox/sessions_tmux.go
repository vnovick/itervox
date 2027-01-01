package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/extsessions"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tmuxctl"
)

// Sessions panel, tmux control and "New session" (#178). Everything here
// runs on HTTP handler goroutines, never on the event loop; ownership of
// itervox's tmux sessions is event-loop state reached through the
// orchestrator's Reserve/Finish/EndTmuxSession events.
//
// Writing into a session itervox did not start is opt-in
// (sessions.tmux_control) and goes only through internal/tmuxctl. Before
// every write the pane is re-resolved: it must still exist and still host
// the session's CLI process, else pane_gone. Every write is audited with
// an slog line that names the session, pane, kind and size — never the
// text.

// maxWorkspaceFolders caps the workspaces "New session" offers.
const maxWorkspaceFolders = 50

// errNotControllable: no tmux pane itervox may control (mapped per
// endpoint: not_owned for messages, not_controllable otherwise).
var errNotControllable = errors.New("cmd/itervox: session not controllable")

// tmuxSessions backs the tmux endpoints of the Sessions API.
type tmuxSessions struct {
	orch *orchestrator.Orchestrator
	// tmux is shared with the detector (same server / socket).
	detect *tmuxDetector
	// control is sessions.tmux_control (read at startup).
	control bool
	// terminalWrite is sessions.terminal_write (#298, read at startup): an
	// admin may type into the live terminal.
	terminalWrite bool
	projectRoot   string
	workspaceRoot string
	agentCommand  string
	// processes lists the host's processes; nil uses SystemProcesses.
	processes func() ([]extsessions.Process, error)
	// lookPath resolves an agent CLI; nil uses exec.LookPath.
	lookPath func(string) (string, error)
	// guard prepares the guardrails of each session it starts (#204); nil
	// when guardrails are off.
	guard *tmuxGuardrails
	// isolation is agent.isolation, the default for a session without a
	// profile or whose profile sets none (#258); isolationDetect resolves
	// the sandbox mechanism, nil meaning agent.DetectIsolation.
	isolation       string
	isolationDetect func() (agent.IsolationMechanism, error)
	// allowWritableRepository is agent.isolation_allow_directory_mode: a
	// sandboxed session may start in a folder that holds a git repository
	// Itervox's own git may use (otherwise agent.PrepareIsolation refuses).
	allowWritableRepository bool
	// promptFile is agent.prompt_file: protected in a sandboxed session
	// like WORKFLOW.md (the prompt the daemon's runs get).
	promptFile string
	// permissionMode is agent.permission_mode, the mode for a session
	// whose profile sets none when it is set; empty keeps the interactive
	// default (sandbox).
	permissionMode string
	// egress is agent.egress: a session whose profile resolves to
	// allowlist is refused (sessionIsolation).
	egress string
	// stopWait is how long a graceful stop waits for the CLI to quit on
	// its interrupt (<= 0: defaultStopWait).
	stopWait time.Duration
}

func (t *tmuxSessions) tmux() tmuxctl.Client { return t.detect.client }

func (t *tmuxSessions) unavailable() error {
	return &server.TmuxUnavailableError{Hint: tmuxInstallHint()}
}

func (t *tmuxSessions) listProcesses() ([]extsessions.Process, error) {
	if t.processes != nil {
		return t.processes()
	}
	return extsessions.SystemProcesses()
}

// status is the "tmux" object of GET /api/v1/sessions.
func (t *tmuxSessions) status() server.TmuxStatusRow {
	st := t.detect.current()
	return server.TmuxStatusRow{Available: st.Available, Version: st.Version, InstallHint: tmuxInstallHint(), Control: t.control,
		Terminal: tmuxctl.AttachSupported, TerminalWrite: tmuxctl.AttachSupported && t.terminalWrite}
}

// attachCommand is what a terminal runs to attach to itervox's session id:
// it names the server when the sessions are not on the default one (a
// configured socket, or the tmux server the daemon itself runs in).
func (t *tmuxSessions) attachCommand(id string) string {
	if s := t.tmux().PrivateSocket(); s != "" {
		return "tmux -S " + shellQuote(s) + " attach -t " + id
	}
	return "tmux attach -t " + id
}

// decorate fills the tmux fields of the session rows.
func (t *tmuxSessions) decorate(rows []server.SessionRow, sessions []orchestrator.AgentSession) {
	available := t.detect.current().Available
	for i := range rows {
		s := sessions[i]
		if s.TmuxPane.ID != "" {
			rows[i].TmuxPane = &server.TmuxPaneRow{ID: s.TmuxPane.ID, Label: s.TmuxPane.Label}
		}
		switch {
		case s.Kind == orchestrator.SessionKindTmux:
			rows[i].Controllable = available
			rows[i].AttachCommand = t.attachCommand(s.ID)
		case s.Owner == orchestrator.SessionOwnerExternal:
			rows[i].Controllable = available && t.control && s.TmuxPane.ID != ""
		}
	}
}

// target re-resolves the pane of the session id for a write or capture.
// handled is false when id is neither one of itervox's tmux sessions nor
// a listed hand-started session.
func (t *tmuxSessions) target(ctx context.Context, id string) (pane tmuxctl.Pane, handled bool, err error) {
	if own, ok := t.orch.FindTmuxSession(id); ok {
		if !t.detect.refresh().Available {
			return pane, true, t.unavailable()
		}
		panes, err := t.tmux().ListPanes(ctx)
		if err != nil {
			return pane, true, fmt.Errorf("cmd/itervox: list tmux panes: %w", err)
		}
		if pane, ok = sessionPane(panes, own.ID); !ok {
			return pane, true, server.ErrPaneGone
		}
		return pane, true, nil
	}
	ext, ok := t.orch.TranscriptSession(id)
	if !ok {
		return pane, false, nil
	}
	if !t.control {
		return pane, true, errNotControllable
	}
	if !t.detect.refresh().Available {
		return pane, true, t.unavailable()
	}
	if ext.TmuxPane.ID == "" || ext.PID <= 0 {
		return pane, true, errNotControllable
	}
	panes, err := t.tmux().ListPanes(ctx)
	if err != nil {
		return pane, true, fmt.Errorf("cmd/itervox: list tmux panes: %w", err)
	}
	found := false
	for _, p := range panes {
		if p.ID == ext.TmuxPane.ID {
			pane, found = p, true
		}
	}
	if !found {
		return pane, true, server.ErrPaneGone
	}
	procs, err := t.listProcesses()
	if err != nil {
		return pane, true, server.ErrPaneGone // cannot prove the pane still runs it
	}
	proc, alive := extsessions.FindProcess(procs, ext.PID)
	if !alive || extsessions.ProcessBackend(proc) != ext.Backend ||
		!tmuxctl.HostsProcess(pane, ext.PID, extsessions.Ancestors(procs, ext.PID)) {
		return pane, true, server.ErrPaneGone
	}
	return pane, true, nil
}

// audit records one write into a pane: never its content.
func audit(id string, pane tmuxctl.Pane, kind string, size int) {
	slog.Info("sessions: tmux send", "session_id", id, "pane", pane.ID, "kind", kind, "bytes", size)
	metrics.TmuxSend(kind)
}

// sendText pastes text into the session's pane (Enter when submit).
func (t *tmuxSessions) sendText(id, text string, submit bool) (server.SessionMessageRow, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*tmuxctl.DefaultTimeout)
	defer cancel()
	pane, handled, err := t.target(ctx, id)
	if !handled {
		return server.SessionMessageRow{}, false, nil
	}
	if errors.Is(err, errNotControllable) {
		return server.SessionMessageRow{}, true, server.ErrSessionNotOwned
	}
	if err != nil {
		return server.SessionMessageRow{}, true, err
	}
	if err := t.tmux().SendText(ctx, pane.ID, text, submit); err != nil {
		return server.SessionMessageRow{}, true, tmuxWriteError(err)
	}
	audit(id, pane, "text", len(text))
	now := time.Now().UTC()
	return server.SessionMessageRow{ID: "tmux-" + shortID(), Text: text, Status: "delivered", Delivery: "tmux",
		QueuedAt: now, DeliveredAt: &now}, true, nil
}

// tmuxWriteError maps a tmux failure: a pane that vanished between the
// check and the write is pane_gone.
func tmuxWriteError(err error) error {
	if errors.Is(err, tmuxctl.ErrNoSuchPane) {
		return server.ErrPaneGone
	}
	return fmt.Errorf("cmd/itervox: tmux: %w", err)
}

// screen captures the session's pane.
func (t *tmuxSessions) screen(id string, lines int) (server.ScreenResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*tmuxctl.DefaultTimeout)
	defer cancel()
	pane, handled, err := t.target(ctx, id)
	switch {
	case !handled:
		return server.ScreenResponse{}, server.ErrSessionNotFound
	case errors.Is(err, errNotControllable):
		return server.ScreenResponse{}, server.ErrNotControllable
	case err != nil:
		return server.ScreenResponse{}, err
	}
	if lines <= 0 {
		lines = tmuxctl.DefaultCaptureLines
	}
	text, err := t.tmux().Capture(ctx, pane.ID, lines)
	if err != nil {
		return server.ScreenResponse{}, tmuxWriteError(err)
	}
	return server.ScreenResponse{ID: id, Pane: pane.ID, Label: pane.Label(), Text: text, Lines: lines,
		CapturedAt: time.Now().UTC()}, nil
}

// sendKey presses one allowlisted key in the session's pane.
func (t *tmuxSessions) sendKey(id, key string) error {
	if !tmuxctl.AllowedKey(key) {
		return server.ErrKeyNotAllowed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*tmuxctl.DefaultTimeout)
	defer cancel()
	pane, handled, err := t.target(ctx, id)
	switch {
	case !handled:
		return server.ErrSessionNotFound
	case errors.Is(err, errNotControllable):
		return server.ErrNotControllable
	case err != nil:
		return err
	}
	if err := t.tmux().SendKey(ctx, pane.ID, key); err != nil {
		return tmuxWriteError(err)
	}
	audit(id, pane, "key", len(key))
	return nil
}

// start runs an interactive agent CLI in a new tmux session.
func (t *tmuxSessions) start(req server.NewSessionRequest) (orchestrator.AgentSession, error) {
	if !t.detect.refresh().Available {
		return orchestrator.AgentSession{}, t.unavailable()
	}
	cwd, err := resolveSessionCwd(req.Cwd, t.projectRoot, t.workspaceRoot)
	if err != nil {
		return orchestrator.AgentSession{}, err
	}
	configured := t.agentCommand
	var profile config.AgentProfile
	if req.Profile != "" {
		p, ok := t.orch.AgentProfileCfg(req.Profile)
		if !ok {
			return orchestrator.AgentSession{}, server.ErrUnknownProfile
		}
		profile = p
		if p.Command != "" {
			configured = p.Command
		}
	}
	mode := sessionPermissionMode(profile.PermissionMode, t.permissionMode)
	lookPath := t.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	command, err := interactiveCommand(req.Backend, configured, mode, req.Prompt, lookPath)
	if err != nil {
		return orchestrator.AgentSession{}, &server.BadSessionRequestError{Field: "backend", Message: err.Error()}
	}
	// #258: the CLI runs in the profile's sandbox, like a dispatched run.
	// Refused, not started unconfined, when no sandbox works here.
	iso, err := t.sessionIsolation(profile, cwd)
	if err != nil {
		return orchestrator.AgentSession{}, &server.BadSessionRequestError{Field: "profile", Message: err.Error()}
	}
	s := orchestrator.TmuxSession{ID: "itervox-" + shortID(), Backend: req.Backend, Cwd: cwd, Profile: req.Profile}
	switch err := t.orch.ReserveTmuxSession(s); {
	case errors.Is(err, orchestrator.ErrTooManyTmuxSessions):
		return orchestrator.AgentSession{}, server.ErrTooManySessions
	case errors.Is(err, orchestrator.ErrBusy):
		return orchestrator.AgentSession{}, server.ErrBusy
	case err != nil:
		return orchestrator.AgentSession{}, fmt.Errorf("cmd/itervox: reserve tmux session: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*tmuxctl.DefaultTimeout)
	defer cancel()
	guarded := false
	if t.guard != nil { // #204: shims and the pre-push hook, as for dispatched runs
		if prefix, gerr := t.guard.prepare(ctx, s.ID, cwd); gerr != nil {
			slog.Warn("guardrails: cannot prepare a tmux session; it starts unguarded", "session_id", s.ID, "error", gerr)
		} else {
			command, guarded = prefix+command, true
		}
	}
	if command, err = agent.IsolateShellCommand(iso, command); err != nil { // #258
		t.orch.FinishTmuxSessionStart(s.ID, true)
		t.guard.release(s.ID)
		return orchestrator.AgentSession{}, fmt.Errorf("cmd/itervox: sandbox the tmux session: %w", err)
	}
	err = t.tmux().NewSession(ctx, s.ID, cwd, command)
	t.orch.FinishTmuxSessionStart(s.ID, err != nil)
	if err != nil {
		t.guard.release(s.ID)
		return orchestrator.AgentSession{}, fmt.Errorf("cmd/itervox: tmux new-session: %w", err)
	}
	t.tagSession(ctx, s, guarded)
	slog.Info("sessions: tmux session started", "session_id", s.ID, "backend", s.Backend, "cwd", cwd,
		"profile", s.Profile, "prompt_bytes", len(req.Prompt), "isolation", cmp.Or(iso.Name(), config.IsolationNone))
	return orchestrator.AgentSession{ID: s.ID, Owner: orchestrator.SessionOwnerItervox, Kind: orchestrator.SessionKindTmux,
		Backend: s.Backend, Cwd: cwd, Profile: s.Profile, Status: orchestrator.SessionStatusRunning, StartedAt: time.Now()}, nil
}

// sessionIsolation resolves the sandbox a session's profile asks for
// (#258): nil for isolation none, an error when no sandbox works here.
// The session's command line goes through agent.IsolateShellCommand.
//
// A profile with egress: allowlist is refused: a tmux session outlives any
// one request, and its proxy would have no owner to stop it. Refusing is
// fail closed; the session never starts with an open network.
func (t *tmuxSessions) sessionIsolation(profile config.AgentProfile, cwd string) (*agent.Isolation, error) {
	mode := config.ResolveIsolation(profile.Isolation, t.isolation)
	if mode == config.IsolationProcess && config.ResolveEgressMode(profile.Egress, t.egress) == config.EgressAllowlist {
		return nil, fmt.Errorf("%w: egress: allowlist is not supported for New session yet; use a profile with egress: off",
			agent.ErrIsolationUnavailable)
	}
	in := agent.RunIsolationInputs(cwd, t.workspaceRoot, t.projectRoot, profile)
	in.AllowWritableRepository = t.allowWritableRepository
	in.PromptFile = t.promptFile
	return agent.PrepareIsolation(mode, in, t.isolationDetect)
}

// kill kills one of itervox's tmux sessions at once (DELETE, the same as
// a force stop).
func (t *tmuxSessions) kill(id string) error {
	own, ok := t.orch.FindTmuxSession(id)
	if !ok {
		if _, ext := t.orch.TranscriptSession(id); ext {
			return server.ErrSessionNotOwned
		}
		return server.ErrSessionNotFound
	}
	if !t.detect.refresh().Available {
		return t.unavailable()
	}
	return t.killOwned(own, stopModeForce)
}

// options lists what "New session" offers: the project root, then the
// itervox workspaces (directories under workspace.root), and the profiles.
func (t *tmuxSessions) options() server.NewSessionOptions {
	opts := server.NewSessionOptions{ProjectRoot: t.projectRoot, Folders: []string{t.projectRoot}, Max: orchestrator.MaxTmuxSessions}
	if t.workspaceRoot != "" {
		if entries, err := os.ReadDir(t.workspaceRoot); err == nil {
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && len(opts.Folders) <= maxWorkspaceFolders {
					opts.Folders = append(opts.Folders, filepath.Join(t.workspaceRoot, e.Name()))
				}
			}
		}
	}
	for name := range t.orch.ProfilesCfg() {
		opts.Profiles = append(opts.Profiles, name)
	}
	sort.Strings(opts.Profiles)
	return opts
}

// resolveSessionCwd checks a "New session" folder: the project root (the
// default), a folder inside it, or an itervox workspace.
func resolveSessionCwd(cwd, projectRoot, workspaceRoot string) (string, error) {
	bad := func(msg string) error { return &server.BadSessionRequestError{Field: "cwd", Message: msg} }
	if cwd == "" {
		cwd = projectRoot
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(projectRoot, cwd)
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", bad("folder does not exist")
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", bad("not a folder")
	}
	for _, root := range []string{projectRoot, workspaceRoot} {
		if root == "" {
			continue
		}
		if r, err := filepath.EvalSymlinks(root); err == nil {
			root = r
		}
		if isWithin(real, root) {
			return real, nil
		}
	}
	return "", bad("the folder must be the project folder, a folder inside it, or an itervox workspace")
}

// sessionPermissionMode is the mode a New session's CLI launches with: the
// profile's permission_mode, else agent.permission_mode (projectMode), else
// sandbox — the interactive default, where a dispatched run's is bypass. It
// is one resolution (agent.ResolvePermissionMode) with sandbox as the
// built-in fallback, so an unknown profile value resolves like an empty
// one and never runs a session less confined than leaving it out.
func sessionPermissionMode(profileMode, projectMode string) agent.PermissionMode {
	if strings.TrimSpace(projectMode) == "" {
		projectMode = config.PermissionModeSandbox
	}
	return agent.ResolvePermissionMode(profileMode, projectMode)
}

// interactiveCommand builds the shell command tmux runs for a new session:
// the INTERACTIVE CLI (no -p, no stream-json), the configured command when
// its binary is the backend (keeping its own flags), else the backend's
// binary; the permission flags; and the first prompt as the positional
// argument. Everything we add is single-quoted.
func interactiveCommand(backend, configured string, mode agent.PermissionMode, prompt string, lookPath func(string) (string, error)) (string, error) {
	_, cmd := config.ParseBackendHint(configured)
	cmd = strings.TrimSpace(cmd)
	first := config.FirstCommandToken(cmd)
	if first == "" || filepath.Base(first) != backend {
		cmd, first = backend, backend
	}
	if _, err := lookPath(first); err != nil {
		return "", fmt.Errorf("%s was not found on the daemon's PATH", first)
	}
	var parts []string
	for _, f := range agent.InteractivePermissionFlags(backend, mode) {
		parts = append(parts, shellQuote(f))
	}
	if p := strings.TrimSpace(prompt); p != "" {
		parts = append(parts, shellQuote(p))
	}
	if len(parts) == 0 {
		return cmd, nil
	}
	tail := " " + strings.Join(parts, " ")
	// A `{ source ~/.nvm/nvm.sh; claude; }` command takes the flags after
	// its final command, as the runners do (config.SpliceAgentArgs).
	if spliced, err := config.SpliceAgentArgs(cmd, "", tail); err == nil {
		return spliced, nil
	}
	return cmd + tail, nil
}

// shellQuote single-quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shortID is 6 random hex characters.
func shortID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
