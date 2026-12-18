package agent_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/agent"
)

func TestParseLineSystemEvent(t *testing.T) {
	line := []byte(`{"type":"system","session_id":"sess-abc"}`)
	ev, err := agent.ParseLine(line)
	require.NoError(t, err)
	assert.Equal(t, "system", ev.Type)
	assert.Equal(t, "sess-abc", ev.SessionID)
}

func TestParseLineAssistantEvent(t *testing.T) {
	line := []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]},"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}`)
	ev, err := agent.ParseLine(line)
	require.NoError(t, err)
	assert.Equal(t, "assistant", ev.Type)
	assert.Equal(t, 10, ev.Usage.InputTokens)
	assert.Equal(t, 5, ev.Usage.OutputTokens)
}

func TestParseLineResultSuccess(t *testing.T) {
	line := []byte(`{"type":"result","subtype":"success","session_id":"sess-abc"}`)
	ev, err := agent.ParseLine(line)
	require.NoError(t, err)
	assert.Equal(t, "result", ev.Type)
	assert.Equal(t, "sess-abc", ev.SessionID)
	assert.False(t, ev.IsError)
	assert.False(t, ev.IsInputRequired)
}

func TestParseLineResultError(t *testing.T) {
	line := []byte(`{"type":"result","subtype":"error","session_id":"sess-abc"}`)
	ev, err := agent.ParseLine(line)
	require.NoError(t, err)
	assert.True(t, ev.IsError)
	assert.False(t, ev.IsInputRequired)
}

func TestParseLineResultInputRequired(t *testing.T) {
	line := []byte(`{"type":"result","subtype":"error","is_error":true,"session_id":"sess-abc","result":"Human turn required"}`)
	ev, err := agent.ParseLine(line)
	require.NoError(t, err)
	assert.True(t, ev.IsError)
}

func TestIsSentinelInputRequired(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"empty", "", false},
		{"no sentinel", "just some output with a question?", false},
		{"sentinel alone", agent.InputRequiredSentinel, true},
		{"sentinel mid stream", "before\n" + agent.InputRequiredSentinel + "\nafter", true},
		{"sentinel with trailing whitespace", agent.InputRequiredSentinel + "   \n", true},
		{"sentinel embedded in a sentence does not match", "No sentinel emitted: " + agent.InputRequiredSentinel + " is intentionally absent.", false},
		{"heuristic-only phrase does not match sentinel detector", "Questions for you:", false},
		// T-15: sentinels inside markdown code fences must not trigger.
		{"sentinel inside backtick fence does not match",
			"Example:\n```\n" + agent.InputRequiredSentinel + "\n```\nend", false},
		{"sentinel inside tilde fence does not match",
			"Example:\n~~~\n" + agent.InputRequiredSentinel + "\n~~~\nend", false},
		{"sentinel inside language-tagged fence does not match",
			"Example:\n```md\n" + agent.InputRequiredSentinel + "\n```\nend", false},
		{"sentinel after a closed backtick fence still triggers",
			"```\nignored " + agent.InputRequiredSentinel + "\n```\n" + agent.InputRequiredSentinel, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, agent.IsSentinelInputRequired(tc.text), tc.name)
		})
	}
}

func TestParseLineNonJSONReturnsError(t *testing.T) {
	line := []byte(`not json at all`)
	_, err := agent.ParseLine(line)
	assert.Error(t, err)
}

func TestParseLineEmptyLineReturnsError(t *testing.T) {
	_, err := agent.ParseLine([]byte(``))
	assert.Error(t, err)
}

// TestParseLineReadsToolUseIDsAndResultIDs: a tool_use block keeps its id,
// and a user line reports only the ids of the results it carries, never
// their content; a plain prompt carries none.
func TestParseLineReadsToolUseIDsAndResultIDs(t *testing.T) {
	ev, err := agent.ParseLine([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu_1","name":"Task","input":{"description":"find the callers"}}]}}`))
	require.NoError(t, err)
	require.Len(t, ev.ToolCalls, 1)
	assert.Equal(t, "tu_1", ev.ToolCalls[0].ID)

	ev, err = agent.ParseLine([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"secret output"},{"type":"text","text":"a user note"}]}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"tu_1"}, ev.ToolResults)
	whole, err := json.Marshal(ev)
	require.NoError(t, err)
	assert.NotContains(t, string(whole), "secret output", "no field of the event holds a result's content")
	assert.NotContains(t, string(whole), "a user note")

	ev, err = agent.ParseLine([]byte(`{"type":"user","message":{"role":"user","content":"a plain prompt"}}`))
	require.NoError(t, err)
	assert.Nil(t, ev.ToolResults)
}

// TestApplyEventTracksOpenSubagents: a sub-agent call with an id opens it,
// its result closes it, a repeat of the same call is one sub-agent, and an
// earlier TurnResult keeps its own list.
func TestApplyEventTracksOpenSubagents(t *testing.T) {
	call := func(name, id string) agent.StreamEvent {
		return agent.StreamEvent{Type: agent.EventAssistant, ToolCalls: []agent.ToolCall{{Name: name, ID: id}}}
	}
	var r agent.TurnResult
	r = agent.ApplyEvent(r, call("Task", "tu_1"))
	r = agent.ApplyEvent(r, agent.StreamEvent{Type: agent.EventAssistant, ToolCalls: []agent.ToolCall{
		{Name: "Read", ID: "tu_2"}, {Name: "spawn_agent", ID: "tu_3"},
	}})
	assert.Equal(t, []string{"tu_1", "tu_3"}, r.OpenSubagents)

	before := r
	r = agent.ApplyEvent(r, call("Task", "tu_1"))
	assert.Equal(t, []string{"tu_1", "tu_3"}, r.OpenSubagents, "the same call is one sub-agent")
	r = agent.ApplyEvent(r, agent.StreamEvent{Type: "user", ToolResults: []string{"tu_2", "tu_1"}})
	assert.Equal(t, []string{"tu_3"}, r.OpenSubagents)
	assert.Equal(t, []string{"tu_1", "tu_3"}, before.OpenSubagents, "an earlier result keeps its own list")

	// No id (Codex item events) or still in progress: not tracked.
	r = agent.ApplyEvent(r, call("spawn_agent", ""))
	r = agent.ApplyEvent(r, agent.StreamEvent{Type: agent.EventAssistant, InProgress: true, ToolCalls: []agent.ToolCall{{Name: "Task", ID: "tu_9"}}})
	assert.Equal(t, []string{"tu_3"}, r.OpenSubagents)
	r = agent.ApplyEvent(r, agent.StreamEvent{Type: "user", ToolResults: []string{"tu_3"}})
	assert.Empty(t, r.OpenSubagents)

	// Two results derived from one whose list has room to spare each keep
	// their own list: adding to one never writes into the other's.
	base := agent.TurnResult{OpenSubagents: append(make([]string, 0, 4), "tu_a", "tu_b", "tu_c")}
	withD := agent.ApplyEvent(base, call("Task", "tu_d"))
	withE := agent.ApplyEvent(base, call("Task", "tu_e"))
	assert.Equal(t, []string{"tu_a", "tu_b", "tu_c", "tu_d"}, withD.OpenSubagents)
	assert.Equal(t, []string{"tu_a", "tu_b", "tu_c", "tu_e"}, withE.OpenSubagents)
	assert.Equal(t, []string{"tu_a", "tu_b", "tu_c"}, base.OpenSubagents)
}

func TestIsSubagentTool(t *testing.T) {
	for _, name := range []string{"Task", "agent", "AGENT", "spawn_agent"} {
		assert.True(t, agent.IsSubagentTool(name), name)
	}
	for _, name := range []string{"Bash", "Read", "TodoWrite", "mcp__x__task", ""} {
		assert.False(t, agent.IsSubagentTool(name), name)
	}
}
