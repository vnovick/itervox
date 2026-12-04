package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOMPFixtureMapsOntoTurnResult: the omp JSON stream (testdata/backends/
// omp.jsonl, shapes from oh-my-pi 19.4.2's print mode) maps onto
// TurnResult — the header's session id, the assistant messages' text (not
// thinking), completed tool calls with the targets their start events
// carried, tokens summed over the assistant messages, the summed request
// cost, and the final message as the result at the terminal agent_end.
func TestOMPFixtureMapsOntoTurnResult(t *testing.T) {
	stream := &ompStream{}
	res := FinalizeResult(readFixture(t, "omp.jsonl", stream.parse))

	const sid = "019c625b-b900-7000-8000-000000000001"
	assert.Equal(t, sid, res.SessionID)
	assert.Equal(t, []string{"I'll read the test file.", "Done: the tests now pass."}, res.AllTextBlocks)
	assert.Equal(t, "Done: the tests now pass.", res.LastText)
	assert.Equal(t, "Done: the tests now pass.", res.ResultText)
	assert.Equal(t, 2, res.ToolCalls, "only completed tool calls count")
	assert.Equal(t, "bash", res.LastToolName)
	assert.Equal(t, "go test ./...", res.LastToolTarget, "the end event gets its start's args back")
	assert.Equal(t, 2700, res.InputTokens)
	assert.Equal(t, 120, res.OutputTokens)
	assert.Equal(t, 1500, res.CachedInputTokens)
	assert.False(t, res.Failed)
	assert.Nil(t, res.CostUSD, "cost is read by the stream, not ApplyEvent")
	assert.True(t, stream.costKnown)
	assert.InDelta(t, 0.02, stream.cost, 1e-9)
	assert.Equal(t, sid, stream.sessionID)
	assert.True(t, stream.sawEnd)
	assert.Empty(t, stream.toolArgs, "finished calls are forgotten")
}

// TestOMPToolTargetReadsPath: omp's read tool names its file path; the run
// context shows it, and a started call is in progress (not counted).
func TestOMPToolTargetReadsPath(t *testing.T) {
	s := &ompStream{}
	ev, err := s.parse([]byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"read","args":{"path":"/ws/a.go"}}`))
	require.NoError(t, err)
	assert.True(t, ev.InProgress)
	require.Len(t, ev.ToolCalls, 1)
	assert.Equal(t, "/ws/a.go", ToolTarget(ev.ToolCalls[0].Name, ev.ToolCalls[0].Input))

	ev, err = s.parse([]byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"read","result":{"content":[{"type":"text","text":"secret body"}]}}`))
	require.NoError(t, err)
	assert.False(t, ev.InProgress)
	assert.Equal(t, "/ws/a.go", ToolTarget(ev.ToolCalls[0].Name, ev.ToolCalls[0].Input))
	assert.NotContains(t, string(ev.ToolCalls[0].Input), "secret body", "tool output is never carried")
}

// TestOMPFailedTurnResult: a terminal agent_end after an assistant message
// that stopped with "error" is a failed result with its errorMessage; a
// 429 errorStatus is a throttle and a usage-limit text a quota.
func TestOMPFailedTurnResult(t *testing.T) {
	cases := []struct {
		name, msg string
		kind      LimitKind
	}{
		{"plain", `{"role":"assistant","content":[],"stopReason":"error","errorMessage":"model not found"}`, ""},
		{"throttle", `{"role":"assistant","content":[],"stopReason":"error","errorMessage":"slow down","errorStatus":429}`, LimitKindThrottle},
		{"quota", `{"role":"assistant","content":[],"stopReason":"error","errorMessage":"You've hit your usage limit. Try again later."}`, LimitKindQuota},
		{"no_message", `{"role":"assistant","content":[],"stopReason":"error"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &ompStream{}
			_, err := s.parse([]byte(`{"type":"message_end","message":` + tc.msg + `}`))
			require.NoError(t, err)
			ev, err := s.parse([]byte(`{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}`))
			require.NoError(t, err)
			assert.Equal(t, EventResult, ev.Type)
			assert.True(t, ev.IsError)
			assert.NotEmpty(t, ev.ResultText)
			if tc.kind == "" {
				assert.Nil(t, ev.Limit)
				return
			}
			require.NotNil(t, ev.Limit)
			assert.Equal(t, tc.kind, ev.Limit.Kind)
		})
	}
}

// TestOMPSkipsLines: user and toolResult messages, streaming deltas, a
// loop pause (agent_end with isTerminal false), warning notices, unknown
// types and non-JSON are skipped; an agent_end without the flag (an older
// wire) ends the run.
func TestOMPSkipsLines(t *testing.T) {
	for _, line := range []string{
		`{"type":"message_end","message":{"role":"user","content":"hi"}}`,
		`{"type":"message_end","message":{"role":"toolResult","content":[]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"x"}}`,
		`{"type":"agent_end","messages":[],"isTerminal":false,"yielded":false}`,
		`{"type":"notice","level":"warning","message":"spend at $0.50","source":"cost-gate"}`,
		`{"type":"session"}`,
		`{"type":"future_thing"}`,
		`not json`,
	} {
		_, err := ParseOMPLine([]byte(line))
		assert.Error(t, err, line)
	}
	ev, err := ParseOMPLine([]byte(`{"type":"agent_end","messages":[]}`))
	require.NoError(t, err)
	assert.Equal(t, ompSubtypeTurnEnd, ev.Subtype)
}
