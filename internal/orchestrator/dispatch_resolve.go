package orchestrator

import (
	"fmt"
	"path/filepath"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// dispatchTargetInput is everything the dispatch resolver needs, already
// snapshotted by the caller (cfg read under cfgMu, per-issue overrides under
// their own locks). The resolver itself reads nothing shared.
type dispatchTargetInput struct {
	DefaultCommand string // cfg.Agent.Command
	DefaultBackend string // cfg.Agent.Backend
	Profile        *config.AgentProfile
	// IssueBackend is the per-issue backend: the operator pin when set,
	// otherwise the rate_limited auto-switch (issueBackendForDispatch
	// decides that precedence once).
	IssueBackend string
	// RecoveryBackend is a rate_limited rule's switch_to_backend for the
	// recovery run itself; it is the final override.
	RecoveryBackend string
}

// dispatchTarget is the effective (command, runnerCommand, backend) triple
// plus, when a requested backend was refused, the reason the caller logs.
type dispatchTarget struct {
	Command       string // the command as configured (no backend hint)
	RunnerCommand string // the command MultiRunner receives (may carry a hint)
	Backend       string // the backend MultiRunner will select
	// Pool is the profile's quota pool when the run stays on the profile's
	// backend, else "". Never part of Backend: the runner is chosen by
	// Backend; Lane() is the breaker identity.
	Pool   string
	Reason string // non-empty when a requested backend was refused
}

// Lane is the target's backend lane, "claude" or "claude/local".
func (t dispatchTarget) Lane() string {
	return config.BackendLane(t.Backend, t.Pool)
}

// commandBinaryBackend returns the backend whose CLI the command's first
// real token (after any backend hint, env assignments and an `env` prefix)
// is (config.BackendForBinary), and "" for anything else — an opaque wrapper script, npx,
// a shell. Unlike agent.BackendFromCommand it ignores the hint: it answers
// "what will actually execute".
func commandBinaryBackend(command string) string {
	if hinted, rest := config.ParseBackendHint(command); hinted != "" {
		command = rest
	}
	first := config.FirstCommandToken(command)
	if first == "" {
		return ""
	}
	return config.BackendForBinary(filepath.Base(first))
}

// stripBackendHint returns command without a leading backend hint.
func stripBackendHint(command string) string {
	if hinted, rest := config.ParseBackendHint(command); hinted != "" {
		return rest
	}
	return command
}

// resolveDispatchTarget is the single decision point for which backend runs
// a dispatch and with which command (CORE-115). Worker dispatch, reviewer
// dispatch and automation runs (including the rate_limited recovery run)
// all call it.
//
// Resolution priority (lowest → highest):
//  1. Default command, backend derived from it.
//  2. agent.backend.
//  3. Profile.Command (replaces the command and its backend).
//  4. Profile.Backend.
//  5. The per-issue backend (operator pin, else auto-switch).
//  6. The recovery run's switch_to_backend.
//
// Steps 2 and 4–6 request a backend for the current command. A request is
// honoured when the command's binary is not recognisable (a wrapper — the
// hint is how MultiRunner learns the backend) or already matches. When the
// binary is claude and codex is requested (or the reverse) the request is
// refused: the command keeps its own backend and Reason says why. Emitting
// the pair would route e.g. "claude ..." to the Codex runner, which runs
// `claude ... exec --json`. Refusing is preferred over inventing the other
// backend's command, which would drop the configured flags and model
// (mapping to a configured per-backend command is CORE-054). The one
// exception is a pack profile, which carries its own command per backend
// its pack lists (AgentProfile.BackendCommands, packs §5.4): the request is
// then honoured with that command.
//
// Pure: no goroutines, no locks, no global reads.
func resolveDispatchTarget(in dispatchTargetInput) dispatchTarget {
	t := dispatchTarget{
		Command:       in.DefaultCommand,
		RunnerCommand: in.DefaultCommand,
		Backend:       agent.BackendFromCommand(in.DefaultCommand),
	}
	request := func(backend, source string) {
		if backend == "" {
			return
		}
		bin := commandBinaryBackend(t.Command)
		if bin != "" && bin != backend {
			// A pack profile carries its command on each backend its pack
			// lists (packs §5.4): use that one, with the pack's model and
			// args for the backend, instead of refusing the request.
			if cmd := packBackendCommand(in.Profile, t.Command, backend); cmd != "" {
				t.Command, t.RunnerCommand, t.Backend, t.Reason = cmd, cmd, backend, ""
				return
			}
			t.Reason = fmt.Sprintf("%s requested backend %q but the command runs %q; kept %q",
				source, backend, bin, bin)
			t.Backend = bin
			t.RunnerCommand = stripBackendHint(t.Command)
			return
		}
		t.Backend = backend
		t.RunnerCommand = agent.CommandWithBackendHint(t.Command, backend)
	}

	request(in.DefaultBackend, "agent.backend")
	if in.Profile != nil {
		if in.Profile.Command != "" {
			t.Command = in.Profile.Command
			t.RunnerCommand = t.Command
			t.Backend = agent.BackendFromCommand(t.Command)
			t.Reason = "" // an earlier refusal concerned the replaced command
		}
		request(in.Profile.Backend, "profile backend")
		t.Pool = in.Profile.Pool
	}
	poolBackend := t.Backend
	request(in.IssueBackend, "per-issue backend")
	request(in.RecoveryBackend, "rate_limited switch_to_backend")
	if t.Backend != poolBackend {
		// A per-issue or recovery request moved the run to another backend;
		// the profile's pool names a quota of the backend it left.
		t.Pool = ""
	}
	return t
}

// ProfileBackend is the backend a dispatch of profile runs on with no
// per-issue or recovery backend: resolveDispatchTarget's own answer, for
// doctor (cmd/itervox), which must check the backend a run really uses.
// agentCommand / agentBackend are cfg.Agent.Command / cfg.Agent.Backend.
func ProfileBackend(agentCommand, agentBackend string, profile config.AgentProfile) string {
	return resolveDispatchTarget(dispatchTargetInput{DefaultCommand: agentCommand, DefaultBackend: agentBackend, Profile: &profile}).Backend
}

// packBackendCommand is a pack profile's command on backend when current is
// one of that profile's own commands (its Command or one of its
// BackendCommands) — "" otherwise, so a command that replaced the
// profile's (none does today) is never swapped behind its back.
func packBackendCommand(p *config.AgentProfile, current, backend string) string {
	if p == nil || len(p.BackendCommands) == 0 {
		return ""
	}
	own := current == p.Command
	for _, c := range p.BackendCommands {
		own = own || current == c
	}
	if !own {
		return ""
	}
	if commandBinaryBackend(p.Command) == backend {
		return p.Command
	}
	return p.BackendCommands[backend]
}

// resolveResumeTarget resolves the command for resuming a stored
// input-required session (CORE-115). Here the stored backend is
// authoritative, because the session id being resumed belongs to it:
//
//   - An empty stored command resolves to the profile's command, else — for
//     a non-claude backend — that backend's binary (config.BackendBinary;
//     none for custom), else
//     agent.command (the pre-existing fallback, preserved).
//   - When the resolved command's binary is recognisable and disagrees with
//     the stored backend (a stored "claude ..." for a codex session, or an
//     empty command whose profile says claude), the backend's binary is used
//     instead, and Reason says why. A wrapper keeps its command
//     and gets the hint.
func resolveResumeTarget(storedCommand, storedBackend, profileCommand, defaultCommand string) dispatchTarget {
	cmd := storedCommand
	if cmd == "" {
		cmd = profileCommand
		if cmd == "" && storedBackend != "" && storedBackend != "claude" {
			cmd = config.BackendBinary(storedBackend) // "" for custom: no binary of its own
		}
		if cmd == "" {
			cmd = defaultCommand
		}
	}
	if storedBackend == "" {
		return dispatchTarget{Command: cmd, RunnerCommand: cmd, Backend: agent.BackendFromCommand(cmd)}
	}
	t := dispatchTarget{Command: stripBackendHint(cmd), Backend: storedBackend}
	if bin := commandBinaryBackend(cmd); bin != "" && bin != storedBackend && config.IsSupportedBackend(storedBackend) {
		binary := config.BackendBinary(storedBackend)
		if binary == "" {
			// A custom-protocol session has no binary to fall back to;
			// the command keeps its own backend.
			t.Reason = fmt.Sprintf("stored %s session cannot resume with a %q command; kept %q",
				storedBackend, bin, bin)
			t.Backend = bin
			t.RunnerCommand = t.Command
			return t
		}
		t.Reason = fmt.Sprintf("stored %s session cannot resume with a %q command; using the %q binary",
			storedBackend, bin, binary)
		t.Command = binary
	}
	t.RunnerCommand = agent.CommandWithBackendHint(t.Command, storedBackend)
	return t
}
