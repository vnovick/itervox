package agent

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Live steering for omp (#178): a local turn with agent.live_steering runs
// `omp --mode rpc --no-ui` and itervox speaks omp's RPC protocol on the
// process's stdin/stdout. Itervox writes only to the omp process it started
// for this turn (TestNoWritesToProcessesItervoxDidNotStart).
//
// Ground truth: oh-my-pi 19.4.2, docs/rpc.md and
// packages/coding-agent/src/modes/rpc/ (rpc-types.ts, rpc-mode.ts):
//
//   - omp writes a `ready` frame before it reads any command
//     (rpc-mode.ts:1710; RpcReadyFrame, rpc-types.ts:410).
//   - Commands are JSONL objects with an optional `id` that the response
//     echoes ({id, type: "response", command, success, data?|error?};
//     docs/rpc.md "Response Schema"). Ordinary commands run in order
//     (docs/rpc.md "Prompt/Queue Concurrency and Ordering"), so after ready
//     itervox sends, in this order:
//     set_event_filter (rpc-types.ts:96) — only the session events the
//     parser reads, so no message_update snapshots cross the pipe;
//     get_session_stats (rpc-types.ts:150) — its data.sessionId
//     (SessionStats, session/agent-session-types.ts:640) is the session id
//     print mode's header carries; and prompt {message} (rpc-types.ts:56,
//     rpc-mode.ts:2334).
//   - Session events are the print-mode shapes: both modes write
//     toWireEvent(event) (rpc-session-events.ts:101; print-mode.ts:98-99),
//     RPC adding a messageId and keeping full snapshots, so message_end,
//     tool_execution_* and notice go through ompStream unchanged.
//   - An operator message is a steer command {message} (rpc-types.ts:57,
//     rpc-mode.ts:2358): AgentSession.steer queues it and the agent loop
//     takes it at the next turn or tool-batch boundary, re-polling at the
//     stop boundary before it yields (packages/agent/src/agent-loop.ts
//     2009-2020). It is written only after the prompt's success response
//     (the turn started) and before the run's terminal agent_end. omp
//     answers success even for input it never queued (rpc-mode.ts:2358-2361
//     ignores dispatchOrderedUserInput's "local"/"cancelled" outcomes,
//     :2191-2208), so a steer is reported delivered (live) only when the
//     run takes it: its user message_end. Every other steer goes out as
//     the next turn's prompt.
//   - Late steer: one omp queued after the loop's last check leaves the
//     session unsettled with no run to take it. After a terminal agent_end
//     with such a steer outstanding, omp gets ompRPCLateSteerGrace to start
//     a run (agent_start); otherwise itervox sends abort_and_restore_queue
//     (rpc-types.ts:63, rpc-mode.ts:2392; docs/rpc.md "abort_and_restore_queue
//     payload"), which withdraws the queued user input atomically and starts
//     no turn. Every steer not seen taken (listed in data.steering or not:
//     the reply can be truncated) goes out as the next turn's prompt. The
//     turn then ends.
//     Without an answer within ompRPCRestoreWait, stdin is closed and the
//     turn ends anyway, every steer not seen taken waiting for the next.
//   - The turn ends with the prompt's prompt_result {id, agentInvoked,
//     status: completed|aborted|error, error?: {message, httpStatus?,
//     code?: "cost_cap"}, sessionSettled} (RpcPromptResultFrame,
//     rpc-types.ts:292). sessionSettled false means background work can
//     still wake the agent; session_settled (rpc-types.ts:312) follows once
//     it has, as print mode keeps running until its background jobs end. A
//     prompt finished locally answers success with data.agentInvoked false
//     and no prompt_result follows (docs/rpc.md "prompt payload").
//   - Then itervox asks get_session_stats once more (omp can move the
//     session to a new id when another process holds it) and closes stdin
//     on its answer, or after ompRPCEndStatsWait: omp drains accepted work,
//     disposes the session and exits 0 (rpc-mode.ts:3322-3342).
//   - --no-ui runs extensions headless: dialogs resolve to their defaults
//     and tool approval prompts fail closed (rpc-mode.ts:2093, docs/rpc.md
//     "Extension UI Sub-Protocol"), as in print mode. Should a dialog
//     request arrive anyway, it is answered {type: "extension_ui_response",
//     id, cancelled: true} (rpc-types.ts:1037), so the turn never waits.

// RPC command ids itervox uses; steer ids are ompRPCSteerPrefix + a number.
const (
	ompRPCFilterID     = "itervox-filter"
	ompRPCSessionID    = "itervox-session"
	ompRPCPromptID     = "itervox-prompt"
	ompRPCRestoreID    = "itervox-restore"
	ompRPCEndSessionID = "itervox-session-end"
	ompRPCSteerPrefix  = "itervox-steer-"
)

const (
	// ompRPCLateSteerGrace is how long omp has, after a terminal agent_end
	// with a queued steer outstanding, to start the run that takes it.
	ompRPCLateSteerGrace = 3 * time.Second
	// ompRPCEndStatsWait bounds the wait for the closing get_session_stats.
	ompRPCEndStatsWait = 5 * time.Second
	// ompRPCRestoreWait bounds the wait for abort_and_restore_queue's answer.
	ompRPCRestoreWait = 5 * time.Second
)

// ompRPCEvents are the session events the RPC turn subscribes to: the ones
// ompStream reads, and agent_start (a run began).
var ompRPCEvents = []string{"agent_start", "message_end", "tool_execution_start", "tool_execution_update", "tool_execution_end", "agent_end", "notice"}

// ompRPCDialogs are the extension UI methods that wait for an answer.
var ompRPCDialogs = map[string]bool{"select": true, "confirm": true, "input": true, "editor": true, "ask": true, "form": true}

// ompRPCFlags put an omp turn in RPC mode with headless extensions.
var ompRPCFlags = []string{"--mode", "rpc", "--no-ui"}

// ompRPCFrame is the part of an RPC stdout frame read here.
type ompRPCFrame struct {
	Type           string          `json:"type"`
	ID             string          `json:"id"`
	Command        string          `json:"command"`
	Success        *bool           `json:"success"`
	Error          json.RawMessage `json:"error"` // a string in a response, an object in prompt_result
	Data           json.RawMessage `json:"data"`
	Message        json.RawMessage `json:"message"`
	Method         string          `json:"method"`
	Status         string          `json:"status"`
	SessionSettled bool            `json:"sessionSettled"`
	IsTerminal     *bool           `json:"isTerminal"`
	Yielded        *bool           `json:"yielded"`
}

// ompRPC is one live-steered omp turn: the stdin writer and the stdout
// protocol state. parse runs on readLines' goroutine; the writer goroutine
// owns the steering inbox; every stdin write goes through send.
type ompRPC struct {
	stream *ompStream
	steer  *Steering
	prompt string

	r, w *os.File // w is written by the writer goroutine only

	ready, promptAck, runOver, stop, done, ended               chan struct{}
	readyOnce, ackOnce, overOnce, stopOnce, closeOnce, endOnce sync.Once

	mu      sync.Mutex
	pending map[string]SteerMessage // written steers awaiting their response
	seq     int
	ui      []string      // dialog ids to cancel
	uiKick  chan struct{} // cap 1: ui has entries
	lateGen int           // bumped on every arm/disarm of the late-steer grace
	late    bool          // the grace is armed (generation lateGen)
	lateCh  chan int      // cap 1: arm the grace timer for this generation

	// readLines goroutine only.
	accepted   []SteerMessage // queued by omp, not yet seen taken
	runEnded   bool           // a terminal agent_end with no agent_start since
	startID    string         // the session id at the turn's start
	endID      string         // the session id at its end
	promptDone bool           // prompt_result seen
	status     string         // its status
	errMsg     string         // its error message
	errStatus  int            // its error httpStatus
	costCap    bool           // its error code is cost_cap
	finished   bool           // the turn's result was produced

	// Set by the writer before it returns; read after close joined it.
	restoreTimedOut bool // abort_and_restore_queue went unanswered
}

func newOMPRPC(stream *ompStream, steer *Steering, prompt string) *ompRPC {
	return &ompRPC{
		stream: stream, steer: steer, prompt: prompt,
		ready: make(chan struct{}), promptAck: make(chan struct{}), runOver: make(chan struct{}),
		stop: make(chan struct{}), done: make(chan struct{}), ended: make(chan struct{}),
		pending: map[string]SteerMessage{}, uiKick: make(chan struct{}, 1), lateCh: make(chan int, 1),
	}
}

// open implements cliTurnInput.
func (r *ompRPC) open() (*os.File, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("omp: rpc input pipe: %w", err)
	}
	r.r, r.w = pr, pw
	return pr, nil
}

// start implements cliTurnInput.
func (r *ompRPC) start() {
	_ = r.r.Close()
	go r.run()
}

// close implements cliTurnInput: stdin is closed (omp then exits), the
// writer joined, and a steer whose delivery omp never confirmed is kept for
// the next turn.
func (r *ompRPC) close(started bool) {
	if !started {
		if r.r != nil {
			_ = r.r.Close()
		}
		r.closeInput()
		return
	}
	r.endInput()
	<-r.done
	r.mu.Lock()
	left := make([]SteerMessage, 0, len(r.pending))
	for i := 1; i <= r.seq; i++ {
		if m, ok := r.pending[ompRPCSteerPrefix+fmt.Sprint(i)]; ok {
			left = append(left, m)
		}
	}
	r.pending = map[string]SteerMessage{}
	r.mu.Unlock()
	// Queued but never seen taken, with no settled end to vouch for it.
	left = append(left, r.accepted...)
	r.accepted = nil
	for _, m := range left {
		r.steer.hold(m)
	}
}

// endInput stops the writer and closes omp's stdin. Idempotent.
func (r *ompRPC) endInput() {
	r.stopOnce.Do(func() { close(r.stop) })
	r.closeInput()
}

// closeInput closes the write end without waiting for the writer: a write
// blocked on a pipe that a surviving grandchild still holds open (and does
// not read) returns at once instead of holding the turn open.
func (r *ompRPC) closeInput() {
	r.closeOnce.Do(func() {
		if r.w != nil {
			_ = r.w.Close()
		}
	})
}

// send writes one command line (the writer goroutine is the only caller).
func (r *ompRPC) send(cmd any) error {
	b, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("omp: encode rpc command: %w", err)
	}
	_, err = r.w.Write(append(b, '\n')) // os.ErrClosed once closeInput ran
	return err
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// run is the writer: the opening commands once omp is ready, then each
// operator message while the run lasts, dialog cancellations, the
// late-steer abort, and the closing get_session_stats.
func (r *ompRPC) run() {
	defer close(r.done)
	// The writer holds the turn's stdin: a panic (in the delivery callback,
	// say) must not take the daemon down.
	defer func() {
		if p := recover(); p != nil {
			slog.Error("agent: omp rpc writer panicked", "panic", p)
		}
	}()
	select {
	case <-r.ready:
	case <-r.stop:
		return
	}
	opening := []any{
		map[string]any{"id": ompRPCFilterID, "type": "set_event_filter", "events": ompRPCEvents},
		map[string]any{"id": ompRPCSessionID, "type": "get_session_stats"},
		map[string]any{"id": ompRPCPromptID, "type": "prompt", "message": r.prompt},
	}
	for _, c := range opening {
		if r.send(c) != nil {
			return
		}
	}
	var inbox <-chan SteerMessage
	var lateTimer, endTimer, restoreTimer <-chan time.Time
	lateGen := 0
	ack, over, ended := r.promptAck, r.runOver, r.ended
	for {
		select {
		case <-r.stop:
			return
		case <-r.uiKick:
			if !r.sendUICancels() {
				return
			}
		case <-ack:
			ack = nil
			if !isClosed(r.runOver) && r.steer != nil {
				inbox = r.steer.inbox
			}
		case <-over:
			over, inbox = nil, nil
		case gen := <-r.lateCh:
			lateGen, lateTimer = gen, time.After(ompRPCLateSteerGrace)
		case <-lateTimer:
			lateTimer = nil
			r.mu.Lock()
			fire := r.late && r.lateGen == lateGen
			r.late = false
			r.mu.Unlock()
			if fire && !isClosed(r.ended) {
				if r.send(map[string]any{"id": ompRPCRestoreID, "type": "abort_and_restore_queue"}) != nil {
					return
				}
				restoreTimer = time.After(ompRPCRestoreWait)
			}
		case <-restoreTimer:
			// No answer: end the turn without it (RunTurn builds the
			// result); every steer not seen taken waits for the next turn.
			r.restoreTimedOut = true
			r.endInput()
			return
		case <-ended:
			ended, inbox, lateTimer, restoreTimer = nil, nil, nil, nil
			if r.send(map[string]any{"id": ompRPCEndSessionID, "type": "get_session_stats"}) != nil {
				return
			}
			endTimer = time.After(ompRPCEndStatsWait)
		case <-endTimer:
			r.endInput() // no answer: close stdin anyway
			return
		case m, ok := <-inbox:
			if !ok {
				inbox = nil
				continue
			}
			switch r.sendSteer(m) {
			case steerRunOver:
				inbox = nil
			case steerOMPGone:
				return
			}
		}
	}
}

// sendSteer outcomes.
const (
	steerSent    = iota
	steerRunOver // the run ended first: held for the next turn
	steerOMPGone // the write failed: held for the next turn
)

// sendSteer writes an operator message as a steer command (writer goroutine
// only). One the run ended before it could be sent, or that omp's stdin no
// longer takes, is held: the next turn delivers it.
func (r *ompRPC) sendSteer(m SteerMessage) int {
	if isClosed(r.runOver) || isClosed(r.stop) {
		r.steer.hold(m) // the run is over: the next turn delivers it
		return steerRunOver
	}
	r.mu.Lock()
	r.seq++
	id := ompRPCSteerPrefix + fmt.Sprint(r.seq)
	r.pending[id] = m
	r.mu.Unlock()
	if r.send(map[string]any{"id": id, "type": "steer", "message": m.Text}) != nil {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
		r.steer.hold(m) // omp is gone: keep it for the next turn
		return steerOMPGone
	}
	return steerSent
}

func (r *ompRPC) sendUICancels() bool {
	r.mu.Lock()
	ids := r.ui
	r.ui = nil
	r.mu.Unlock()
	for _, id := range ids {
		if r.send(map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true}) != nil {
			return false
		}
	}
	return true
}

// armLateSteer starts the grace when the run has ended with a steer omp
// queued but no run has taken it; disarmLateSteer cancels it.
func (r *ompRPC) armLateSteer() {
	if !r.runEnded || len(r.accepted) == 0 || r.finished {
		return
	}
	r.mu.Lock()
	if r.late {
		r.mu.Unlock()
		return
	}
	r.lateGen++
	r.late = true
	gen := r.lateGen
	r.mu.Unlock()
	select {
	case <-r.lateCh: // replace a stale generation
	default:
	}
	r.lateCh <- gen
}

func (r *ompRPC) disarmLateSteer() {
	r.mu.Lock()
	r.lateGen++
	r.late = false
	r.mu.Unlock()
}

// deliver reports accepted steers delivered (live) and forgets them.
func (r *ompRPC) deliver(ms []SteerMessage) {
	for _, m := range ms {
		if r.steer.delivered != nil {
			r.steer.delivered(m)
		}
	}
}

// takeAccepted removes the first accepted steer with text, if any.
func (r *ompRPC) takeAccepted(text string) (SteerMessage, bool) {
	for i, m := range r.accepted {
		if m.Text == text {
			r.accepted = append(r.accepted[:i:i], r.accepted[i+1:]...)
			return m, true
		}
	}
	return SteerMessage{}, false
}

// parse maps one RPC stdout frame: protocol frames are handled here, the
// session events go to ompStream, and the turn's result is built when the
// prompt is over.
func (r *ompRPC) parse(line []byte) (StreamEvent, error) {
	var f ompRPCFrame
	if err := json.Unmarshal(line, &f); err != nil {
		return StreamEvent{}, fmt.Errorf("omp: parse rpc frame: %w", err)
	}
	switch f.Type {
	case "ready":
		r.readyOnce.Do(func() { close(r.ready) })
		return StreamEvent{}, fmt.Errorf("omp: rpc ready")
	case "response":
		return r.response(f)
	case "extension_ui_request":
		if ompRPCDialogs[f.Method] && f.ID != "" {
			r.mu.Lock()
			r.ui = append(r.ui, f.ID)
			r.mu.Unlock()
			select {
			case r.uiKick <- struct{}{}:
			default:
			}
		}
		return StreamEvent{}, fmt.Errorf("omp: rpc ui request %q", f.Method)
	case "prompt_result":
		if f.ID != ompRPCPromptID || r.promptDone {
			return StreamEvent{}, fmt.Errorf("omp: skip prompt_result %q", f.ID)
		}
		r.promptDone = true
		r.status = f.Status
		var pe struct {
			Message    string     `json:"message"`
			HTTPStatus flexNumber `json:"httpStatus"`
			Code       string     `json:"code"`
		}
		if len(f.Error) > 0 && json.Unmarshal(f.Error, &pe) == nil {
			r.errMsg = pe.Message
			r.errStatus, _ = pe.HTTPStatus.int()
			r.costCap = pe.Code == "cost_cap"
		}
		r.overOnce.Do(func() { close(r.runOver) })
		if f.SessionSettled {
			return r.finish()
		}
		return StreamEvent{}, fmt.Errorf("omp: prompt over; session not settled")
	case "session_settled":
		if r.promptDone {
			return r.finish()
		}
		return StreamEvent{}, fmt.Errorf("omp: session settled before the prompt's result")
	case "agent_start":
		// A run began (a background job's follow-up, or the run that takes
		// a late steer): stream it to its end as before.
		r.runEnded = false
		r.disarmLateSteer()
		return StreamEvent{}, fmt.Errorf("omp: rpc agent_start")
	case "agent_end":
		// The run's end is the prompt's result frame, not this one; a
		// terminal, yielded agent_end ends the window for steering and
		// starts the late-steer grace when a queued steer is outstanding.
		if (f.IsTerminal == nil || *f.IsTerminal) && (f.Yielded == nil || *f.Yielded) {
			r.overOnce.Do(func() { close(r.runOver) })
			r.runEnded = true
			r.armLateSteer()
		}
		return StreamEvent{}, fmt.Errorf("omp: rpc agent_end")
	case "message_end":
		if text, ok := ompUserText(f.Message); ok {
			if m, ok := r.takeAccepted(text); ok {
				r.deliver([]SteerMessage{m}) // the run took it
			}
		}
	}
	return r.stream.parse(line)
}

// ompUserText is a user message's text (string content, or its text blocks).
func ompUserText(raw json.RawMessage) (string, bool) {
	var m struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m.Role != "user" {
		return "", false
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s, true
	}
	var blocks []ompContent
	if json.Unmarshal(m.Content, &blocks) != nil {
		return "", false
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, ""), len(parts) > 0
}

// sessionIDOf reads a get_session_stats answer's sessionId.
func sessionIDOf(data json.RawMessage) string {
	var stats struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(data, &stats) == nil && ompSessionIDPattern.MatchString(stats.SessionID) {
		return stats.SessionID
	}
	return ""
}

// response handles a command response.
func (r *ompRPC) response(f ompRPCFrame) (StreamEvent, error) {
	ok := f.Success != nil && *f.Success
	switch {
	case f.ID == ompRPCSessionID && ok:
		if id := sessionIDOf(f.Data); id != "" {
			r.startID = id
			header, _ := json.Marshal(map[string]string{"type": "session", "id": id})
			return r.stream.parse(header)
		}
	case f.ID == ompRPCEndSessionID:
		if ok {
			r.endID = sessionIDOf(f.Data)
		}
		r.endInput() // the turn is over: omp may exit
	case f.ID == ompRPCRestoreID:
		r.restored()
		return r.finish()
	case f.ID == ompRPCPromptID && !ok:
		// Refused before it reached the agent.
		var msg string
		if json.Unmarshal(f.Error, &msg) != nil || msg == "" {
			msg = "omp refused the prompt"
		}
		r.promptDone, r.status, r.errMsg = true, "error", msg
		r.overOnce.Do(func() { close(r.runOver) })
		return r.finish()
	case f.ID == ompRPCPromptID:
		var data struct {
			AgentInvoked *bool `json:"agentInvoked"`
		}
		if json.Unmarshal(f.Data, &data) == nil && data.AgentInvoked != nil && !*data.AgentInvoked {
			// Finished locally (a slash command): no prompt_result follows.
			r.promptDone, r.status = true, "completed"
			r.overOnce.Do(func() { close(r.runOver) })
			return r.finish()
		}
		r.ackOnce.Do(func() { close(r.promptAck) })
	case strings.HasPrefix(f.ID, ompRPCSteerPrefix):
		r.mu.Lock()
		m, known := r.pending[f.ID]
		delete(r.pending, f.ID)
		r.mu.Unlock()
		switch {
		case !known:
		case ok:
			r.accepted = append(r.accepted, m) // queued: delivered once taken
			r.armLateSteer()
		default:
			r.steer.hold(m) // refused: the next turn delivers it
		}
	}
	return StreamEvent{}, fmt.Errorf("omp: rpc response %q", f.ID)
}

// restored applies the abort_and_restore_queue answer: every accepted
// steer the run was not seen taking waits for the next turn, listed in the
// reply or not. The reply cannot vouch for the rest: it can be truncated
// (data.truncated drops entries, rpc-mode.ts:793-799), and omp's steer
// answer is a success even for input it never queued.
func (r *ompRPC) restored() {
	for _, m := range r.accepted {
		r.steer.hold(m)
	}
	r.accepted = nil
}

// finish builds the turn's result event once and starts the close: the
// writer asks get_session_stats once more, then stdin is closed so omp
// drains, disposes the session and exits. A steer is delivered only when
// its user message_end was seen; whatever is still accepted is held for
// the next turn by close (a settled session does not prove omp queued it:
// rpc-mode.ts:2358-2361 answers success whatever dispatchOrderedUserInput
// did with it, e.g. an input handler consuming it, :2200-2208).
func (r *ompRPC) finish() (StreamEvent, error) {
	if r.finished {
		return StreamEvent{}, fmt.Errorf("omp: turn already over")
	}
	r.finished = true
	r.disarmLateSteer()
	r.endOnce.Do(func() { close(r.ended) })
	ev := r.stream.result()
	switch r.status {
	case "error":
		msg, status, costCap := r.errMsg, r.errStatus, r.costCap
		if msg == "" {
			// No message in the prompt_result: the stream's own failure,
			// with the status and cost-cap reading print mode gives it.
			if msg = r.stream.failureMessage(); msg != "" {
				status = cmp.Or(status, r.stream.lastStatus)
				costCap = costCap || msg == r.stream.costCapMsg
			} else {
				msg = "omp reported an error"
			}
		}
		classifyOMPFailure(&ev, msg, status, costCap)
	case "aborted":
		if !ev.IsError {
			ev.IsError, ev.ResultText = true, "omp aborted the turn"
		}
	}
	return ev, nil
}

// unansweredRestore is the turn's result when abort_and_restore_queue went
// unanswered for ompRPCRestoreWait and stdin was closed without it (call
// after runCLITurn returned; close has then held every steer not seen
// taken for the next turn).
func (r *ompRPC) unansweredRestore() (StreamEvent, bool) {
	if !r.restoreTimedOut || r.finished {
		return StreamEvent{}, false
	}
	ev, _ := r.finish()
	return ev, true
}

// endSessionID is the session id omp reported at the turn's end ("" when
// the closing get_session_stats went unanswered or failed), and whether it
// differs from the one reported at its start. Without an opening answer the
// start is unknown, so the id is not reported moved.
func (r *ompRPC) endSessionID() (id string, moved bool) {
	return r.endID, r.startID != "" && r.endID != "" && r.endID != r.startID
}
