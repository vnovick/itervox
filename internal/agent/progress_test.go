package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadLinesReportsASubagentComingBackAtOnce: the stream reader hands
// progress to onProgress on the Claude "user" line that brings a sub-agent
// back (the run context sends a change in open sub-agents at once), and on
// no other tool-result line. Before, it reported only assistant and system
// lines, so a returned sub-agent stayed "running" until the agent's next
// message.
func TestReadLinesReportsASubagentComingBackAtOnce(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","session_id":"s1","message":{"content":[` +
			`{"type":"tool_use","id":"tu_1","name":"Task","input":{"description":"a"}},` +
			`{"type":"tool_use","id":"tu_2","name":"Task","input":{"description":"b"}},` +
			`{"type":"tool_use","id":"tu_3","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","session_id":"s1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_3","content":"x"}]}}`,
		`{"type":"user","session_id":"s1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"done"}]}}`,
		`{"type":"user","session_id":"s1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_2","content":"done"}]}}`,
		`{"type":"result","subtype":"success","session_id":"s1","result":"ok"}`,
	}, "\n") + "\n"
	var open []int
	res, err := readLines(context.Background(), nopLogger{}, func(r TurnResult) {
		open = append(open, len(r.OpenSubagents))
	}, strings.NewReader(stream), 5000, "claude", ParseLine)
	require.NoError(t, err)
	assert.Empty(t, res.OpenSubagents)
	assert.Equal(t, []int{0, 2, 1, 0}, open,
		"init, the calls, then each sub-agent coming back; the Bash result is not reported")
}

// TestReportsProgress: the rule the stream reader applies to each line.
func TestReportsProgress(t *testing.T) {
	two := TurnResult{OpenSubagents: []string{"tu_1", "tu_2"}}
	one := TurnResult{OpenSubagents: []string{"tu_2"}}
	assert.True(t, ReportsProgress(StreamEvent{Type: EventAssistant}, 0, TurnResult{}))
	assert.True(t, ReportsProgress(StreamEvent{Type: EventSystem}, 0, TurnResult{}))
	assert.False(t, ReportsProgress(StreamEvent{Type: EventAssistant, InProgress: true}, 0, TurnResult{}), "an item starting")
	assert.False(t, ReportsProgress(StreamEvent{Type: "user", ToolResults: []string{"tu_9"}}, 2, two), "a result that closes no sub-agent")
	assert.True(t, ReportsProgress(StreamEvent{Type: "user", ToolResults: []string{"tu_1"}}, 2, one), "a sub-agent coming back")
	assert.False(t, ReportsProgress(StreamEvent{Type: EventResult}, 0, TurnResult{}))
}
