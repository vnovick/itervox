package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// Oh My Pi `omp -p --mode json` event stream.
//
// Ground truth: oh-my-pi 19.4.2 (github.com/can1357/oh-my-pi),
// packages/coding-agent/src/modes/print-mode.ts. The first line is the
// session header (runPrintModeCore, `session.sessionManager.getHeader()`;
// SessionHeader in src/session/session-entries.ts, docs/session.md):
//
//	{"type": "session", "version": 3, "id": "<UUIDv7>", "cwd": …}
//
// then every AgentSessionEvent as printableEvent shapes it
// (src/session/agent-session-events.ts over packages/agent/src/types.ts
// AgentEvent; loop ends through src/session/loop-end-wire.ts toWireEvent).
// None of them carries the session id. The ones read here:
//
//   - message_end {message} — a completed message. For role "assistant"
//     (packages/ai/src/types.ts AssistantMessage): content [{type: "text",
//     text} | {type: "thinking", thinking, narration?} | {type: "toolCall",
//     …}], usage {input, output, cacheRead, cacheWrite, totalTokens, cost:
//     {input, output, cacheRead, cacheWrite, total}} (packages/catalog/src/
//     types.ts Usage; input is non-cached input, output includes thinking),
//     stopReason "stop"|"length"|"toolUse"|"error"|"aborted", errorMessage?,
//     errorStatus?. User and toolResult messages are skipped.
//   - tool_execution_start {toolCallId, toolName, args, intent?}
//   - tool_execution_end {toolCallId, toolName, result, isError?} — no args;
//     the stream pairs it with its start by toolCallId.
//   - agent_end {messages, isTerminal, yielded} — one per stopped model
//     loop; isTerminal is false while the run goes on (a background-job
//     result or a retry resumes it). The last one ends the run.
//   - tool_execution_update {toolCallId, toolName, args, partialResult} —
//     a running call's progress; only a task call's is read, for its
//     subagents' spend (omp_subagents.go), and it is never an event.
//   - notice {level, message, source?} — level "error" with source
//     "cost-gate" (src/session/cost-gate.ts) is a --max-cost refusal; the
//     run then exits 3.
//
// There is no error event: a failed turn is an assistant message with
// stopReason "error" (or "aborted") and errorMessage, and the process exits
// nonzero (print-mode.ts terminalFailure). An earlier failed request that
// omp retries (auto_retry_start/end) is followed by further messages, so
// only the last assistant message decides. A question or approval prompt
// cannot be shown in print mode: the call is refused and the model told
// (docs/approval-mode.md), so the sentinel is the only input-required path.

type ompRawEvent struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"` // session header
	Message    json.RawMessage `json:"message"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	IsError    bool            `json:"isError"`
	IsTerminal *bool           `json:"isTerminal"`
	Level      string          `json:"level"`
	Source     string          `json:"source"`
}

type ompMessage struct {
	Role    string       `json:"role"`
	Content []ompContent `json:"content"`
	// Usage is decoded by ompUsageSpend, the one reader of a catalog Usage
	// (the stream, the session files and the subagent rows).
	Usage        json.RawMessage `json:"usage"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	ErrorStatus  flexNumber      `json:"errorStatus"`
}

type ompContent struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Thinking  string `json:"thinking"`
	Narration bool   `json:"narration"`
}

// omp StreamEvent subtypes (system events).
const ompSubtypeTurnEnd = "omp_turn_end"

// ParseOMPLine maps one `omp --mode json` line to a StreamEvent, without
// the per-turn state ompStream adds (tool arguments by call id, the
// result at the run's end). The session header is a system "init" event
// carrying the session id; an assistant message_end a text event with its
// usage and cost (cost is read by ompStream); tool_execution_start an
// in-progress tool call and tool_execution_end a completed one; a terminal
// agent_end a system event ompStream turns into the turn's result; an
// error notice an error event. Other line types return an error so
// readLines skips them.
func ParseOMPLine(line []byte) (StreamEvent, error) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" {
		return StreamEvent{}, fmt.Errorf("omp: empty line")
	}
	var raw ompRawEvent
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return StreamEvent{}, fmt.Errorf("omp: parse line: %w", err)
	}
	switch raw.Type {
	case "session":
		if raw.ID == "" {
			return StreamEvent{}, fmt.Errorf("omp: session header without id")
		}
		return StreamEvent{Type: EventSystem, Subtype: "init", SessionID: raw.ID}, nil
	case "message_end":
		var msg ompMessage
		if len(raw.Message) == 0 || json.Unmarshal(raw.Message, &msg) != nil || msg.Role != "assistant" {
			return StreamEvent{}, fmt.Errorf("omp: skip non-assistant message_end")
		}
		ev := StreamEvent{Type: EventAssistant, TextBlocks: msg.texts()}
		if len(ev.TextBlocks) > 0 {
			ev.Message = ev.TextBlocks[0]
		}
		if u := ompUsageSpend(msg.Usage); u != nil {
			ev.Usage = u.usage
			if u.costKnown {
				c := u.cost
				ev.CostUSD = &c
			}
		}
		return ev, nil
	case "tool_execution_start":
		return StreamEvent{Type: EventAssistant, InProgress: true,
			ToolCalls: []ToolCall{{Name: raw.ToolName, Input: ompToolInput(raw.Args, "")}}}, nil
	case "tool_execution_end":
		status := "completed"
		if raw.IsError {
			status = "error"
		}
		return StreamEvent{Type: EventAssistant,
			ToolCalls: []ToolCall{{Name: raw.ToolName, Input: ompToolInput(nil, status)}}}, nil
	case "agent_end":
		if raw.IsTerminal != nil && !*raw.IsTerminal {
			return StreamEvent{}, fmt.Errorf("omp: skip non-terminal agent_end")
		}
		return StreamEvent{Type: EventSystem, Subtype: ompSubtypeTurnEnd}, nil
	case "notice":
		if raw.Level != "error" {
			return StreamEvent{}, fmt.Errorf("omp: skip %s notice", raw.Level)
		}
		var text struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal([]byte(trimmed), &text)
		return StreamEvent{Type: EventError, Subtype: raw.Source, Message: text.Message}, nil
	}
	return StreamEvent{}, fmt.Errorf("omp: skip event type %q", raw.Type)
}

// texts are the message's answer text: its text blocks, and thinking blocks
// the provider marked as narration (prose to the user, which omp's own
// print mode presents as answer text).
func (m ompMessage) texts() []string {
	var out []string
	for _, c := range m.Content {
		switch {
		case c.Type == "text" && strings.TrimSpace(c.Text) != "":
			out = append(out, c.Text)
		case c.Type == "thinking" && c.Narration && strings.TrimSpace(c.Thinking) != "":
			out = append(out, c.Thinking)
		}
	}
	return out
}

// ompToolInput is a tool call's arguments plus its status, in the shape
// toolDescription and ToolTarget read (ToolTarget drops the status again).
func ompToolInput(args json.RawMessage, status string) json.RawMessage {
	m := map[string]any{}
	if len(args) > 0 {
		var in map[string]any
		if json.Unmarshal(args, &in) == nil {
			maps.Copy(m, in)
		}
	}
	if status != "" {
		m["status"] = status
	}
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// ompStream is one turn's parse state: the session id from the header,
// the summed request cost (the main agent's and its subagents'), each
// running tool call's arguments (the end event carries none), the last
// assistant message's outcome, and whether the run's end was seen.
type ompStream struct {
	sessionID string
	cost      float64
	costKnown bool
	toolArgs  map[string]json.RawMessage

	lastText   string // the last assistant message's text
	lastFailed bool   // the last assistant message stopped with "error"
	lastError  string // its errorMessage
	lastStatus int    // its errorStatus
	costCapMsg string // a cost-gate refusal notice
	errNotice  string // the last other error notice (a failure text when the run's end was not read)
	sawEnd     bool   // a terminal agent_end became the turn's result

	// Subagent spend (omp_subagents.go): subagents already counted, and
	// settled progress rows of task calls still running, by call id.
	subCounted map[string]bool
	subPending map[string]*ompPendingRows
}

func (s *ompStream) parse(line []byte) (StreamEvent, error) {
	ev, err := ParseOMPLine(line)
	if err != nil {
		// A task call's progress (skipped as an event) can carry the spend
		// of its finished background subagents.
		s.observeTaskUpdate(line)
		return ev, err
	}
	if s.sessionID == "" && ev.SessionID != "" {
		s.sessionID = ev.SessionID
	}
	ev.SessionID = s.sessionID
	switch {
	case ev.Type == EventSystem && ev.Subtype == ompSubtypeTurnEnd:
		return s.result(), nil
	case ev.Type == EventError:
		switch {
		case ev.Subtype == "cost-gate" && ev.Message != "":
			s.costCapMsg = ev.Message
		case ev.Message != "":
			s.errNotice = ev.Message
		}
	case ev.Type == EventAssistant && len(ev.ToolCalls) == 1:
		if !ev.InProgress && ev.ToolCalls[0].Name == "task" {
			s.observeTaskEnd(line, &ev)
		}
		s.pairToolCall(line, &ev)
	case ev.Type == EventAssistant:
		s.observeAssistant(line, ev)
	}
	if ev.CostUSD != nil {
		s.cost += *ev.CostUSD
		s.costKnown = true
		ev.CostUSD = nil // ApplyEvent reads cost from result events only
	}
	return ev, nil
}

// pairToolCall remembers a started call's arguments and gives them back to
// its end event, so a completed call shows its target.
func (s *ompStream) pairToolCall(line []byte, ev *StreamEvent) {
	var ids struct {
		ToolCallID string          `json:"toolCallId"`
		Args       json.RawMessage `json:"args"`
	}
	if json.Unmarshal(line, &ids) != nil || ids.ToolCallID == "" {
		return
	}
	if ev.InProgress {
		if s.toolArgs == nil {
			s.toolArgs = map[string]json.RawMessage{}
		}
		s.toolArgs[ids.ToolCallID] = ids.Args
		return
	}
	args, ok := s.toolArgs[ids.ToolCallID]
	if !ok {
		return
	}
	delete(s.toolArgs, ids.ToolCallID)
	var status map[string]any
	_ = json.Unmarshal(ev.ToolCalls[0].Input, &status)
	st, _ := status["status"].(string)
	ev.ToolCalls[0].Input = ompToolInput(args, st)
}

// observeAssistant records the outcome of an assistant message: the last
// one decides the turn.
func (s *ompStream) observeAssistant(line []byte, ev StreamEvent) {
	var wrap struct {
		Message ompMessage `json:"message"`
	}
	if json.Unmarshal(line, &wrap) != nil {
		return
	}
	m := wrap.Message
	s.lastText = strings.Join(ev.TextBlocks, "\n")
	s.lastFailed = m.StopReason == "error"
	s.lastError, s.lastStatus = "", 0
	if s.lastFailed {
		s.lastError = m.ErrorMessage
		s.lastStatus, _ = m.ErrorStatus.int()
	}
}

// failureMessage is the turn's own failure text: a cost-gate refusal, else
// the last assistant message's error ("" when it did not fail).
func (s *ompStream) failureMessage() string {
	if s.costCapMsg != "" {
		return s.costCapMsg
	}
	if s.lastFailed {
		if s.lastError != "" {
			return s.lastError
		}
		return "omp reported an error"
	}
	return ""
}

// result is the turn's result event, built at the run's terminal agent_end
// from the last assistant message.
func (s *ompStream) result() StreamEvent {
	s.sawEnd = true
	ev := StreamEvent{Type: EventResult, SessionID: s.sessionID}
	if msg := s.failureMessage(); msg != "" {
		classifyOMPFailure(&ev, msg, s.lastStatus, msg == s.costCapMsg)
		return ev
	}
	ev.ResultText = s.lastText
	return ev
}

// classifyOMPFailure makes ev the failed result msg describes: print mode's
// result and the RPC turn's prompt_result share it. A vendor limit is
// classified as OpenCode's errors are (limit); a cost-gate refusal
// (costCap) is the operator's own cap, not a vendor limit.
func classifyOMPFailure(ev *StreamEvent, msg string, status int, costCap bool) {
	ev.IsError, ev.ResultText, ev.Limit, ev.IsInputRequired = true, msg, nil, false
	if !costCap {
		ev.Limit = openCodeLimit(msg, status)
	}
	if !ev.Limit.Terminal() {
		ev.IsInputRequired = isInputRequiredMsg(msg)
	}
}

// limit classifies a failure message the way OpenCode's errors are: the
// shared text classifier, or an HTTP 429 as a throttle. A cost-gate
// refusal is the operator's own cap, not a vendor limit.
func (s *ompStream) limit(msg string) *LimitSignal {
	if msg == s.costCapMsg {
		return nil
	}
	return openCodeLimit(msg, s.lastStatus)
}
