//go:build unix

package agent

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fake omp that speaks the RPC protocol of oh-my-pi 19.4.2 (docs/rpc.md,
// packages/coding-agent/src/modes/rpc/rpc-types.ts): it writes the ready
// frame (RpcReadyFrame), answers each command with an RpcResponse echoing
// its id, and the scenario's hooks print the session events and the
// prompt_result / session_settled frames. It records argv and every stdin
// line, and writes "eof" when its stdin closes, before it exits 0. No real
// omp runs.

const ompRPCFakeSessionID = "019c625b-b900-7000-8000-00000000abcd"

// ompRPCScenario holds bash snippets run when the fake reads a prompt, a
// steer, or a UI response line.
type ompRPCScenario struct {
	onPrompt, onSteer, onUI string
	// onRestore answers abort_and_restore_queue (default: nothing withdrawn).
	onRestore string
	// endSessionID is the closing get_session_stats' sessionId (default:
	// unchanged).
	endSessionID string
	// openingStats answers the opening get_session_stats (default: success
	// with ompRPCFakeSessionID).
	openingStats string
}

const (
	rpcReady       = `{"type":"ready","protocolVersion":1,"supportedProtocolVersions":[1,2],"maxFrameBytes":1048576,"maxReassembledFrameBytes":67108864,"supportsBashExcludeFromContext":true}`
	rpcPromptOK    = `{"id":"itervox-prompt","type":"response","command":"prompt","success":true}`
	rpcAgentStart  = `{"type":"agent_start"}`
	rpcAgentEnd    = `{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}`
	rpcResultOK    = `{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":true}`
	rpcToolStart   = `{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"go test ./..."}}`
	rpcToolEnd     = `{"type":"tool_execution_end","toolCallId":"t1","toolName":"bash","result":{"content":[]}}`
	rpcUserSteered = `{"type":"message_end","messageId":"msg-2","message":{"role":"user","content":"use the staging db"}}`
)

func rpcAssistant(text string, cost float64) string {
	return fmt.Sprintf(`{"type":"message_end","messageId":"msg-1","message":{"role":"assistant","content":[{"type":"text","text":%q}],"usage":{"input":100,"output":20,"cacheRead":10,"cacheWrite":0,"totalTokens":130,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":%g}},"stopReason":"stop"}}`, text, cost)
}

// emits is bash that prints each frame on its own line.
func emits(frames ...string) string {
	var b strings.Builder
	for _, f := range frames {
		b.WriteString("printf '%s\\n' " + ShellQuote(f) + "; ")
	}
	return b.String()
}

func writeFakeOMPRPC(t *testing.T, sc ompRPCScenario) fakeBackendCLI {
	t.Helper()
	dir, out := t.TempDir(), t.TempDir()
	o := func(name string) string { return ShellQuote(filepath.Join(out, name)) }
	endID := cmp.Or(sc.endSessionID, ompRPCFakeSessionID)
	openingStats := cmp.Or(sc.openingStats, `{"id":"itervox-session","type":"response","command":"get_session_stats","success":true,"data":{"sessionFile":"/nowhere/s.jsonl","sessionId":"`+ompRPCFakeSessionID+`","userMessages":0,"assistantMessages":0,"cost":0}}`)
	onRestore := cmp.Or(sc.onRestore, emits(`{"id":"itervox-restore","type":"response","command":"abort_and_restore_queue","success":true,"data":{"steering":[],"followUp":[]}}`))
	script := "#!/bin/bash\n" +
		"printf '%s\\n' \"$@\" > " + o("argv") + "\n" +
		emits(rpcReady) + "\n" +
		"while IFS= read -r line; do\n" +
		"  printf '%s\\n' \"$line\" >> " + o("stdin") + "\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"set_event_filter\"'*) " + emits(`{"id":"itervox-filter","type":"response","command":"set_event_filter","success":true,"data":{"events":["message_end"],"messageUpdates":"full"}}`) + ";;\n" +
		"    *'\"id\":\"itervox-session-end\"'*) " + emits(`{"id":"itervox-session-end","type":"response","command":"get_session_stats","success":true,"data":{"sessionId":"`+endID+`"}}`) + ";;\n" +
		"    *'\"type\":\"abort_and_restore_queue\"'*) " + onRestore + ":;;\n" +
		"    *'\"type\":\"get_session_stats\"'*) " + emits(openingStats) + ";;\n" +
		"    *'\"type\":\"prompt\"'*) " + sc.onPrompt + ":;;\n" +
		"    *'\"type\":\"steer\"'*) " + sc.onSteer + ":;;\n" +
		"    *'\"type\":\"extension_ui_response\"'*) " + sc.onUI + ":;;\n" +
		"  esac\n" +
		"done\n" +
		"echo eof > " + o("eof") + "\n" +
		"exit 0\n"
	exe := filepath.Join(dir, "fake-omp")
	require.NoError(t, os.WriteFile(exe, []byte(script), 0o755))
	return fakeBackendCLI{exe: exe, out: out}
}

// liveSteering is a live run steering whose deliveries are recorded.
type liveSteeringProbe struct {
	inbox     chan SteerMessage
	steer     *Steering
	mu        sync.Mutex
	delivered []SteerMessage
}

func newLiveSteeringProbe(live bool) *liveSteeringProbe {
	p := &liveSteeringProbe{inbox: make(chan SteerMessage, 4)}
	p.steer = NewSteering(p.inbox, live, func(m SteerMessage) {
		p.mu.Lock()
		p.delivered = append(p.delivered, m)
		p.mu.Unlock()
	})
	return p
}

func (p *liveSteeringProbe) got() []SteerMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]SteerMessage(nil), p.delivered...)
}

func runOMPRPC(t *testing.T, command string, p *liveSteeringProbe, sessionID *string) (TurnResult, error) {
	t.Helper()
	ctx := WithSteering(context.Background(), p.steer)
	return NewOMPRunner().RunTurn(ctx, slog.Default(), nil, sessionID, "fix the failing test", t.TempDir(),
		command, "", "", 10000, 30000, PermissionBypass)
}

// TestOMPLiveSteeringDeliversSteerDuringTheTurn: with live steering a
// local omp turn runs in RPC mode; after ready it sends the event filter,
// get_session_stats and the prompt; an operator message is sent as a steer
// command while the run lasts and reported delivered (live) when the run
// takes it (its user message_end); the prompt_result ends the turn, stdin
// is closed and omp exits.
func TestOMPLiveSteeringDeliversSteerDuringTheTurn(t *testing.T) {
	ompIsolateEnv(t)
	t.Setenv("SHELL", "/bin/sh")
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`,
			rpcToolEnd, rpcUserSteered, rpcAssistant("done, using the staging db", 0.01), rpcAgentEnd, rpcResultOK),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "use the staging db"}

	// A flag in the command: the login-shell path (prompt pipe on fd 3).
	res, err := runOMPRPC(t, f.exe+" --model a/b", p, nil)
	assertSucceeded(t, res, err)
	assert.Equal(t, []string{"--model", "a/b", "--mode", "rpc", "--no-ui", "--no-title", "--approval-mode", "yolo"}, f.argv(t))
	assert.Equal(t, ompRPCFakeSessionID, res.SessionID, "the session id comes from get_session_stats")
	assert.Contains(t, res.ResultText, "done, using the staging db")
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.01, *res.CostUSD, 1e-12)
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "use the staging db"}}, p.got(), "delivered live")
	assert.Empty(t, p.steer.Drain(), "nothing is left for the next turn")

	lines := strings.Split(strings.TrimSpace(f.read(t, "stdin")), "\n")
	require.Len(t, lines, 5)
	assert.Contains(t, lines[0], `"type":"set_event_filter"`)
	assert.Contains(t, lines[1], `"type":"get_session_stats"`)
	assert.Equal(t, `{"id":"itervox-prompt","message":"fix the failing test","type":"prompt"}`, lines[2])
	assert.Equal(t, `{"id":"itervox-steer-1","message":"use the staging db","type":"steer"}`, lines[3])
	assert.Equal(t, `{"id":"itervox-session-end","type":"get_session_stats"}`, lines[4], "the session id is checked again at the end")
	assert.Equal(t, "eof\n", f.read(t, "eof"), "stdin was closed and omp exited")
}

// TestOMPLiveSteeringLateSteerDoesNotHang: a steer omp queued after the
// loop's last check (the run ends without taking it, the session does not
// settle, and no run starts within the grace) is withdrawn with
// abort_and_restore_queue; the turn ends at once instead of at a timeout,
// and the steer is not delivered but waits for the next turn (resume).
func TestOMPLiveSteeringLateSteerDoesNotHang(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`,
			rpcToolEnd, rpcAssistant("done", 0.01), rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":false}`),
		onRestore: emits(`{"id":"itervox-restore","type":"response","command":"abort_and_restore_queue","success":true,"data":{"steering":[{"text":"use the staging db"}],"followUp":[]}}`),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "use the staging db"}
	start := time.Now()
	ctx := WithSteering(context.Background(), p.steer)
	res, err := NewOMPRunner().RunTurn(ctx, slog.Default(), nil, nil, "fix the failing test", t.TempDir(),
		f.exe, "", "", 60000, 120000, PermissionBypass)
	elapsed := time.Since(start)
	assertSucceeded(t, res, err)
	assert.Less(t, elapsed, ompRPCLateSteerGrace+3*time.Second, "the turn ends within the grace, not at a timeout")
	assert.GreaterOrEqual(t, elapsed, ompRPCLateSteerGrace)
	assert.Contains(t, f.read(t, "stdin"), `{"id":"itervox-restore","type":"abort_and_restore_queue"}`)
	assert.Empty(t, p.got(), "not delivered")
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "use the staging db"}}, p.steer.Drain(), "re-queued for the next turn")
	assert.Equal(t, "eof\n", f.read(t, "eof"))
}

// TestOMPLiveSteeringSteerNeverTakenIsKept: omp answers steer with
// success even when it never queued it (an input handler consumed it, or a
// session change cancelled it: rpc-mode.ts:2191-2208, 2358-2361). With no
// user message_end for it, a settled end does not make it delivered: it is
// kept for the next turn.
func TestOMPLiveSteeringSteerNeverTakenIsKept(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`,
			rpcToolEnd, rpcAssistant("done", 0.01), rpcAgentEnd, rpcResultOK),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "use the staging db"}
	res, err := runOMPRPC(t, f.exe, p, nil)
	assertSucceeded(t, res, err)
	assert.Empty(t, p.got(), "never seen taken: not delivered")
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "use the staging db"}}, p.steer.Drain(), "kept for the next turn")
}

// TestOMPLiveSteeringTruncatedRestoreKeepsSteers: an abort_and_restore_queue
// reply that is truncated (rpc-mode.ts:793-799 drops entries) and lists
// only the first steer does not vouch for the second: both are kept for
// the next turn, neither is delivered.
func TestOMPLiveSteeringTruncatedRestoreKeepsSteers(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: `case "$line" in *itervox-steer-2*) ` +
			emits(`{"id":"itervox-steer-2","type":"response","command":"steer","success":true}`,
				rpcToolEnd, rpcAssistant("done", 0.01), rpcAgentEnd,
				`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":false}`) +
			";; *) " + emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`) + ";; esac; ",
		onRestore: emits(`{"id":"itervox-restore","type":"response","command":"abort_and_restore_queue","success":true,"data":{"steering":[{"text":"one"}],"followUp":[],"truncated":true}}`),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "one"}
	p.inbox <- SteerMessage{ID: "m2", Text: "two"}
	res, err := runOMPRPC(t, f.exe, p, nil)
	assertSucceeded(t, res, err)
	assert.Contains(t, f.read(t, "stdin"), `"type":"abort_and_restore_queue"`)
	assert.Empty(t, p.got())
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "one"}, {ID: "m2", Text: "two"}}, p.steer.Drain())
}

// TestOMPLiveSteeringRestoreUnanswered: an omp that never answers
// abort_and_restore_queue does not hold the turn: after
// ompRPCRestoreWait stdin is closed and the turn ends with the run's
// result, the steer not delivered and kept for the next turn.
func TestOMPLiveSteeringRestoreUnanswered(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`,
			rpcToolEnd, rpcAssistant("done", 0.01), rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":false}`),
		onRestore: "true; ", // never answers
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "use the staging db"}
	start := time.Now()
	ctx := WithSteering(context.Background(), p.steer)
	res, err := NewOMPRunner().RunTurn(ctx, slog.Default(), nil, nil, "fix the failing test", t.TempDir(),
		f.exe, "", "", 60000, 120000, PermissionBypass)
	elapsed := time.Since(start)
	assertSucceeded(t, res, err)
	assert.Contains(t, res.ResultText, "done")
	assert.Equal(t, ompRPCFakeSessionID, res.SessionID)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.01, *res.CostUSD, 1e-12)
	assert.GreaterOrEqual(t, elapsed, ompRPCLateSteerGrace+ompRPCRestoreWait)
	assert.Less(t, elapsed, ompRPCLateSteerGrace+ompRPCRestoreWait+3*time.Second, "bounded, not the turn timeout")
	assert.Contains(t, f.read(t, "stdin"), `"type":"abort_and_restore_queue"`)
	assert.Empty(t, p.got(), "not delivered")
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "use the staging db"}}, p.steer.Drain(), "kept for the next turn")
	assert.Equal(t, "eof\n", f.read(t, "eof"), "stdin was closed and omp exited")
}

// TestOMPLiveSteeringLateSteerStartsATurn: a late steer that starts a new
// run (agent_start within the grace) is streamed to completion: the turn
// ends at session_settled, the steer is delivered, nothing is aborted.
func TestOMPLiveSteeringLateSteerStartsATurn(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcToolStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":true}`,
			rpcToolEnd, rpcAssistant("done", 0.01), rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":false}`) +
			"sleep 1; " +
			emits(rpcAgentStart, rpcUserSteered, rpcAssistant("followed the steer", 0.02), rpcAgentEnd, `{"type":"session_settled"}`),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "use the staging db"}
	res, err := runOMPRPC(t, f.exe, p, nil)
	assertSucceeded(t, res, err)
	assert.Contains(t, res.ResultText, "followed the steer")
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.03, *res.CostUSD, 1e-12)
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "use the staging db"}}, p.got())
	assert.Empty(t, p.steer.Drain())
	assert.NotContains(t, f.read(t, "stdin"), "abort_and_restore_queue")
}

// TestOMPLiveSteeringSessionMoved: when the closing get_session_stats
// reports another session id (omp moved the session because another
// process held it), the turn resumes the new id next and, as in print
// mode, counts only the stream's spend (the new file starts with a copy of
// the old one).
func TestOMPLiveSteeringSessionMoved(t *testing.T) {
	home := ompIsolateEnv(t)
	moved := "019c625b-b900-7000-8000-00000000beef"
	writeOMPFile(t, filepath.Join(home, ".omp", "agent", "sessions", "-ws", "2026_"+moved+".jsonl"),
		ompHeader(moved), ompAssistantEntry("a0000001", 9000, 900, 0, 5.0))
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt:     emits(rpcPromptOK, rpcAgentStart, rpcAssistant("ok", 0.01), rpcAgentEnd, rpcResultOK),
		endSessionID: moved,
	})
	res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	assertSucceeded(t, res, err)
	assert.Equal(t, moved, res.SessionID)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.01, *res.CostUSD, 1e-12, "the stream's figure, not the moved file's")

	// Unchanged id: the session-file rule applies to that session's file.
	writeOMPFile(t, filepath.Join(home, ".omp", "agent", "sessions", "-ws", "2026_"+ompRPCFakeSessionID+".jsonl"),
		ompHeader(ompRPCFakeSessionID), ompAssistantEntry("a0000001", 100, 20, 0, 0.01), ompModelUsageEntry("c0000001", "title", 5, 1, 0.002))
	f = writeFakeOMPRPC(t, ompRPCScenario{onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcAssistant("ok", 0.01), rpcAgentEnd, rpcResultOK)})
	res, err = runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	assertSucceeded(t, res, err)
	assert.Equal(t, ompRPCFakeSessionID, res.SessionID)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.012, *res.CostUSD, 1e-12, "the session file's delta: the request and the side call")
}

// TestOMPLiveSteeringWaitsForSessionSettled: a prompt_result with
// sessionSettled false keeps the turn open until session_settled (a
// background job's follow-up run streams in between, as print mode waits
// for its background jobs). A resumed turn passes --session-id.
func TestOMPLiveSteeringWaitsForSessionSettled(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcAssistant("started the job", 0.01), rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"completed","sessionSettled":false}`,
			rpcAgentStart, rpcAssistant("the job finished", 0.02), rpcAgentEnd, `{"type":"session_settled"}`),
	})
	sid := ompRPCFakeSessionID
	res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), &sid)
	assertSucceeded(t, res, err)
	assert.Equal(t, []string{"--mode", "rpc", "--no-ui", "--no-title", "--session-id", sid, "--approval-mode", "yolo"}, f.argv(t))
	assert.Contains(t, res.ResultText, "the job finished")
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.03, *res.CostUSD, 1e-12)
	assert.Equal(t, "eof\n", f.read(t, "eof"))
}

// TestOMPLiveSteeringErrorResult: a prompt_result with status error fails
// the turn with its error message; an HTTP 429 is a rate limit.
func TestOMPLiveSteeringErrorResult(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart,
			`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"429 status code (no body)"}}`,
			rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"error","error":{"message":"Rate limit exceeded","httpStatus":429,"retryable":true},"sessionSettled":true}`),
	})
	res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	require.NoError(t, err)
	assert.True(t, res.Failed)
	assert.Contains(t, res.FailureText, "Rate limit exceeded")
	require.NotNil(t, res.LastLimit, "an HTTP 429 feeds the backend breaker")
	assert.Equal(t, 429, res.LastLimit.HTTPStatus, "the prompt_result's httpStatus is read")
	assert.Equal(t, "eof\n", f.read(t, "eof"))

	// A message with no limit wording: the 429 alone makes it a throttle.
	f = writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart, rpcAssistant("partial", 0.01), rpcAgentEnd,
			`{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"error","error":{"message":"upstream error","httpStatus":429},"sessionSettled":true}`),
	})
	res, err = runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	require.NoError(t, err)
	assert.True(t, res.Failed)
	require.NotNil(t, res.LastLimit, "an HTTP 429 is a rate limit whatever the text")
	assert.Equal(t, LimitKindThrottle, res.LastLimit.Kind)
	assert.Equal(t, 429, res.LastLimit.HTTPStatus)
}

// TestOMPLiveSteeringErrorResultWithoutMessageKeepsStreamStatus: a
// prompt_result with status error and no error message fails the turn with
// the stream's own failure, classified as print mode classifies it: the
// last assistant message's errorStatus 429 is a throttle, and a cost-gate
// refusal is the operator's cap, not a vendor limit.
func TestOMPLiveSteeringErrorResultWithoutMessageKeepsStreamStatus(t *testing.T) {
	ompIsolateEnv(t)
	errorResult := `{"type":"prompt_result","id":"itervox-prompt","agentInvoked":true,"status":"error","error":{},"sessionSettled":true}`
	failed := `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"upstream said no","errorStatus":429}}`
	f := writeFakeOMPRPC(t, ompRPCScenario{onPrompt: emits(rpcPromptOK, rpcAgentStart, failed, rpcAgentEnd, errorResult)})
	res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	require.NoError(t, err)
	assert.True(t, res.Failed)
	assert.Contains(t, res.FailureText, "upstream said no")
	require.NotNil(t, res.LastLimit, "the stream's 429 is not lost in RPC mode")
	assert.Equal(t, LimitKindThrottle, res.LastLimit.Kind)
	assert.Equal(t, 429, res.LastLimit.HTTPStatus)

	// Print mode on the same stream agrees.
	s := &ompStream{}
	_, _ = s.parse([]byte(failed))
	printEv := s.result()
	require.NotNil(t, printEv.Limit)
	assert.Equal(t, res.LastLimit.Kind, printEv.Limit.Kind)

	// A cost-gate refusal followed by an error with no code is not a limit.
	gate := `{"type":"notice","level":"error","message":"You've hit your usage limit. Try again later.","source":"cost-gate"}`
	f = writeFakeOMPRPC(t, ompRPCScenario{onPrompt: emits(rpcPromptOK, rpcAgentStart, gate, rpcAgentEnd, errorResult)})
	res, err = runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	require.NoError(t, err)
	assert.True(t, res.Failed)
	assert.Contains(t, res.FailureText, "usage limit")
	assert.Nil(t, res.LastLimit, "the operator's own cap, as in print mode")
}

// TestOMPLiveSteeringOpeningStatsRefusedKeepsClosingID: when the opening
// get_session_stats is refused, the closing one's session id is still the
// turn's session id (the next turn resumes it), and that session's files
// count as for any fresh turn.
func TestOMPLiveSteeringOpeningStatsRefusedKeepsClosingID(t *testing.T) {
	home := ompIsolateEnv(t)
	writeOMPFile(t, filepath.Join(home, ".omp", "agent", "sessions", "-ws", "2026_"+ompRPCFakeSessionID+".jsonl"),
		ompHeader(ompRPCFakeSessionID), ompAssistantEntry("a0000001", 100, 20, 0, 0.01), ompModelUsageEntry("c0000001", "title", 5, 1, 0.002))
	for _, opening := range []string{
		`{"id":"itervox-session","type":"response","command":"get_session_stats","success":false,"error":"session busy"}`,
		`{"id":"itervox-session","type":"response","command":"get_session_stats","success":true,"data":{}}`,
	} {
		f := writeFakeOMPRPC(t, ompRPCScenario{
			onPrompt:     emits(rpcPromptOK, rpcAgentStart, rpcAssistant("ok", 0.01), rpcAgentEnd, rpcResultOK),
			openingStats: opening,
		})
		res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
		assertSucceeded(t, res, err)
		assert.Equal(t, ompRPCFakeSessionID, res.SessionID, "the closing get_session_stats names the session")
		require.NotNil(t, res.CostUSD)
		assert.InDelta(t, 0.012, *res.CostUSD, 1e-12, "the fresh session's file: the request and the side call")
	}
}

// TestOMPLiveSteeringAnswersUIRequests: a dialog request is cancelled
// (extension_ui_response {id, cancelled: true}) so the turn never waits on
// it; fire-and-forget UI frames get no answer.
func TestOMPLiveSteeringAnswersUIRequests(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart,
			`{"type":"extension_ui_request","id":"ui_n","method":"notify","message":"hello"}`,
			`{"type":"extension_ui_request","id":"ui_1","method":"confirm","title":"Allow bash?","message":"rm -rf build"}`),
		onUI: `case "$line" in *'"id":"ui_1"'*'"cancelled":true'*|*'"cancelled":true'*'"id":"ui_1"'*) ` +
			emits(rpcAssistant("skipped the command", 0.01), rpcAgentEnd, rpcResultOK) + ";; esac; ",
	})
	res, err := runOMPRPC(t, f.exe, newLiveSteeringProbe(true), nil)
	assertSucceeded(t, res, err)
	assert.Contains(t, res.ResultText, "skipped the command")
	stdin := f.read(t, "stdin")
	assert.Contains(t, stdin, `{"cancelled":true,"id":"ui_1","type":"extension_ui_response"}`)
	assert.NotContains(t, stdin, "ui_n")
}

// TestOMPLiveSteeringSteerAfterRunOverIsKept: a message the writer takes
// from the inbox after the run ended (or the turn stopped), before it saw
// that, is not written to omp but waits for the next turn (Drain), not
// reported delivered; a write omp's stdin no longer takes is kept too.
func TestOMPLiveSteeringSteerAfterRunOverIsKept(t *testing.T) {
	for _, closeCh := range []string{"runOver", "stop"} {
		p := newLiveSteeringProbe(true)
		r := newOMPRPC(&ompStream{}, p.steer, "p")
		pr, pw, err := os.Pipe()
		require.NoError(t, err)
		r.w = pw
		if closeCh == "runOver" {
			close(r.runOver)
		} else {
			close(r.stop)
		}
		assert.Equal(t, steerRunOver, r.sendSteer(SteerMessage{ID: "m1", Text: "late"}), closeCh)
		require.NoError(t, pw.Close())
		written, err := io.ReadAll(pr)
		require.NoError(t, err)
		require.NoError(t, pr.Close())
		assert.Empty(t, written, "nothing is written to omp")
		assert.Empty(t, r.pending)
		assert.Empty(t, p.got(), "not delivered")
		assert.Equal(t, []SteerMessage{{ID: "m1", Text: "late"}}, p.steer.Drain(), "kept for the next turn")
	}

	p := newLiveSteeringProbe(true)
	r := newOMPRPC(&ompStream{}, p.steer, "p")
	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, pr.Close())
	require.NoError(t, pw.Close())
	r.w = pw // closed: the write fails
	assert.Equal(t, steerOMPGone, r.sendSteer(SteerMessage{ID: "m2", Text: "gone"}))
	assert.Empty(t, r.pending)
	assert.Equal(t, []SteerMessage{{ID: "m2", Text: "gone"}}, p.steer.Drain())
}

// TestOMPLiveSteeringRefusedSteerIsKept: a steer omp refuses waits for the
// next turn (Drain) and is not reported delivered.
func TestOMPLiveSteeringRefusedSteerIsKept(t *testing.T) {
	ompIsolateEnv(t)
	f := writeFakeOMPRPC(t, ompRPCScenario{
		onPrompt: emits(rpcPromptOK, rpcAgentStart),
		onSteer: emits(`{"id":"itervox-steer-1","type":"response","command":"steer","success":false,"error":"busy"}`,
			rpcAssistant("done", 0.01), rpcAgentEnd, rpcResultOK),
	})
	p := newLiveSteeringProbe(true)
	p.inbox <- SteerMessage{ID: "m1", Text: "one"}
	res, err := runOMPRPC(t, f.exe, p, nil)
	assertSucceeded(t, res, err)
	assert.Empty(t, p.got())
	assert.Equal(t, []SteerMessage{{ID: "m1", Text: "one"}}, p.steer.Drain())
}

// TestOMPPrintModeWithoutLiveSteering: steering present but not live (the
// default), or none at all, keeps print mode: -p --mode json, the prompt
// on stdin; messages wait for the next turn.
func TestOMPPrintModeWithoutLiveSteering(t *testing.T) {
	ompIsolateEnv(t)
	for _, p := range []*liveSteeringProbe{newLiveSteeringProbe(false), {steer: nil}} {
		f := writeFakeBackendCLI(t, `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}}
{"type":"agent_end","messages":[],"isTerminal":true}
`, 0, false)
		res, err := runOMPRPC(t, f.exe, p, nil)
		assertSucceeded(t, res, err)
		assert.Equal(t, []string{"-p", "--mode", "json", "--no-title", "--approval-mode", "yolo"}, f.argv(t))
		assert.Equal(t, "fix the failing test", f.read(t, "prompt"))
	}
	assert.Equal(t, []string{"--mode", "rpc", "--no-ui", "--no-title", "--session-id", "x", "--approval-mode", "write"},
		ompRPCArgs(ptr("x"), PermissionSandbox))
}

// TestOMPRPCPromptFinishedLocally: a prompt omp completes without the
// agent (data.agentInvoked false; no prompt_result follows) ends the turn,
// and a refused prompt fails it.
func TestOMPRPCPromptFinishedLocally(t *testing.T) {
	r := newOMPRPC(&ompStream{}, newLiveSteeringProbe(true).steer, "p")
	ev, err := r.parse([]byte(`{"id":"itervox-prompt","type":"response","command":"prompt","success":true,"data":{"agentInvoked":false}}`))
	require.NoError(t, err)
	assert.Equal(t, EventResult, ev.Type)
	assert.False(t, ev.IsError)

	r = newOMPRPC(&ompStream{}, newLiveSteeringProbe(true).steer, "p")
	ev, err = r.parse([]byte(`{"id":"itervox-prompt","type":"response","command":"prompt","success":false,"error":"Model not found: a/b"}`))
	require.NoError(t, err)
	assert.Equal(t, EventResult, ev.Type)
	assert.True(t, ev.IsError)
	assert.Equal(t, "Model not found: a/b", ev.ResultText)
}
