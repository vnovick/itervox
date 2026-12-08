package agent

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// omp session files: the spend the JSON stream does not carry.
//
// Ground truth: oh-my-pi 19.4.2. omp bills a session as `omp stats` does
// (packages/stats/src/parser.ts): every `message` entry with an id whose
// message is an assistant message (isAssistantMessage, parser.ts:86-93) and
// every `model_usage` entry with an id (isModelUsage, parser.ts:95-99,
// extractModelUsageStats parser.ts:411-450), in every `.jsonl` file of the
// session's tree (listSessionFiles parser.ts:1059-1076, which skips
// `.omp-gc-compress-*` scratch copies):
//
//   - the session file <sessions>/<bucket>/<timestamp>_<id>.jsonl
//     (docs/session.md "On-Disk Layout"), or <dir>/<timestamp>_<id>.jsonl
//     under --session-dir;
//   - its artifacts directory, the same path without `.jsonl`
//     (session-manager.ts:199-202 artifactsDirectoryFor), which holds each
//     task subagent's own session file <id>.jsonl (task/executor.ts:5130;
//     nested subagents under <id>/, the same rule applied to that file) and
//     the advisor/watchdog transcripts __advisor[.<slug>].jsonl
//     (docs/advisor-watchdog.md "Transcript persistence and observability").
//
// model_usage entries are the side model calls (title, compaction,
// judgments, …; docs/session.md "model_usage"), including the billed usage
// of an assistant turn omp discarded (purpose "discarded-turn",
// session-manager.ts:4535-4570). Both entry kinds carry the catalog Usage
// ({input, output, cacheRead, cacheWrite, totalTokens, cost: {…, total}}).
//
// The stream carries no entry ids, so its entries cannot be matched one by
// one. Instead the runner reads the tree's totals before and after the turn:
// their difference is everything omp billed during the turn — the stream's
// assistant messages and task results included — and the turn's spend is
// the larger of that and the stream's own sum, never their sum. Within the
// tree an entry is counted once by (id, timestamp): omp's fork copies keep
// both (parser.ts "Fork copies keep their entry ids").

const (
	// ompSessionMaxFileBytes caps how much of one session file is read.
	ompSessionMaxFileBytes = 64 << 20
	// ompSessionMaxFiles caps the files read from one session's tree.
	ompSessionMaxFiles = 256
	// ompSessionMaxDepth caps how deep the artifacts tree is walked.
	ompSessionMaxDepth = 8
)

// ompSessionIDPattern is what a session id must look like before it is put
// into a file name pattern (omp writes UUIDv7s; older ids are strings).
var ompSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)

// ompProfileName is omp's profile-name rule (packages/utils/src/dirs.ts
// PROFILE_NAME_RE); an invalid name falls back to the default profile.
var ompProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ompSessionsDir is omp's sessions directory as omp resolves it
// (packages/utils/src/dirs.ts DirResolver, getSessionsDir) from the agent's
// environment: <home>/.omp/agent/sessions, under
// <home>/.omp/profiles/<name>/agent for OMP_PROFILE (else PI_PROFILE),
// PI_CODING_AGENT_DIR/sessions for a relocated agent directory,
// PI_CONFIG_DIR in place of .omp, and $XDG_DATA_HOME/omp/sessions on Linux
// and macOS once that directory exists. The same resolution as the
// Sessions panel's discovery of hand-started omp sessions. A relative
// PI_CODING_AGENT_DIR is resolved against cwd, the agent's working
// directory (omp's path.resolve, dirs.ts:398); "" leaves it to the
// daemon's.
func ompSessionsDir(lookup func(string) (string, bool), home, goos, cwd string) string {
	env := func(k string) string { v, _ := lookup(k); return v }
	profile, set := lookup("OMP_PROFILE")
	if !set {
		profile = env("PI_PROFILE")
	}
	profile = strings.TrimSpace(profile)
	if profile == "default" || profile == "." || profile == ".." || strings.HasSuffix(profile, ".") ||
		!ompProfileName.MatchString(profile) {
		profile = ""
	}
	root := filepath.Join(home, cmp.Or(env("PI_CONFIG_DIR"), ".omp"))
	if profile != "" {
		root = filepath.Join(root, "profiles", profile)
	}
	defaultAgent := filepath.Join(root, "agent")
	agent := defaultAgent
	if d := env("PI_CODING_AGENT_DIR"); d != "" && profile == "" {
		if !filepath.IsAbs(d) && cwd != "" {
			d = filepath.Join(cwd, d)
		}
		if abs, err := filepath.Abs(d); err == nil {
			agent = abs
		}
	}
	if xdg := env("XDG_DATA_HOME"); xdg != "" && agent == defaultAgent && (goos == "linux" || goos == "darwin") {
		app := filepath.Join(xdg, "omp")
		if profile != "" {
			app = filepath.Join(app, "profiles", profile)
		}
		if st, err := os.Stat(app); err == nil && st.IsDir() {
			return filepath.Join(app, "sessions")
		}
	}
	return filepath.Join(agent, "sessions")
}

// ompSessionLocator finds a local turn's session file: where omp writes it
// given the agent's environment and the configured command's flags, and
// whether the daemon may read there.
type ompSessionLocator struct {
	lookup     func(string) (string, bool)
	home       string
	goos       string
	sessionDir string // --session-dir from the command ("" when none)
	noSession  bool   // --no-session: nothing is written
	workspace  string // the turn's cwd, for a relative --session-dir
	iso        *Isolation
}

// newOMPSessionLocator is the locator for a local turn of command in
// workspace: the daemon's environment with the run's RunEnv and the
// command's leading NAME=value assignments applied, as the agent gets it
// (a login shell profile's own exports are not seen).
func newOMPSessionLocator(ctx context.Context, command, workspace string) ompSessionLocator {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	runEnv := RunEnvFrom(ctx)
	for _, kv := range runEnv.Vars {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for _, k := range runEnv.Unset {
		delete(env, k)
	}
	cmd := parseOMPCommand(command)
	for _, kv := range cmd.assign {
		env[kv[0]] = kv[1]
	}
	l := ompSessionLocator{
		lookup:     func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		goos:       runtime.GOOS,
		workspace:  workspace,
		iso:        IsolationFrom(ctx),
		sessionDir: cmd.sessionDir,
		noSession:  cmd.noSession,
	}
	l.home = env["HOME"]
	if l.home == "" {
		l.home, _ = os.UserHomeDir()
	}
	return l
}

// ompCommand is what the configured command says about omp's session
// files: its leading NAME=value assignments, --session-dir, --no-session.
type ompCommand struct {
	assign     [][2]string
	sessionDir string
	noSession  bool
}

// parseOMPCommand reads the simple command that runs omp: the command
// itself, or the final simple command of a compound one (the one
// config.FirstCommandToken takes the program from). Its leading
// assignments are read as the shell applies them, an `env [-flags]
// [NAME=value…]` prefix and `exec` / `command` included.
func parseOMPCommand(command string) ompCommand {
	var c ompCommand
	fields := strings.Fields(command)
	i := 0
	if shape, err := config.ParseAgentCommand(command); err == nil && shape.Compound &&
		shape.ProgramEnd <= shape.ArgsAt && shape.ArgsAt <= len(command) {
		// Only the final simple command's words: back from its program
		// over the words that may precede a program.
		fields = strings.Fields(command[:shape.ArgsAt])
		prog := len(strings.Fields(command[:shape.ProgramEnd])) - 1
		i = max(prog, 0)
		for i > 0 && ompCommandPrefixWord(fields[i-1]) {
			i--
		}
		for i < prog && strings.HasPrefix(fields[i], "-") {
			i++ // an env flag cannot start the command
		}
	}
	afterEnv := false
	for ; i < len(fields); i++ {
		f := fields[i]
		if config.IsEnvAssignment(f) {
			k, v, _ := strings.Cut(f, "=")
			c.assign = append(c.assign, [2]string{k, unquoteSimple(v)})
			continue
		}
		if filepath.Base(f) == "env" {
			afterEnv = true
			continue
		}
		if (afterEnv && strings.HasPrefix(f, "-")) || f == "exec" || f == "command" {
			continue
		}
		break
	}
	for j := i; j < len(fields); j++ {
		switch f := fields[j]; {
		case f == "--no-session":
			c.noSession = true
		case f == "--session-dir" && j+1 < len(fields):
			c.sessionDir = unquoteSimple(fields[j+1])
		case strings.HasPrefix(f, "--session-dir="):
			c.sessionDir = unquoteSimple(strings.TrimPrefix(f, "--session-dir="))
		}
	}
	return c
}

// ompCommandPrefixWord reports whether w can precede the program in a
// simple command: an assignment, env and its flags, exec, command.
func ompCommandPrefixWord(w string) bool {
	return config.IsEnvAssignment(w) || filepath.Base(w) == "env" || w == "exec" || w == "command" || strings.HasPrefix(w, "-")
}

func unquoteSimple(v string) string {
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// sessionFile returns the session's file, "" when it cannot be located or
// may not be read.
func (l ompSessionLocator) sessionFile(id string) string {
	if l.noSession || !ompSessionIDPattern.MatchString(id) || l.home == "" {
		return ""
	}
	pattern := filepath.Join(ompSessionsDir(l.lookup, l.home, l.goos, l.workspace), "*", "*_"+id+".jsonl")
	if l.sessionDir != "" {
		dir := l.sessionDir
		if !filepath.IsAbs(dir) && l.workspace != "" {
			dir = filepath.Join(l.workspace, dir)
		}
		pattern = filepath.Join(dir, "*_"+id+".jsonl")
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return ""
	}
	var best string
	var bestMod int64
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if best == "" || st.ModTime().UnixNano() > bestMod {
			best, bestMod = m, st.ModTime().UnixNano()
		}
	}
	if best == "" || !l.readable(best) {
		return ""
	}
	return best
}

// readable reports whether the daemon reads path: always without a
// sandbox; under process isolation only inside a path the sandbox let the
// agent write (where omp could have written it) and outside every denied
// path.
func (l ompSessionLocator) readable(path string) bool {
	if l.iso == nil {
		return true
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	for _, d := range l.iso.Policy.Deny {
		if pathWithin(real, d) {
			return false
		}
	}
	for _, w := range l.iso.Policy.Write {
		if pathWithin(real, w) {
			return true
		}
	}
	return false
}

func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ompSessionTotals is the spend omp recorded in one session's tree.
type ompSessionTotals struct {
	cost      float64
	costKnown bool
	usage     UsageSnapshot
	files     int // files read
}

// readOMPSessionTotals sums the billed entries of the session file and its
// artifacts tree; ok is false when the session file itself cannot be
// opened. Missing, unreadable or partial artifact files contribute what
// could be read; it never writes.
func readOMPSessionTotals(sessionFile string) (t ompSessionTotals, ok bool) {
	if sessionFile == "" {
		return t, false
	}
	seen := map[string]bool{}
	if !t.addFile(sessionFile, seen) {
		return t, false
	}
	root := strings.TrimSuffix(sessionFile, ".jsonl")
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return filepath.SkipAll // no artifacts directory
			}
			return nil
		}
		if t.files >= ompSessionMaxFiles {
			return filepath.SkipAll
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			if path != root && (strings.HasPrefix(d.Name(), ".omp-gc-compress-") ||
				strings.Count(rel, string(filepath.Separator)) >= ompSessionMaxDepth) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".jsonl") && !strings.HasPrefix(d.Name(), ".") {
			t.addFile(path, seen)
		}
		return nil
	})
	return t, true
}

// ompSessionEntry is the part of a session entry read here.
type ompSessionEntry struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp json.RawMessage `json:"timestamp"`
	Usage     json.RawMessage `json:"usage"` // model_usage
	Message   *struct {
		Role  string          `json:"role"`
		Usage json.RawMessage `json:"usage"`
	} `json:"message"`
}

func (t *ompSessionTotals) addFile(path string, seen map[string]bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }() // read-only: nothing to flush
	t.files++
	t.addLines(io.LimitReader(f, ompSessionMaxFileBytes), seen)
	return true
}

// addLines adds the billed entries of a JSONL stream; a partial last line
// is skipped.
func (t *ompSessionTotals) addLines(in io.Reader, seen map[string]bool) {
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && err == nil { // a partial last line is skipped
			t.addLine(line, seen)
		}
		if err != nil {
			return
		}
	}
}

func (t *ompSessionTotals) addLine(line []byte, seen map[string]bool) {
	var e ompSessionEntry
	if json.Unmarshal(line, &e) != nil || e.ID == "" {
		return
	}
	var usage json.RawMessage
	switch {
	case e.Type == "model_usage":
		usage = e.Usage
	case e.Type == "message" && e.Message != nil && e.Message.Role == "assistant":
		usage = e.Message.Usage
	default:
		return
	}
	key := e.ID + "|" + string(e.Timestamp)
	if seen[key] {
		return
	}
	seen[key] = true
	s := ompUsageSpend(usage)
	if s == nil {
		return
	}
	if s.costKnown {
		t.cost += s.cost
		t.costKnown = true
	}
	t.usage.InputTokens += s.usage.InputTokens
	t.usage.CachedInputTokens += s.usage.CachedInputTokens
	t.usage.OutputTokens += s.usage.OutputTokens
}

// since is what the session recorded after before: t minus before, per
// field, never below zero (a rewrite can drop entries).
func (t ompSessionTotals) since(before ompSessionTotals) ompSessionTotals {
	d := ompSessionTotals{
		cost:      max(t.cost-before.cost, 0),
		costKnown: t.costKnown,
		files:     t.files,
	}
	d.usage.InputTokens = max(t.usage.InputTokens-before.usage.InputTokens, 0)
	d.usage.CachedInputTokens = max(t.usage.CachedInputTokens-before.usage.CachedInputTokens, 0)
	d.usage.OutputTokens = max(t.usage.OutputTokens-before.usage.OutputTokens, 0)
	return d
}

// ompTotalsReader reads a session tree's totals by session id: found is
// false when the session file does not exist (or may not be read), err is
// set when it exists but could not be read (locally: the session file
// would not open; artifact files are best effort, readOMPSessionTotals;
// over SSH: any failed, cut or oversized read).
type ompTotalsReader func(id string) (t ompSessionTotals, found bool, err error)

// errOMPSessionUnreadable reports a session file that could not be opened.
var errOMPSessionUnreadable = errors.New("omp: session file unreadable")

// localOMPTotals reads the tree on this machine (newOMPSessionLocator).
func localOMPTotals(loc ompSessionLocator) ompTotalsReader {
	return func(id string) (ompSessionTotals, bool, error) {
		file := loc.sessionFile(id)
		if file == "" {
			return ompSessionTotals{}, false, nil
		}
		t, ok := readOMPSessionTotals(file)
		if !ok {
			return t, true, errOMPSessionUnreadable
		}
		return t, true, nil
	}
}

// ompSessionSpend reads a turn's session tree before and after the turn:
// on this machine, or over SSH on the worker (omp_session_ssh.go).
type ompSessionSpend struct {
	read     ompTotalsReader
	resumeID string // the resumed session's id ("" for a fresh turn)
	before   ompSessionTotals
	usable   bool // before is a valid baseline
}

// beginOMPSessionSpend takes the baseline: the resumed session's totals,
// or zero for a fresh session.
func beginOMPSessionSpend(ctx context.Context, log Logger, sessionID *string, command, workspace, workerHost string) *ompSessionSpend {
	s := &ompSessionSpend{usable: true}
	if workerHost != "" {
		s.read = remoteOMPTotals(ctx, workerHost, command, workspace)
	} else {
		s.read = localOMPTotals(newOMPSessionLocator(ctx, command, workspace))
	}
	if sessionID == nil || *sessionID == "" {
		return s
	}
	s.resumeID = *sessionID
	before, found, err := s.read(s.resumeID)
	switch {
	case err != nil:
		log.Debug("omp: session files unreadable before the turn; counting the stream's spend only", "session_id", s.resumeID, "error", err)
		s.usable = false
	case !found:
		// omp starts a new session under this id: zero baseline.
	default:
		s.before = before
	}
	return s
}

// apply raises the turn's spend to what the session recorded during it,
// when that is more than the stream reported: the larger of the two, never
// their sum. streamCost/streamKnown are the stream's sum for the turn.
func (s *ompSessionSpend) apply(log Logger, result *TurnResult, streamCost float64, streamKnown bool) (float64, bool) {
	if s == nil || !s.usable || result.SessionID == "" {
		return streamCost, streamKnown
	}
	if s.resumeID != "" && result.SessionID != s.resumeID {
		// omp moved the session to a new id (another process held it):
		// the new file starts with a copy of the old one.
		log.Debug("omp: session id changed during the turn; counting the stream's spend only", "session_id", result.SessionID)
		return streamCost, streamKnown
	}
	after, found, err := s.read(result.SessionID)
	if err != nil || !found {
		log.Debug("omp: session files not found or unreadable; counting the stream's spend only", "session_id", result.SessionID, "error", err)
		return streamCost, streamKnown
	}
	d := after.since(s.before)
	result.InputTokens = max(result.InputTokens, d.usage.InputTokens)
	result.CachedInputTokens = max(result.CachedInputTokens, d.usage.CachedInputTokens)
	result.OutputTokens = max(result.OutputTokens, d.usage.OutputTokens)
	result.TotalTokens = result.InputTokens + result.OutputTokens
	if d.costKnown && (!streamKnown || d.cost > streamCost) {
		return d.cost, true
	}
	return streamCost, streamKnown
}
