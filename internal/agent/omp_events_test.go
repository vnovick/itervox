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
// cost (the main agent's plus its subagents', each subagent once), and the
// final message as the result at the terminal agent_end.
func TestOMPFixtureMapsOntoTurnResult(t *testing.T) {
	stream := &ompStream{}
	res := FinalizeResult(readFixture(t, "omp.jsonl", stream.parse))

	const sid = "019c625b-b900-7000-8000-000000000001"
	assert.Equal(t, sid, res.SessionID)
	assert.Equal(t, []string{"I'll read the test file.", "Done: the tests now pass."}, res.AllTextBlocks)
	assert.Equal(t, "Done: the tests now pass.", res.LastText)
	assert.Equal(t, "Done: the tests now pass.", res.ResultText)
	assert.Equal(t, 4, res.ToolCalls, "only completed tool calls count")
	assert.Equal(t, "bash", res.LastToolName)
	assert.Equal(t, "go test ./...", res.LastToolTarget, "the end event gets its start's args back")
	// Main agent 2700/120/1500, plus the inline subagent Finder (400/30/100)
	// and the subagent it spawned itself (200/10/0). The background
	// subagent's progress row carries cost only.
	assert.Equal(t, 3300, res.InputTokens)
	assert.Equal(t, 160, res.OutputTokens)
	assert.Equal(t, 1600, res.CachedInputTokens)
	assert.False(t, res.Failed)
	assert.Nil(t, res.CostUSD, "cost is read by the stream, not ApplyEvent")
	assert.True(t, stream.costKnown)
	// 0.02 main + 0.004 Finder + 0.002 its nested subagent + 0.03 the
	// background Linter (its repeated settled update and running estimates
	// are not added).
	assert.InDelta(t, 0.056, stream.cost, 1e-9)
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

// ompFeed parses lines into one stream and sums the token usage of the
// events it returns, as ApplyEvent would.
func ompFeed(t *testing.T, s *ompStream, lines ...string) UsageSnapshot {
	t.Helper()
	var u UsageSnapshot
	for _, l := range lines {
		ev, err := s.parse([]byte(l))
		if err != nil || ev.InProgress {
			continue
		}
		u.InputTokens += ev.Usage.InputTokens
		u.CachedInputTokens += ev.Usage.CachedInputTokens
		u.OutputTokens += ev.Usage.OutputTokens
	}
	return u
}

const (
	ompTaskStart  = `{"type":"tool_execution_start","toolCallId":"t1","toolName":"task","args":{"tasks":[{"name":"A","task":"x"}]}}`
	ompUsageA     = `{"input":100,"output":20,"cacheRead":50,"cacheWrite":0,"totalTokens":170,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0.01}}`
	ompSettledRow = `{"type":"tool_execution_update","toolCallId":"t1","toolName":"task","args":{},"partialResult":{"content":[],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":5,"progress":[{"index":0,"id":"A","agent":"task","status":"completed","task":"x","recentTools":[],"recentOutput":[],"toolCount":0,"requests":1,"tokens":170,"cost":0.01,"durationMs":5}]}}}`
)

// TestOMPSubagentCostAddedOnce: an inline task call's subagent is counted
// from its result's usage, not again from details.usage (their sum), nor
// from the settled progress row seen while the call ran or after it.
func TestOMPSubagentCostAddedOnce(t *testing.T) {
	s := &ompStream{}
	u := ompFeed(t, s,
		ompTaskStart,
		ompSettledRow, // while running: held for the end
		`{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[],"details":{"projectAgentsDir":null,"results":[{"index":0,"id":"A","agent":"task","exitCode":0,"output":"","stderr":"","truncated":false,"durationMs":5,"tokens":170,"requests":1,"usage":`+ompUsageA+`}],"totalDurationMs":5,"usage":`+ompUsageA+`}}}`,
		ompSettledRow, // after the end: already counted
	)
	assert.True(t, s.costKnown)
	assert.InDelta(t, 0.01, s.cost, 1e-12)
	assert.Equal(t, UsageSnapshot{InputTokens: 100, CachedInputTokens: 50, OutputTokens: 20}, u)
}

// TestOMPSubagentTotalOnlyNoDoubleCount: when only details.usage carries
// usage it is counted once for every listed subagent, and their settled
// rows add nothing; with no usage at the end, a held settled row counts.
func TestOMPSubagentTotalOnlyNoDoubleCount(t *testing.T) {
	s := &ompStream{}
	u := ompFeed(t, s,
		ompTaskStart,
		ompSettledRow,
		`{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[],"details":{"projectAgentsDir":null,"results":[{"index":0,"id":"A","agent":"task","exitCode":0}],"totalDurationMs":5,"usage":`+ompUsageA+`}}}`,
		ompSettledRow,
	)
	assert.InDelta(t, 0.01, s.cost, 1e-12)
	assert.Equal(t, 100, u.InputTokens)

	s = &ompStream{}
	u = ompFeed(t, s,
		ompTaskStart,
		ompSettledRow,
		`{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[{"type":"text","text":"Task execution failed"}],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":5}},"isError":true}`,
		ompSettledRow,
	)
	assert.True(t, s.costKnown)
	assert.InDelta(t, 0.01, s.cost, 1e-12, "the held row counts once")
	assert.Equal(t, UsageSnapshot{}, u, "a progress row has no token breakdown")
	assert.Empty(t, s.subPending, "the end releases the call's held rows")
}

// TestOMPBackgroundSubagentCountedOnce: a background subagent's spend
// arrives in progress updates after its call returned; running rows
// (estimates) are skipped and its settled row counts once.
func TestOMPBackgroundSubagentCountedOnce(t *testing.T) {
	s := &ompStream{}
	running := `{"type":"tool_execution_update","toolCallId":"t1","toolName":"task","partialResult":{"details":{"results":[],"progress":[{"index":0,"id":"A","status":"running","cost":0.5}]}}}`
	ompFeed(t, s,
		ompTaskStart,
		`{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[],"details":{"projectAgentsDir":null,"results":[],"totalDurationMs":1,"progress":[{"index":0,"id":"A","status":"pending","cost":0}],"async":{"state":"running","jobId":"A","type":"task"}}}}`,
		running, ompSettledRow, ompSettledRow, running,
	)
	assert.True(t, s.costKnown)
	assert.InDelta(t, 0.01, s.cost, 1e-12)
}

// TestOMPSubagentMalformedUsageIgnored: malformed or missing usage, cost
// or details add nothing, and the line is still handled as before.
func TestOMPSubagentMalformedUsageIgnored(t *testing.T) {
	end := func(details string) string {
		return `{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[],"details":` + details + `}}`
	}
	row := func(fields string) string {
		return `{"type":"tool_execution_update","toolCallId":"t9","toolName":"task","partialResult":{"details":{"progress":[{"index":0,"id":"B","status":"completed"` + fields + `}]}}}`
	}
	for name, line := range map[string]string{
		"no_details":         `{"type":"tool_execution_end","toolCallId":"t1","toolName":"task","result":{"content":[]}}`,
		"details_not_object": end(`"oops"`),
		"usage_string":       end(`{"results":[{"id":"A","usage":"lots"}],"usage":"lots"}`),
		"tokens_string":      end(`{"results":[{"id":"A","usage":{"input":"100","cost":{"total":0.01}}}]}`),
		"negative_cost":      end(`{"results":[{"id":"A","usage":{"input":1,"cost":{"total":-0.5}}}]}`),
		"cost_not_number":    end(`{"results":[{"id":"A","usage":{"input":1,"cost":{"total":"0.01"}}}]}`),
		"results_not_list":   end(`{"results":{"id":"A"},"usage":{"input":1,"cost":{"total":"x"}}}`),
		"result_not_object":  end(`{"results":[42]}`),
		"row_cost_string":    row(`,"cost":"0.01"`),
		"row_cost_negative":  row(`,"cost":-1`),
		"row_no_cost":        row(``),
		"other_tool":         `{"type":"tool_execution_update","toolCallId":"t9","toolName":"bash","partialResult":{"details":{"progress":[{"id":"B","status":"completed","cost":1}]}}}`,
		"other_tool_end":     `{"type":"tool_execution_end","toolCallId":"t9","toolName":"bash","result":{"details":{"results":[{"id":"A","usage":` + ompUsageA + `}]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := &ompStream{}
			u := ompFeed(t, s, ompTaskStart, line)
			assert.False(t, s.costKnown)
			assert.Zero(t, s.cost)
			assert.Equal(t, UsageSnapshot{}, u)
		})
	}
}
