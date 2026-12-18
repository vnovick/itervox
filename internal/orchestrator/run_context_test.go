package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// runContextFixture is an orchestrator (loop not running) with one running
// run "run-1" on ENG-1 and a reporter for it on a fake clock.
type runContextFixture struct {
	o     *Orchestrator
	state State
	rep   *runContextReporter
	clock time.Time
	// pending is the trailing flush the reporter scheduled (nil when none),
	// fired by hand, and delay the wait it asked for; canceled counts the
	// flushes stop() cancelled.
	pending  func()
	delay    time.Duration
	canceled int
}

func newRunContextFixture(t *testing.T) *runContextFixture {
	t.Helper()
	cfg := automationBaseCfg()
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, nil)
	state := NewState(cfg)
	state.Running["issue-1"] = &RunEntry{
		Issue: domain.Issue{ID: "issue-1", Identifier: "ENG-1"}, RunID: "run-1",
		ProfileName: "coder", Backend: "claude", StartedAt: time.Now().Add(-time.Minute),
		TurnCount: 2, InputTokens: 10, OutputTokens: 5, TotalTokens: 15,
	}
	o.storeSnap(state)
	f := &runContextFixture{o: o, state: state, clock: time.Unix(1_700_000_000, 0)}
	ctx := context.WithValue(context.Background(), runHandleKey{}, &runHandle{id: "run-1"})
	f.rep = o.newRunContextReporter(ctx, "ENG-1", "main")
	require.NotNil(t, f.rep)
	f.rep.now = func() time.Time { return f.clock }
	f.rep.after = func(d time.Duration, fn func()) func() bool {
		f.pending, f.delay = fn, d
		return func() bool {
			f.canceled++
			f.pending = nil
			return true
		}
	}
	return f
}

// fire runs the pending trailing flush, as its timer would.
func (f *runContextFixture) fire(t *testing.T) {
	t.Helper()
	require.NotNil(t, f.pending, "a held update schedules a trailing flush")
	fn := f.pending
	f.pending = nil
	fn()
}

// feed parses stream lines with parse, folds them into partial the way
// readLines does, and reports progress on the lines readLines reports
// (agent.ReportsProgress).
func (f *runContextFixture) feed(t *testing.T, partial agent.TurnResult, parse func([]byte) (agent.StreamEvent, error), lines ...string) agent.TurnResult {
	t.Helper()
	for _, l := range lines {
		ev, err := parse([]byte(l))
		if err != nil {
			continue // readLines skips unparsable / irrelevant lines too
		}
		open := len(partial.OpenSubagents)
		partial = agent.ApplyEvent(partial, ev)
		if agent.ReportsProgress(ev, open, partial) {
			f.rep.observe(partial, false)
		}
	}
	return partial
}

// fillEvents fills the event channel with filler events, so the next send
// is dropped; emptyEvents takes them off again.
func (f *runContextFixture) fillEvents() {
	for len(f.o.events) < cap(f.o.events) {
		f.o.events <- OrchestratorEvent{Type: "filler"}
	}
}

func (f *runContextFixture) emptyEvents(t *testing.T) {
	t.Helper()
	for len(f.o.events) > 0 {
		require.Equal(t, EventType("filler"), (<-f.o.events).Type)
	}
}

// drain hands every queued event to the loop handler and reports how many
// there were and whether each left the snapshot unannounced.
func (f *runContextFixture) drain(t *testing.T) int {
	t.Helper()
	n := 0
	for {
		select {
		case ev := <-f.o.events:
			require.Equal(t, EventRunContext, ev.Type)
			f.o.eventLeftStateUnchanged = false
			f.state = f.o.handleEvent(context.Background(), f.state, ev)
			assert.True(t, f.o.eventLeftStateUnchanged, "a run-context update must not store/announce a whole snapshot")
			n++
		default:
			return n
		}
	}
}

func claudeToolLine(name string, input map[string]any) string {
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "session_id": "s1",
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "name": name, "input": input}}},
	})
	return string(b)
}

func claudeTextLine(text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "session_id": "s1",
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}},
	})
	return string(b)
}

// TestRunContextTracksLastToolCallRedacted (#215): the run context follows
// the stream the runners already parse — the last assistant step and the
// last tool call's name and target — redacted (also for a secret the
// target's bound would cut), debounced to one update per second per run
// plus an end-of-turn flush, and read back by identifier joined with the
// live run's profile, backend and counters.
func TestRunContextTracksLastToolCallRedacted(t *testing.T) {
	f := newRunContextFixture(t)
	ghToken := "ghp_" + strings.Repeat("A", 36)
	antKey := "sk-ant-" + strings.Repeat("b", 40)
	// The second token starts at byte 285, so the target's 300-byte bound
	// falls in its middle: redacting after the cut would leak its prefix.
	longCmd := "git push https://x-access-token:" + ghToken + "@github.com/o/r.git " + strings.Repeat("x", 192) + " " + ghToken

	var partial agent.TurnResult
	partial = f.feed(t, partial, agent.ParseLine,
		claudeTextLine("Planning the change.\n\nUsing key "+antKey+" to call the API"),
		claudeToolLine("Read", map[string]any{"file_path": "internal/server/changes.go"}),
	)
	assert.Equal(t, 1, f.drain(t), "the first update goes out at once; the next one waits out the interval")

	f.clock = f.clock.Add(1500 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeToolLine("Bash", map[string]any{"command": longCmd, "description": "push"}))
	assert.Equal(t, 1, f.drain(t), "after the interval the newest state is sent")

	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeToolLine("Edit", map[string]any{"file_path": "web/src/App.tsx", "old_string": "a", "new_string": "b"}))
	assert.Equal(t, 0, f.drain(t), "debounced: at most one update per second per run")
	f.rep.endTurn(partial)
	assert.Equal(t, 1, f.drain(t), "the end of a turn flushes the pending update")

	v, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.True(t, v.Live)
	assert.Equal(t, "run-1", v.RunID)
	assert.Equal(t, "coder", v.ProfileName)
	assert.Equal(t, "claude", v.Backend)
	assert.Equal(t, 2, v.TurnCount)
	assert.Equal(t, 15, v.TotalTokens)
	assert.Equal(t, "main", v.BaseBranch)
	assert.Equal(t, "Edit", v.LastToolName)
	assert.Equal(t, "web/src/App.tsx", v.LastToolTarget)
	assert.Equal(t, 3, v.ToolCalls)
	assert.Equal(t, f.clock, v.LastToolAt)
	assert.Contains(t, v.CurrentStep, "Planning the change. Using key", "whitespace collapsed")
	assert.NotContains(t, v.CurrentStep, antKey)

	// The Bash call in between was redacted, including the cut-off token.
	f.state.RunContexts["run-1"] = RunContext{}
	var p2 agent.TurnResult
	f.clock = f.clock.Add(2 * time.Second)
	p2 = f.feed(t, p2, agent.ParseLine, claudeToolLine("Bash", map[string]any{"command": longCmd}))
	f.rep.endTurn(p2)
	f.drain(t)
	v, ok = f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "Bash", v.LastToolName)
	assert.Contains(t, v.LastToolTarget, "git push https://x-access-token:")
	assert.NotContains(t, v.LastToolTarget, "ghp_AAAA", "no prefix of the token survives the cut")
	assert.LessOrEqual(t, len(v.LastToolTarget), runContextTargetMaxBytes)

	// The SSE frame is unaffected: the context lives only in RunContexts.
	snap := f.o.Snapshot()
	assert.Equal(t, "", snap.Running["issue-1"].LastMessage)
}

// TestRunContextNeverIncludesToolOutput (#215): neither a command's output
// (Codex command_execution aggregated_output), nor a tool result (Claude
// tool_result blocks), nor a tool's result/content fields reach the run
// context — live or after the run exits.
func TestRunContextNeverIncludesToolOutput(t *testing.T) {
	const marker = "TOOL-OUTPUT-MARKER-7f3a"
	f := newRunContextFixture(t)
	codexStarted, _ := json.Marshal(map[string]any{"type": "item.started", "item": map[string]any{
		"id": "i1", "type": "command_execution", "command": "go test ./...", "status": "in_progress"}})
	codexDone, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{
		"id": "i1", "type": "command_execution", "command": "go test ./...",
		"aggregated_output": marker + "\nok", "exit_code": 0, "status": "completed"}})
	codexCollab, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{
		"id": "i2", "type": "collab_tool_call", "tool": "wait", "status": "completed",
		"agents_states": map[string]any{"t1": map[string]any{"status": "done", "message": marker}}}})
	var partial agent.TurnResult
	partial = f.feed(t, partial, agent.ParseCodexLine, string(codexStarted), string(codexDone), string(codexCollab))
	f.rep.endTurn(partial)
	f.drain(t)
	afterCodex, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "wait", afterCodex.LastToolName)

	claudeResult, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "t", "content": marker}}}})
	var p2 agent.TurnResult
	f.clock = f.clock.Add(2 * time.Second)
	p2 = f.feed(t, p2, agent.ParseLine,
		claudeToolLine("mcp__tracker__get_issue", map[string]any{"output": marker, "result": marker, "content": marker, "stdout": marker}),
		string(claudeResult),
	)
	f.rep.endTurn(p2)
	f.drain(t)
	afterMCP, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "mcp__tracker__get_issue", afterMCP.LastToolName)

	var p3 agent.TurnResult
	p3 = f.feed(t, p3, agent.ParseLine,
		claudeToolLine("Bash", map[string]any{"command": "make verify", "output": marker, "stdout": marker, "stderr": marker}),
	)
	f.rep.endTurn(p3)
	f.drain(t)

	live, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "Bash", live.LastToolName)
	assert.Equal(t, "make verify", live.LastToolTarget)
	assert.Equal(t, 4, live.ToolCalls, "completed calls only (item.started is not counted)")

	// The run exits: the finished context keeps the same, output-free view.
	exit := *f.state.Running["issue-1"]
	exit.TerminalReason = TerminalSucceeded
	finishRunContext(&f.state, f.state.Running["issue-1"], &exit, "run-1", time.Now())
	delete(f.state.Running, "issue-1")
	f.o.storeSnap(f.state)
	done, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.False(t, done.Live)
	assert.Equal(t, "succeeded", done.Outcome)
	assert.Equal(t, "coder", done.ProfileName)

	for _, v := range []RunContextView{afterCodex, afterMCP, live, done} {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		assert.NotContains(t, string(b), marker)
	}
}

// TestRunContextBoundedAndGuardrailsCounted (#215): finished contexts are
// trimmed to runContextFinishedCap, a stale run's update is ignored, and a
// guardrail refusal is counted on the running run.
func TestRunContextBoundedAndGuardrailsCounted(t *testing.T) {
	f := newRunContextFixture(t)
	base := time.Now()
	for i := range runContextFinishedCap + 5 {
		e := &RunEntry{Issue: domain.Issue{ID: fmt.Sprint(i), Identifier: fmt.Sprintf("OLD-%d", i)}, RunID: fmt.Sprintf("old-%d", i)}
		finishRunContext(&f.state, e, e, "", base.Add(time.Duration(i)*time.Second))
	}
	assert.Len(t, f.state.RunContexts, runContextFinishedCap)
	_, kept := f.state.RunContexts["old-0"]
	assert.False(t, kept, "the oldest finished context is dropped first")

	f.o.events <- OrchestratorEvent{Type: EventRunContext, RunID: "gone", runContext: &runContextUpdate{RunID: "gone", Identifier: "ENG-9", CurrentStep: "x"}}
	f.drain(t)
	_, stale := f.state.RunContexts["gone"]
	assert.False(t, stale, "an update for a run that is not running is ignored")

	require.True(t, f.o.RecordFailure(FailureRecord{Kind: FailureKindGuardrail, Identifier: "ENG-1", Source: "push_protected", Message: "refused"}))
	f.state = f.o.handleEvent(context.Background(), f.state, <-f.o.events)
	f.o.storeSnap(f.state)
	v, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, 1, v.GuardrailBlocks)
	assert.Equal(t, "push_protected", v.LastGuardrailKind)

	_, ok = f.o.RunContext("NOPE-1")
	assert.False(t, ok)
}

// TestRunContextSendsHeldUpdateWhenIntervalEnds: an update the interval
// holds back is sent once the interval is up, even when nothing follows it.
// Without that, a run's first tool call (it comes within a second of the
// run's first progress) showed only at the next stream event: minutes later
// for a long command, never for a command held for approval.
func TestRunContextSendsHeldUpdateWhenIntervalEnds(t *testing.T) {
	f := newRunContextFixture(t)
	var partial agent.TurnResult
	partial = f.feed(t, partial, agent.ParseLine, claudeTextLine("Applying the plan."))
	require.Equal(t, 1, f.drain(t), "the first update goes out at once")

	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeToolLine("Bash", map[string]any{"command": "terraform apply"}))
	require.Equal(t, 0, f.drain(t), "inside the interval the update is held")
	assert.Equal(t, 900*time.Millisecond, f.delay, "the flush comes due when the interval is up")

	f.clock = f.clock.Add(900 * time.Millisecond)
	f.fire(t)
	require.Equal(t, 1, f.drain(t), "the held update is sent when the interval is up")
	v, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "Bash", v.LastToolName)
	assert.Equal(t, "terraform apply", v.LastToolTarget)

	// One flush covers every change held in the same interval, and a
	// flush with nothing new sends nothing.
	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine,
		claudeToolLine("Read", map[string]any{"file_path": "a.go"}),
		claudeToolLine("Edit", map[string]any{"file_path": "b.go", "old_string": "x", "new_string": "y"}),
	)
	f.clock = f.clock.Add(900 * time.Millisecond)
	f.fire(t)
	require.Equal(t, 1, f.drain(t))
	v, _ = f.o.RunContext("ENG-1")
	assert.Equal(t, "Edit", v.LastToolName)
	f.rep.endTurn(partial)
	assert.Equal(t, 0, f.drain(t), "nothing new: the end-of-turn flush has nothing to send")

	// A flush that comes due less than an interval after a turn's end sent
	// waits out the rest of the interval: never two updates in one.
	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeToolLine("Grep", map[string]any{"pattern": "a"}))
	f.clock = f.clock.Add(100 * time.Millisecond)
	f.rep.endTurn(agent.ApplyEvent(partial, mustParse(t, claudeToolLine("Glob", map[string]any{"pattern": "*.go"}))))
	require.Equal(t, 1, f.drain(t), "the end of the turn sends at once")
	_ = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeToolLine("Read", map[string]any{"file_path": "c.go"}))
	f.clock = f.clock.Add(700 * time.Millisecond)
	f.fire(t) // the timer set before the turn ended
	assert.Equal(t, 0, f.drain(t), "0.7 s after the last send: still held")
	assert.Equal(t, 300*time.Millisecond, f.delay, "it waits out the rest of the interval")
	f.clock = f.clock.Add(300 * time.Millisecond)
	f.fire(t)
	assert.Equal(t, 1, f.drain(t), "sent once the interval is up")

	// A flush that comes due after the turn's end already sent its change
	// has nothing new: it sends nothing and sets no new timer.
	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeToolLine("Grep", map[string]any{"pattern": "y"}))
	require.NotNil(t, f.pending)
	fn := f.pending
	f.rep.endTurn(partial)
	require.Equal(t, 1, f.drain(t), "the end of the turn sends the held change at once")
	f.clock = f.clock.Add(time.Second)
	f.pending = nil
	fn()
	assert.Equal(t, 0, f.drain(t), "nothing new: the flush sends nothing")
	assert.Nil(t, f.pending, "and sets no new timer")

	// Once the worker is done, a pending flush is cancelled and sends
	// nothing, even when it fires after the interval was up.
	_ = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeToolLine("Grep", map[string]any{"pattern": "w"}))
	require.Equal(t, 1, f.drain(t), "an interval after the last send: sent at once")
	f.clock = f.clock.Add(100 * time.Millisecond)
	_ = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeToolLine("Grep", map[string]any{"pattern": "x"}))
	require.NotNil(t, f.pending)
	fn = f.pending
	f.rep.stop()
	assert.Equal(t, 1, f.canceled, "stop cancels the pending flush")
	f.clock = f.clock.Add(time.Second)
	fn() // a timer that fired as stop ran
	assert.Equal(t, 0, f.drain(t), "nothing is sent after stop")
	assert.Nil(t, f.pending, "and no new timer is set")
}

// TestRunContextRetriesADroppedUpdate: an update the full event channel
// drops is sent again an interval later, even when nothing follows it.
// Before, a trailing flush whose send was dropped set no new timer, so the
// run's latest tool (a long command, a held approval) never showed.
func TestRunContextRetriesADroppedUpdate(t *testing.T) {
	f := newRunContextFixture(t)
	var partial agent.TurnResult
	partial = f.feed(t, partial, agent.ParseLine, claudeTextLine("Applying the plan."))
	require.Equal(t, 1, f.drain(t))

	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeToolLine("Bash", map[string]any{"command": "terraform apply"}))
	f.fillEvents()
	f.clock = f.clock.Add(900 * time.Millisecond)
	f.fire(t) // the channel is full: dropped
	require.NotNil(t, f.pending, "a dropped update is retried")
	assert.Equal(t, time.Second, f.delay, "an interval later")
	f.emptyEvents(t)
	f.clock = f.clock.Add(time.Second)
	f.fire(t)
	require.Equal(t, 1, f.drain(t))
	v, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, "Bash", v.LastToolName)
	assert.Nil(t, f.pending, "sent: nothing more to retry")

	// The end of a turn is forced past the interval; dropped, it is retried
	// the same way.
	f.clock = f.clock.Add(100 * time.Millisecond)
	f.fillEvents()
	f.rep.endTurn(agent.ApplyEvent(partial, mustParse(t, claudeToolLine("Read", map[string]any{"file_path": "plan.md"}))))
	require.NotNil(t, f.pending, "a dropped end-of-turn update is retried")
	f.emptyEvents(t)
	f.clock = f.clock.Add(time.Second)
	f.fire(t)
	require.Equal(t, 1, f.drain(t))
	v, _ = f.o.RunContext("ENG-1")
	assert.Equal(t, "Read", v.LastToolName)
}

// TestRunContextStopRacesATimerFlush: stop (the worker's goroutine) and a
// trailing flush whose timer fired as stop ran (the timer's goroutine) may
// overlap; under -race they share the reporter's state only under its lock,
// and once both are done nothing was sent and no timer is left.
func TestRunContextStopRacesATimerFlush(t *testing.T) {
	for range 20 {
		f := newRunContextFixture(t)
		_ = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeTextLine("Applying the plan."))
		require.Equal(t, 1, f.drain(t))
		f.clock = f.clock.Add(100 * time.Millisecond)
		_ = f.feed(t, agent.TurnResult{}, agent.ParseLine, claudeToolLine("Bash", map[string]any{"command": "make"}))
		require.NotNil(t, f.pending)
		fn := f.pending
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; f.rep.stop() }()
		go func() { defer wg.Done(); <-start; fn() }()
		close(start)
		wg.Wait()
		assert.Equal(t, 0, f.drain(t), "inside the interval nothing is sent, whichever ran first")
		assert.Nil(t, f.pending, "stop leaves no timer")
	}
}

// TestRunContextTrailingFlushIsRaceFree runs the worker's own reporter (the
// production clock and timers): progress on one goroutine, flushes on the
// timers', under -race. The last tool always reaches the loop.
func TestRunContextTrailingFlushIsRaceFree(t *testing.T) {
	f := newRunContextFixture(t)
	ctx := context.WithValue(context.Background(), runHandleKey{}, &runHandle{id: "run-1"})
	rep := f.o.newRunContextReporter(ctx, "ENG-1", "main")
	rep.interval = 3 * time.Millisecond
	defer rep.stop()
	var partial agent.TurnResult
	read := func(i int) {
		partial = agent.ApplyEvent(partial, mustParse(t, claudeToolLine("Read", map[string]any{"file_path": fmt.Sprintf("f%d.go", i)})))
		rep.observe(partial, false)
	}
	for i := range 40 {
		read(i)
		time.Sleep(time.Millisecond)
	}
	// Two back to back: the second always falls inside the interval, so
	// only the trailing flush's timer can deliver it.
	read(40)
	read(41)
	// Poll on the test goroutine: drain runs the loop's handler and asserts.
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.drain(t)
		if v, ok := f.o.RunContext("ENG-1"); ok && v.LastToolTarget == "f41.go" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the last tool call never reached the loop without a later event")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func mustParse(t *testing.T, line string) agent.StreamEvent {
	t.Helper()
	ev, err := agent.ParseLine([]byte(line))
	require.NoError(t, err)
	return ev
}
