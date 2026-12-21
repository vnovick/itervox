package orchestrator

import (
	"cmp"
	"slices"
	"time"
)

// RunActivity is what one running run did last, for crew mode
// (GET /api/v1/run-activity): its latest tool call's name, when that call
// and the run's context last changed, and how many sub-agents it has
// running. Names, counts and times only: never the tool's target, the step
// text or tool output.
type RunActivity struct {
	Identifier string
	RunID      string
	Kind       string
	LastTool   string
	LastToolAt time.Time
	UpdatedAt  time.Time
	Subagents  int
}

// RunActivities returns the activity of every running run, by identifier,
// from the published snapshot (State.RunContexts; no git). Safe from any
// goroutine. A run that has reported nothing yet is listed with no tool.
func (o *Orchestrator) RunActivities() []RunActivity {
	o.snapMu.RLock()
	defer o.snapMu.RUnlock()
	snap := &o.lastSnap
	out := make([]RunActivity, 0, len(snap.Running))
	for _, e := range snap.Running {
		if e == nil || e.RunID == "" {
			continue
		}
		rc := snap.RunContexts[e.RunID]
		out = append(out, RunActivity{
			Identifier: e.Issue.Identifier,
			RunID:      e.RunID,
			Kind:       cmp.Or(e.Kind, "worker"),
			LastTool:   rc.LastToolName,
			LastToolAt: rc.LastToolAt,
			UpdatedAt:  rc.UpdatedAt,
			Subagents:  rc.Subagents,
		})
	}
	slices.SortFunc(out, func(a, b RunActivity) int { return cmp.Compare(a.Identifier, b.Identifier) })
	return out
}
