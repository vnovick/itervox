package agent

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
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
//     (the turn started) and before the run's terminal agent_end; its
//     success response is the delivery report (live).
//   - The turn ends with the prompt's prompt_result {id, agentInvoked,
//     status: completed|aborted|error, error?: {message, httpStatus?,
//     code?: "cost_cap"}, sessionSettled} (RpcPromptResultFrame,
//     rpc-types.ts:292). sessionSettled false means background work can
//     still wake the agent; session_settled (rpc-types.ts:312) follows once
//     it has, as print mode keeps running until its background jobs end. A
//     prompt finished locally answers success with data.agentInvoked false
//     and no prompt_result follows (docs/rpc.md "prompt payload").
//   - Then itervox closes stdin: omp drains accepted work, disposes the
//     session and exits 0 (rpc-mode.ts:3322-3342).
//   - --no-ui runs extensions headless: dialogs resolve to their defaults
//     and tool approval prompts fail closed (rpc-mode.ts:2093, docs/rpc.md
//     "Extension UI Sub-Protocol"), as in print mode. Should a dialog
//     request arrive anyway, it is answered {type: "extension_ui_response",
//     id, cancelled: true} (rpc-types.ts:1037), so the turn never waits.

// RPC command ids itervox uses; steer ids are ompRPCSteerPrefix + a number.
const (
	ompRPCFilterID    = "itervox-filter"
	ompRPCSessionID   = "itervox-session"
	ompRPCPromptID    = "itervox-prompt"
	ompRPCSteerPrefix = "itervox-steer-"
)

// ompRPCEvents are the session events the RPC turn subscribes to: the ones
// ompStream reads.
var ompRPCEvents = []string{"message_end", "tool_execution_start", "tool_execution_update", "tool_execution_end", "agent_end", "notice"}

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

	ready, promptAck, runOver, stop, done             chan struct{}
	readyOnce, ackOnce, overOnce, stopOnce, closeOnce sync.Once

	mu      sync.Mutex
	pending map[string]SteerMessage // written steers awaiting their response
	seq     int
	ui      []string      // dialog ids to cancel
	uiKick  chan struct{} // cap 1: ui has entries

	// readLines goroutine only.
	promptDone bool   // prompt_result seen
	status     string // its status
	errMsg     string // its error message
	errStatus  int    // its error httpStatus
	costCap    bool   // its error code is cost_cap
	finished   bool   // the turn's result was produced
}

func newOMPRPC(stream *ompStream, steer *Steering, prompt string) *ompRPC {
	return &ompRPC{
		stream: stream, steer: steer, prompt: prompt,
		ready: make(chan struct{}), promptAck: make(chan struct{}), runOver: make(chan struct{}),
		stop: make(chan struct{}), done: make(chan struct{}),
		pending: map[string]SteerMessage{}, uiKick: make(chan struct{}, 1),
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
// operator message while the run lasts, and dialog cancellations.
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
	ack, over := r.promptAck, r.runOver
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
		case m, ok := <-inbox:
			if !ok {
				inbox = nil
				continue
			}
			if isClosed(r.runOver) || isClosed(r.stop) {
				r.steer.hold(m) // the run is over: the next turn delivers it
				inbox = nil
				continue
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
				return
			}
		}
	}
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
	case "agent_end":
		// The run's end is the prompt's result frame, not this one; a
		// terminal, yielded agent_end only ends the window for steering.
		if (f.IsTerminal == nil || *f.IsTerminal) && (f.Yielded == nil || *f.Yielded) {
			r.overOnce.Do(func() { close(r.runOver) })
		}
		return StreamEvent{}, fmt.Errorf("omp: rpc agent_end")
	}
	return r.stream.parse(line)
}

// response handles a command response.
func (r *ompRPC) response(f ompRPCFrame) (StreamEvent, error) {
	ok := f.Success != nil && *f.Success
	switch {
	case f.ID == ompRPCSessionID && ok:
		var stats struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(f.Data, &stats) == nil && ompSessionIDPattern.MatchString(stats.SessionID) {
			header, _ := json.Marshal(map[string]string{"type": "session", "id": stats.SessionID})
			return r.stream.parse(header)
		}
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
			if r.steer.delivered != nil {
				r.steer.delivered(m)
			}
		default:
			r.steer.hold(m) // refused: the next turn delivers it
		}
	}
	return StreamEvent{}, fmt.Errorf("omp: rpc response %q", f.ID)
}

// finish builds the turn's result event once and closes omp's stdin, so omp
// drains, disposes the session and exits.
func (r *ompRPC) finish() (StreamEvent, error) {
	if r.finished {
		return StreamEvent{}, fmt.Errorf("omp: turn already over")
	}
	r.finished = true
	r.endInput()
	ev := r.stream.result()
	switch r.status {
	case "error":
		msg := r.errMsg
		if msg == "" {
			msg = cmp.Or(r.stream.failureMessage(), "omp reported an error")
		}
		ev.IsError, ev.ResultText, ev.Limit, ev.IsInputRequired = true, msg, nil, false
		if !r.costCap {
			ev.Limit = openCodeLimit(msg, r.errStatus)
		}
		if !ev.Limit.Terminal() {
			ev.IsInputRequired = isInputRequiredMsg(msg)
		}
	case "aborted":
		if !ev.IsError {
			ev.IsError, ev.ResultText = true, "omp aborted the turn"
		}
	}
	return ev, nil
}
