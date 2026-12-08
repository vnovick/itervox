package agent

import (
	"cmp"
	"context"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
)

// OMPRunner runs an Oh My Pi turn: `omp` in print mode with its JSON event
// stream on stdout (omp_events.go) and the prompt on stdin (a non-TTY stdin
// is read to EOF as the prompt; docs/cli-reference.md of oh-my-pi 19.4.2,
// "Headless / print mode").
//
// Fresh turn (sessionID == nil):
//
//	<command> -p --mode json --no-title --approval-mode <mode> < prompt
//
// Continuation:
//
//	<command> -p --mode json --no-title --session-id <id> --approval-mode <mode> < prompt
//
// --session-id opens the saved session with that id (the previous turn's
// header id, a lowercase UUID) as --resume does. --no-title skips the
// session-title model call. A model is chosen with --model provider/id (or
// a role such as @slow) in the configured command. One process is one turn:
// omp's own background jobs keep the process alive until they finish
// (async.printWake), and itervox's turn timeout bounds that.
//
// Live steering (#178, agent.live_steering, a local worker only): the turn
// runs in RPC mode instead, the prompt and the operator's messages sent as
// commands on stdin (omp_rpc.go):
//
//	<command> --mode rpc --no-ui --no-title [--session-id <id>] --approval-mode <mode>
type OMPRunner struct {
	costs sessionCostLedger
}

// NewOMPRunner constructs an OMPRunner.
func NewOMPRunner() *OMPRunner {
	return &OMPRunner{}
}

// ValidateOMPCLICommand checks that the program the command names (or
// `omp` for an empty command) runs `--version`.
func ValidateOMPCLICommand(command string) error {
	return validateCLI(programOf(command, "omp"), "ensure Oh My Pi ('omp') is installed and on PATH")
}

// ompPermissionFlags maps a permission mode onto omp's --approval-mode
// (docs/approval-mode.md). Print mode has no approval dialog, so a call the
// mode would prompt for is refused and the model is told — never a hang.
// Bypass is yolo: read, write and exec tiers are approved. Sandbox is
// write: reads, workspace edits and MCP tools (which omp declares write)
// are approved, exec-tier calls (bash, eval, browser, subagents) are
// refused unless the project's omp config allows them. omp has
// no filesystem sandbox of its own, so sandbox mode bounds what the agent
// may do, not what the process can reach — use isolation: process for that.
func ompPermissionFlags(mode PermissionMode) []string {
	if mode == PermissionSandbox {
		return []string{"--approval-mode", "write"}
	}
	return []string{"--approval-mode", "yolo"}
}

// ompArgs are the turn's arguments after the command.
func ompArgs(sessionID *string, mode PermissionMode) []string {
	args := []string{"-p", "--mode", "json", "--no-title"}
	if sessionID != nil && *sessionID != "" {
		args = append(args, "--session-id", *sessionID)
	}
	return append(args, ompPermissionFlags(mode)...)
}

// ompRPCArgs are a live-steered turn's arguments after the command: print
// mode's, with RPC mode in place of `-p --mode json`.
func ompRPCArgs(sessionID *string, mode PermissionMode) []string {
	return append(append([]string{}, ompRPCFlags...), ompArgs(sessionID, mode)[3:]...)
}

// ompTurn is the cliTurn for one omp turn.
func ompTurn(command string, sessionID *string, mode PermissionMode, stream *ompStream) cliTurn {
	return cliTurn{
		name: "omp", fallback: "omp", command: command,
		args: ompArgs(sessionID, mode), parse: stream.parse,
	}
}

// ompRPCTurn is the cliTurn for one live-steered omp turn.
func ompRPCTurn(command string, sessionID *string, mode PermissionMode, rpc *ompRPC) cliTurn {
	return cliTurn{
		name: "omp", fallback: "omp", command: command,
		args: ompRPCArgs(sessionID, mode), parse: rpc.parse, input: rpc,
	}
}

// ompLiveSteering returns the steering a local omp turn delivers live, or
// nil when the turn runs in print mode: steering off or absent, or an SSH
// worker (its stdin carries the remote script).
func ompLiveSteering(ctx context.Context, workerHost string) *Steering {
	s := steeringFrom(ctx)
	if s == nil || !s.live || workerHost != "" {
		return nil
	}
	return s
}

// RunTurn runs a single omp turn (see the type comment). Session cost is
// reported cumulatively per session (CORE-091) across this daemon's turns
// of that session. A turn's spend is the stream's (omp_events.go,
// omp_subagents.go) or what omp recorded in the session's files during the
// turn when that is more (omp_session.go; on an SSH worker read on that
// host, omp_session_ssh.go).
func (r *OMPRunner) RunTurn(
	ctx context.Context,
	log Logger,
	onProgress func(TurnResult),
	sessionID *string,
	prompt, workspacePath, command, workerHost, _ string,
	readTimeoutMs, turnTimeoutMs int,
	permissionMode PermissionMode,
) (TurnResult, error) {
	stream := &ompStream{}
	files := beginOMPSessionSpend(ctx, log, sessionID, command, workspacePath, workerHost)
	turn := ompTurn(command, sessionID, permissionMode, stream)
	var rpc *ompRPC
	if steer := ompLiveSteering(ctx, workerHost); steer != nil {
		rpc = newOMPRPC(stream, steer, prompt)
		turn = ompRPCTurn(command, sessionID, permissionMode, rpc)
	}
	result, _, err := runCLITurn(ctx, log, onProgress, turn, prompt, workspacePath, workerHost, readTimeoutMs, turnTimeoutMs)
	if rpc != nil {
		if ev, ok := rpc.unansweredRestore(); ok && err == nil {
			result = FinalizeResult(ApplyEvent(result, ev))
			result.TotalTokens = result.InputTokens + result.OutputTokens
		}
		if end, moved := rpc.endSessionID(); end != "" {
			if moved {
				// omp moved the session to a new id during the turn
				// (another process held it): resume that one; as in print
				// mode, the new file starts with a copy of the old, so only
				// the stream's spend counts for this turn.
				log.Debug("omp: session id changed during the turn; counting the stream's spend only", "session_id", end)
				files = nil
			}
			// The closing answer names the session even when the opening
			// one failed (a resumed turn's spend still compares it with the
			// id it resumed: ompSessionSpend.apply).
			result.SessionID = end
		}
	}
	if result.SessionID == "" {
		result.SessionID = stream.sessionID
	}
	if result.SessionID == "" && sessionID != nil {
		result.SessionID = *sessionID
	}
	if result.Failed && !stream.sawEnd {
		// The run's end was not read (the process died, or its agent_end
		// was over the stream's line cap): put the turn's own failure
		// ahead of stderr, as a result event would have.
		if msg := cmp.Or(stream.failureMessage(), stream.errNotice); msg != "" {
			result.FailureText = prependFailure(msg, result.FailureText)
			result.LastLimit = mergeLimit(result.LastLimit, stream.limit(msg))
		}
	}
	if cost, known := files.apply(log, &result, stream.cost, stream.costKnown); known {
		c := r.costs.add(result.SessionID, cost)
		result.CostUSD = &c
	}
	return result, err
}

// prependFailure puts an agent-reported failure ahead of a FailureText that
// has none (stderr, a read error or the exit status) and reassembles it in
// formatFailureText's layout: stderr keeps its tail within the bounds, and
// the exit status, written only when nothing better was known, is dropped.
func prependFailure(agentFailure, failureText string) string {
	agentFailure = logging.RedactString(agentFailure)
	detail, stderr := SplitFailureText(failureText)
	if stderr == "" && strings.HasPrefix(detail, "exit: ") { // formatFailureText's exit segment
		detail = ""
	}
	if detail != "" {
		agentFailure += failureTextSeparator + detail
	}
	return formatFailureText(agentFailure, stderr, nil)
}
