package server

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
)

// parseLogStreamCursor reads the "<epoch>-<seq>" Last-Event-ID format used by
// handleIssueLogStream's resume-by-sequence contract (CORE-003; see
// logbuffer.Buffer.GetSince's doc comment for the full semantics).
//
//   - An empty header means "first connect": (0, 0, false) — GetSince
//     ignores epoch/cursor entirely in this case and just returns the
//     current window.
//   - A well-formed "<epoch>-<seq>" header returns (epoch, seq, true).
//   - Any other non-empty header (malformed, or a bare integer from a
//     pre-CORE-003 client reconnecting after a hot upgrade) returns
//     (0, -1, true): hasCursor=true with a cursor value that can never be
//     >= any real base, so GetSince always resolves it to a gap rather than
//     risking a silent replay of a numbering scheme it cannot interpret.
func parseLogStreamCursor(h string) (epoch uint32, cursor int64, hasCursor bool) {
	if h == "" {
		return 0, 0, false
	}
	epochStr, seqStr, ok := strings.Cut(h, "-")
	if ok {
		e, errE := strconv.ParseUint(epochStr, 10, 32)
		s, errS := strconv.ParseInt(seqStr, 10, 64)
		if errE == nil && errS == nil && s >= 0 {
			return uint32(e), s, true
		}
	}
	return 0, -1, true
}

// skipEntry returns true for internal lifecycle events that are noise in the timeline.
// Operates on already-parsed BufLogEntry fields rather than string-prefix matching.
func skipEntry(e bufLogEntry) bool {
	if e.Level == "DEBUG" {
		return true
	}
	// Every runner's session-started and turn-done lines (domain.AgentLogKind).
	switch kind, _ := domain.AgentLogKind(e.Msg); kind {
	case "session started", "turn done":
		return true
	}
	return false
}

// buildDetailJSON builds a compact JSON detail string for shell completions.
// Fields are omitted when empty so the Detail field stays minimal.
// Uses a struct for deterministic key ordering in the JSON output.
func buildDetailJSON(status, exitCode, outputSize string) string {
	type detail struct {
		Status     string `json:"status,omitempty"`
		ExitCode   *int   `json:"exit_code,omitempty"`
		OutputSize *int   `json:"output_size,omitempty"`
	}
	d := detail{Status: status}
	if exitCode != "" {
		if n, err := strconv.Atoi(exitCode); err == nil {
			d.ExitCode = &n
		}
	}
	if outputSize != "" {
		if n, err := strconv.Atoi(outputSize); err == nil {
			d.OutputSize = &n
		}
	}
	if d.Status == "" && d.ExitCode == nil && d.OutputSize == nil {
		return ""
	}
	b, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(b)
}

// bufLogEntry is a package-local alias for domain.BufLogEntry.
// The canonical definition lives in internal/domain, shared with the orchestrator.
type bufLogEntry = domain.BufLogEntry

// parseLogLine converts a JSON log buffer line into a structured IssueLogEntry.
// Returns (entry, false) for valid entries, (zero, true) to signal skip.
func parseLogLine(line string) (IssueLogEntry, bool) {
	var e bufLogEntry
	if err := json.Unmarshal([]byte(line), &e); err != nil {
		// Non-JSON line (e.g. legacy entry) — skip rather than panic.
		return IssueLogEntry{}, true
	}

	if skipEntry(e) {
		return IssueLogEntry{}, true
	}

	entry := IssueLogEntry{Level: e.Level, Time: e.Time, SessionID: e.SessionID}

	// An agent's own lines, from any runner ("claude: text", "omp: subagent",
	// …), then the worker's.
	kind, _ := domain.AgentLogKind(e.Msg) // "" for a line no runner logged
	switch {
	case kind == "text":
		entry.Event = "text"
		entry.Message = e.Text
	case kind == "subagent":
		entry.Event = "subagent"
		entry.Tool = e.Tool
		entry.Message = domain.SubagentLogMessage(e.Tool, e.Description)
	case kind == "action_started":
		entry.Event = "action"
		entry.Tool = e.Tool
		entry.Message = domain.ActionLogMessage(e.Tool, e.Description) + "…"
	case kind == "action_detail":
		entry.Event = "action"
		entry.Tool = e.Tool
		entry.Detail = buildDetailJSON(e.Status, e.ExitCode, e.OutputSize)
		entry.Message = e.Tool + " completed"
		if e.ExitCode != "" && e.ExitCode != "0" {
			entry.Message = e.Tool + " failed (exit:" + e.ExitCode + ")"
		}
	case kind == "action":
		entry.Event = "action"
		entry.Tool = e.Tool
		entry.Message = domain.ActionLogMessage(e.Tool, e.Description)
	case kind == "todo":
		entry.Event = "action"
		entry.Tool = "TodoWrite"
		task := e.Task
		if task == "" {
			task = e.Msg
		}
		entry.Message = "☐ " + task
	case e.Msg == "worker: pr_opened":
		entry.Event = "pr"
		entry.Message = "✓ PR opened: " + e.URL
	case e.Msg == "worker: turn_summary":
		entry.Event = "turn"
		entry.Message = e.Summary
	case e.Msg == "worker: turn failed":
		entry.Event = "error"
		if e.Detail != "" {
			entry.Message = e.Detail
		} else {
			entry.Message = "turn failed"
		}
	default:
		// `AUTOMATION FIRED · <id>` blocks must surface
		// as a dedicated event so the frontend's automation chip catches them.
		if strings.HasPrefix(e.Msg, "AUTOMATION FIRED · ") {
			entry.Event = "automation"
			entry.Message = e.Msg
			break
		}
		switch e.Level {
		case "ERROR":
			entry.Event = "error"
			entry.Message = e.Msg
		case "WARN":
			entry.Event = "warn"
			entry.Message = e.Msg
		default:
			entry.Event = "info"
			entry.Message = e.Msg
		}
	}

	return entry, false
}
