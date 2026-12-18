package agent

import (
	"context"
	"slices"
	"strings"
)

// Event type constants emitted by a supported agent CLI stream.
const (
	EventSystem    = "system"
	EventAssistant = "assistant"
	EventResult    = "result"
)

// TurnResult holds the outcome of a single agent subprocess turn.
type TurnResult struct {
	SessionID         string
	InputTokens       int
	CachedInputTokens int
	OutputTokens      int
	TotalTokens       int
	// CacheReadTokens / CacheCreationTokens are Claude's prompt-cache
	// counts from the turn's result event; zero for a backend that reports
	// none. They are not part of TotalTokens.
	CacheReadTokens     int
	CacheCreationTokens int
	LastText            string   // most recent assistant text block
	AllTextBlocks       []string // all assistant text blocks across the turn, for tracker comments
	Failed              bool
	InputRequired       bool
	FailureText         string // result field from the error event, or stderr output
	ResultText          string // result field from a successful result event
	// OversizeLines counts stdout lines the stream reader skipped without
	// buffering them (CORE-002): a non-terminal line over
	// maxNonTerminalLineBytes, or a line whose top-level "type" is not found
	// within streamDetectBudgetBytes. Exposed per turn so CORE-045 can export
	// itervox_agent_lines_oversize_total.
	OversizeLines int
	// LastLimit is the most significant vendor limit signal seen during the
	// turn (CORE-050). Kept even when the runner also returns an error.
	LastLimit *LimitSignal
	// CostUSD is the session-cumulative estimated cost from the turn's
	// result event (Claude's total_cost_usd, CORE-091); nil when unknown.
	CostUSD *float64
	// LastToolName / LastToolTarget describe the turn's most recent tool
	// call (#215): its name and its target (a file path, a command, a
	// pattern) from ToolTarget, which never reads the tool's output. Set for
	// a call that is still running (Codex item.started) too.
	LastToolName   string
	LastToolTarget string
	// ToolCalls counts the turn's completed tool calls (#215).
	ToolCalls int
	// OpenSubagents are the tool_use ids of the sub-agents this turn started
	// (IsSubagentTool) whose results have not come back yet. Only streams
	// that carry tool_use ids (Claude) fill it.
	OpenSubagents []string
}

// Logger is a minimal structured logging interface, satisfied by *slog.Logger.
type Logger interface {
	Info(msg string, args ...any)
	Debug(msg string, args ...any)
	Warn(msg string, args ...any)
}

// Runner is the interface for executing a single agent turn.
// Real implementations spawn an agent subprocess; FakeRunner is used in tests.
// log should be pre-seeded with issue context (e.g. issue_identifier) so that
// Claude's live output appears in the log stream with filterable attributes.
// workerHost: if non-empty, the command is executed on that SSH host.
// logDir: if non-empty, the CLAUDE_CODE_LOG_DIR env var is set to this path so
// the agent writes full session logs (including sub-agents) to disk.
// onProgress, if non-nil, is called after each event ReportsProgress accepts
// with the partial TurnResult so callers can stream live token/message
// updates to the dashboard.
type Runner interface {
	RunTurn(ctx context.Context, log Logger, onProgress func(TurnResult), sessionID *string, prompt, workspacePath, command, workerHost, logDir string, readTimeoutMs, turnTimeoutMs int, permissionMode PermissionMode) (TurnResult, error)
}

// FinalizeResult performs end-of-turn checks on an accumulated TurnResult.
// It scans the assistant text blocks for the input-required sentinel token
// and sets r.InputRequired accordingly.
//
// The project's WORKFLOW.md instructs agents to emit the
// <!-- itervox:needs-input --> sentinel on its own line when they need
// human input before continuing. This is the deterministic fast path shared by
// all backend parsers. The orchestrator may run an additional deterministic
// fallback for successful turns that did not emit an explicit signal, but
// FinalizeResult itself stays literal and backend-agnostic.
//
// Detection order:
//  1. Parser already set InputRequired (e.g. codex turn.failed "human turn") — keep it
//  2. Sentinel token in assistant text or result text
//
// This unifies detection across all backends — Claude and Codex both
// finalize their TurnResults the same way.
func FinalizeResult(r TurnResult) TurnResult {
	if r.InputRequired {
		return r
	}
	if len(r.AllTextBlocks) == 0 && r.ResultText == "" {
		return r
	}
	// Build the check text from text blocks (where the sentinel appears)
	// plus the result text (some agents put the sentinel in the summary).
	combined := strings.Join(r.AllTextBlocks, "\n")
	if r.ResultText != "" {
		combined += "\n" + r.ResultText
	}
	if IsSentinelInputRequired(combined) {
		r.InputRequired = true
	}
	return r
}

// ReportsProgress reports whether the stream reader hands the partial result
// to onProgress once ev is folded into after: a completed assistant event, a
// system event, and any line that changed how many sub-agents are open — a
// sub-agent comes back on a Claude "user" line, and the run context sends
// that at once. Other lines (tool results, an item starting) would only
// churn the dashboard. openBefore is len(OpenSubagents) before ev.
func ReportsProgress(ev StreamEvent, openBefore int, after TurnResult) bool {
	if len(after.OpenSubagents) != openBefore {
		return true
	}
	return (ev.Type == EventAssistant || ev.Type == EventSystem) && !ev.InProgress
}

// ApplyEvent merges a StreamEvent into the accumulated TurnResult.
func ApplyEvent(r TurnResult, ev StreamEvent) TurnResult {
	// CORE-050: every event type may carry a limit signal (rate_limit_event,
	// api_retry, result, Codex error / turn.failed). It never sets Failed by
	// itself — only a result event does.
	r.LastLimit = mergeLimit(r.LastLimit, ev.Limit)
	// #215: the latest tool call, started or completed. Its target comes
	// from the call's input with every output field dropped (ToolTarget).
	if ev.Type == EventAssistant && len(ev.ToolCalls) > 0 {
		tc := ev.ToolCalls[len(ev.ToolCalls)-1]
		r.LastToolName = tc.Name
		r.LastToolTarget = ToolTarget(tc.Name, tc.Input)
		if !ev.InProgress {
			r.ToolCalls += len(ev.ToolCalls)
		}
	}
	// The sub-agents the turn started and has not heard back from yet.
	// Clone or clip before changing the list: an earlier TurnResult value
	// keeps its own.
	if ev.Type == EventAssistant && !ev.InProgress {
		for _, tc := range ev.ToolCalls {
			if tc.ID != "" && IsSubagentTool(tc.Name) && !slices.Contains(r.OpenSubagents, tc.ID) {
				r.OpenSubagents = append(slices.Clip(r.OpenSubagents), tc.ID)
			}
		}
	}
	if len(ev.ToolResults) > 0 && len(r.OpenSubagents) > 0 {
		r.OpenSubagents = slices.DeleteFunc(slices.Clone(r.OpenSubagents), func(id string) bool {
			return slices.Contains(ev.ToolResults, id)
		})
	}
	switch ev.Type {
	case EventSystem:
		if r.SessionID == "" {
			r.SessionID = ev.SessionID
		}
	case EventAssistant:
		// InProgress events (item.started) carry no token counts or text; skip
		// accumulation to avoid polluting AllTextBlocks if the parser ever adds text.
		if ev.InProgress {
			break
		}
		r.InputTokens += ev.Usage.InputTokens
		r.CachedInputTokens += ev.Usage.CachedInputTokens
		r.OutputTokens += ev.Usage.OutputTokens
		r.TotalTokens = r.InputTokens + r.OutputTokens
		if len(ev.TextBlocks) > 0 {
			r.LastText = ev.TextBlocks[len(ev.TextBlocks)-1]
			r.AllTextBlocks = append(r.AllTextBlocks, ev.TextBlocks...)
		}
	case EventResult:
		r.InputTokens += ev.Usage.InputTokens
		r.CachedInputTokens += ev.Usage.CachedInputTokens
		r.OutputTokens += ev.Usage.OutputTokens
		r.TotalTokens = r.InputTokens + r.OutputTokens
		r.CacheReadTokens += ev.Usage.CacheReadTokens
		r.CacheCreationTokens += ev.Usage.CacheCreationTokens
		if ev.SessionID != "" {
			r.SessionID = ev.SessionID
		}
		if ev.CostUSD != nil {
			c := *ev.CostUSD
			r.CostUSD = &c
		}
		if ev.IsError {
			r.Failed = true
			r.FailureText = ev.ResultText
		} else {
			r.ResultText = ev.ResultText
		}
		if ev.IsInputRequired {
			r.InputRequired = true
		}
	}
	return r
}
