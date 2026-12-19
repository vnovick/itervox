package agent

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// TestAgentLogRunnersAreTheBackends: the stream reader names each runner's
// log lines after its backend ("omp: text"), and the readers of those lines
// (domain.AgentLogKind: the dashboard's log parser, the buffer's sub-agent
// count) know every backend. A backend missing there showed bare
// "omp: text" lines with the text dropped, and no sub-agents.
func TestAgentLogRunnersAreTheBackends(t *testing.T) {
	for _, b := range config.SupportedBackends {
		kind, ok := domain.AgentLogKind(b + ": text")
		assert.True(t, ok, "%s's log lines are read", b)
		assert.Equal(t, "text", kind)
	}
	for _, name := range []string{
		cursorTurn("", nil, "").name,
		customTurn("", nil, "", nil).name,
		ompTurn("", nil, "", &ompStream{}).name,
		ompRPCTurn("", nil, "", nil).name,
		openCodeTurn("", nil, "", &openCodeStream{}).name,
	} {
		assert.True(t, slices.Contains(config.SupportedBackends, name), "runner %q logs under its backend's name", name)
	}
}

// TestSessionLogShowsSubagentCallsAsTheLiveLogDoes: a sub-agent call read
// back from a session log file is a "subagent" entry with its description,
// as the live log shows it, not a plain action.
func TestSessionLogShowsSubagentCallsAsTheLiveLogDoes(t *testing.T) {
	claude := streamLineToEntriesWith([]byte(`{"type":"assistant","message":{"content":[`+
		`{"type":"tool_use","id":"tu_1","name":"Task","input":{"description":"find the callers"}},`+
		`{"type":"tool_use","id":"tu_2","name":"Bash","input":{"command":"go test ./..."}}]}}`), ParseLine, "s1")
	if assert.Len(t, claude, 2) {
		assert.Equal(t, "subagent", claude[0].Event)
		assert.Equal(t, "Task", claude[0].Tool)
		assert.Equal(t, "find the callers", claude[0].Message)
		assert.Equal(t, "action", claude[1].Event)
		assert.Equal(t, "Bash — go test ./...", claude[1].Message)
	}
	codex := streamLineToEntriesWith([]byte(`{"type":"item.completed","item":{"id":"i1","type":"collab_tool_call","tool":"spawn_agent","prompt":"fix the flaky test"}}`), ParseCodexLine, "s1")
	if assert.Len(t, codex, 1) {
		assert.Equal(t, "subagent", codex[0].Event)
		assert.Equal(t, "spawn_agent", codex[0].Tool)
	}
}
