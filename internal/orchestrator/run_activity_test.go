package orchestrator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/domain"
)

// TestRunActivitiesListsEveryRunningRunSorted: one row per running run, by
// identifier, with names, counts and times only; a finished run's kept
// context is not listed, nor shown for a later run of the same issue (an
// issue dispatched again keeps its previous run's context until the new
// run reports).
func TestRunActivitiesListsEveryRunningRunSorted(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	o := &Orchestrator{}
	o.lastSnap.Running = map[string]*RunEntry{
		"id-2": {RunID: "r2", Issue: domain.Issue{Identifier: "ENG-2"}, Kind: "reviewer"},
		"id-1": {RunID: "r1", Issue: domain.Issue{Identifier: "ENG-1"}},
		"id-3": nil,
	}
	o.lastSnap.RunContexts = map[string]RunContext{
		"r1": {RunID: "r1", Identifier: "ENG-1", LastToolName: "Bash", LastToolTarget: "go test ./...",
			LastToolAt: at, UpdatedAt: at.Add(time.Second), CurrentStep: "a step", Subagents: 2},
		"r9": {RunID: "r9", Identifier: "ENG-9", LastToolName: "Edit", FinishedAt: at},
		"r0": {RunID: "r0", Identifier: "ENG-2", LastToolName: "Write", LastToolAt: at,
			UpdatedAt: at, Subagents: 1, FinishedAt: at.Add(time.Minute)},
	}
	assert.Equal(t, []RunActivity{
		{Identifier: "ENG-1", RunID: "r1", Kind: "worker", LastTool: "Bash", LastToolAt: at, UpdatedAt: at.Add(time.Second), Subagents: 2},
		{Identifier: "ENG-2", RunID: "r2", Kind: "reviewer"},
	}, o.RunActivities())
}

func claudeTaskLine(id string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "session_id": "s1",
		"message": map[string]any{"content": []any{map[string]any{
			"type": "tool_use", "id": id, "name": "Task", "input": map[string]any{"description": "look around"},
		}}},
	})
	return string(b)
}

func claudeResultLine(id string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "user", "session_id": "s1",
		"message": map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": id, "content": "done",
		}}},
	})
	return string(b)
}

// TestRunContextCountsOpenSubagentsAtOnce: a sub-agent starting or coming
// back is sent to the loop at once, inside the one-update-a-second
// interval, and reaches RunActivities.
func TestRunContextCountsOpenSubagentsAtOnce(t *testing.T) {
	f := newRunContextFixture(t)
	var partial agent.TurnResult
	partial = f.feed(t, partial, agent.ParseLine, claudeTextLine("Splitting the work."))
	require.Equal(t, 1, f.drain(t))

	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeTaskLine("tu_1"), claudeTaskLine("tu_2"))
	require.Equal(t, 2, f.drain(t), "each sub-agent starting is sent at once")
	acts := f.o.RunActivities()
	require.Len(t, acts, 1)
	assert.Equal(t, 2, acts[0].Subagents)
	assert.Equal(t, "Task", acts[0].LastTool)

	f.clock = f.clock.Add(100 * time.Millisecond)
	partial = f.feed(t, partial, agent.ParseLine, claudeResultLine("tu_1"), claudeResultLine("tu_2"), claudeTextLine("Both came back."))
	require.Equal(t, 2, f.drain(t), "each sub-agent coming back is sent at once too")
	assert.Equal(t, 0, f.o.RunActivities()[0].Subagents)
	f.rep.endTurn(partial)
	f.drain(t)
	v, ok := f.o.RunContext("ENG-1")
	require.True(t, ok)
	assert.Equal(t, 0, v.Subagents)
}
