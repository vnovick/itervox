package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAgentLogKind(t *testing.T) {
	for msg, want := range map[string]string{
		"claude: text":            "text",
		"omp: subagent":           "subagent",
		"opencode: action":        "action",
		"cursor: action_detail":   "action_detail",
		"custom: session started": "session started",
		"codex: turn done":        "turn done",
	} {
		kind, ok := AgentLogKind(msg)
		assert.True(t, ok, msg)
		assert.Equal(t, want, kind, msg)
	}
	for _, msg := range []string{"worker: pr_opened", "claudex: text", "text", "", "AUTOMATION FIRED · a1"} {
		_, ok := AgentLogKind(msg)
		assert.False(t, ok, msg)
	}
	assert.Equal(t, []string{"claude: subagent", "codex: subagent", "opencode: subagent", "cursor: subagent", "omp: subagent", "custom: subagent"},
		AgentLogMessages("subagent"))
	assert.Equal(t, "Bash", ActionLogMessage("Bash", ""))
	assert.Equal(t, "Bash — go test", ActionLogMessage("Bash", "go test"))
	assert.Equal(t, "Task (subagent)", SubagentLogMessage("Task", ""))
	assert.Equal(t, "find the callers", SubagentLogMessage("Task", "find the callers"))
}
