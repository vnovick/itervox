package orchestrator

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/memory"
)

// halted is a halt as the loop records it (#375).
func halted() DispatchPause {
	return DispatchPause{Active: true, Halt: true, Reason: "loop", PausedAt: time.Now()}
}

// TestHaltStartsNoBriefRefresh (#375): a halted daemon starts no project
// brief refresh (no tracker read, no drafting call); the refresh starts
// once the halt ends. A plain pause does not hold it.
func TestHaltStartsNoBriefRefresh(t *testing.T) {
	g := newGateRunner()
	close(g.release)
	f := newKnowledgeFixture(t, g)
	f.cfg.Knowledge.DraftProfile = "writer"
	f.cfg.Agent.Profiles["writer"] = config.AgentProfile{Command: "codex"}

	f.state.DispatchPaused = halted()
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	assert.False(t, f.state.Knowledge.InFlight, "halted: no refresh starts")
	pcCalls, _ := f.mt.KnowledgeCalls()
	assert.Zero(t, pcCalls, "halted: no tracker read")
	assert.Zero(t, g.calls.Load(), "halted: no drafting call")

	f.state.DispatchPaused = DispatchPause{Active: true, Reason: "deploy"} // a plain pause
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	require.True(t, f.state.Knowledge.InFlight, "a plain pause does not hold the brief")
	rep := f.awaitKnowledge(t)
	require.NoError(t, rep.Err)
	assert.Equal(t, knowledge.OutcomeProposed, rep.Outcome)
}

// TestHaltDefersPlanAutoDrafts (#375): a halted daemon hands no issue to
// the plan-required hook (whose draft runs the planner's agent) and does
// not mark it as handed, so the issue is handed over once the halt ends.
func TestHaltDefersPlanAutoDrafts(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.PlanRequiredLabels = []string{"needs-plan"}
	o := New(cfg, nil, nil, nil)
	var handed []string
	o.SetPlanRequiredHook(func(issue domain.Issue) { handed = append(handed, issue.Identifier) })
	state := NewState(cfg)
	issue := domain.Issue{ID: "i1", Identifier: "ENG-1", State: cfg.Tracker.ActiveStates[0], Labels: []string{"needs-plan"}}

	state.DispatchPaused = halted()
	o.notePlanRequiredCandidates(&state, []domain.Issue{issue})
	assert.Empty(t, handed, "halted: no plan draft starts")
	assert.Empty(t, state.PlanDraftsRequested, "halted: the issue is not marked as handed")

	state.DispatchPaused = DispatchPause{}
	o.notePlanRequiredCandidates(&state, []domain.Issue{issue})
	assert.Equal(t, []string{"ENG-1"}, handed, "handed over once the halt ends")
}

// TestHaltDraftsLessonsFromTheTemplate (#375): a person's correction while
// the daemon is halted is still proposed as a lesson, drafted from the
// template without calling the lesson profile's backend.
func TestHaltDraftsLessonsFromTheTemplate(t *testing.T) {
	g := newGateRunner()
	close(g.release)
	f := newLessonFixture(t, g)
	f.cfg.Memory.Lessons.Profile = "lesson-writer"
	f.cfg.Agent.Profiles["lesson-writer"] = config.AgentProfile{Command: "claude"}
	f.state.DispatchPaused = halted()
	f.reply(t, lessonQuestion, lessonReply)
	rep := f.awaitLesson(t)
	require.NoError(t, rep.Err)
	assert.Equal(t, memory.LessonProposed, rep.Outcome)
	assert.Equal(t, "template", rep.DraftedBy)
	assert.Zero(t, g.calls.Load(), "halted: no drafting call")
	assert.Len(t, f.lessons(t), 1)
}

// TestHaltStoppedListIsBounded (#375): a second halt adds what it stopped
// to the first one's list without duplicates, a new halt starts afresh,
// and both the list and the halted event's identifiers stay within
// maxHaltStopped while the event's count says how many stopped.
func TestHaltStoppedListIsBounded(t *testing.T) {
	assert.Equal(t, []string{"A", "B", "C"}, mergeStopped([]string{"A", "B"}, []string{"B", "C"}, true))
	assert.Equal(t, []string{"B", "C"}, mergeStopped([]string{"A"}, []string{"B", "C"}, false))

	cfg := automationBaseCfg()
	o := New(cfg, nil, nil, nil)
	state := NewState(cfg)
	cancelled := 0
	for i := range maxHaltStopped + 5 {
		id := fmt.Sprintf("ENG-%03d", i)
		state.Running["id-"+id] = &RunEntry{Issue: domain.Issue{ID: "id-" + id, Identifier: id}, WorkerCancel: func() { cancelled++ }}
	}
	o.haltDispatch(&state, "loop", "cli", time.Now())
	assert.Equal(t, maxHaltStopped+5, cancelled, "every running worker is cancelled")
	assert.Len(t, state.DispatchPaused.Stopped, maxHaltStopped)
	require.NotEmpty(t, state.Feed)
	ev := state.Feed[len(state.Feed)-1]
	assert.Equal(t, FeedHalted, ev.Kind)
	assert.Len(t, ev.Payload.Identifiers, maxHaltStopped)
	assert.Equal(t, maxHaltStopped+5, ev.Payload.Count)
}
