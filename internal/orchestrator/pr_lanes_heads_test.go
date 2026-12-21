package orchestrator

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// measuredExit is what a lane run's worker measured on the pull request's
// branch, as its exit carries it (run_pr_heads.go).
type measuredExit struct {
	failed      bool     // a TerminalFailed exit, which carries no PRURL
	start, head string   // StartHeadSHA, HeadSHA
	own         []string // OwnHeads, newest first
}

// applyMeasuredExit makes ev the exit x describes.
func applyMeasuredExit(ev *OrchestratorEvent, x measuredExit) {
	e := ev.RunEntry
	e.HeadPRURL, e.StartHeadSHA, e.HeadSHA, e.OwnHeads = testPRURL, x.start, x.head, x.own
	e.PRURL = testPRURL
	if x.failed {
		e.PRURL = ""
		e.TerminalReason = TerminalFailed
		ev.Error = errors.New("turn 1: the agent gave up after pushing")
	}
}

// finishRunMeasured releases the live run's turn and handles every event its
// worker sends until its exit, which carries x.
func (h *laneHarness) finishRunMeasured(x measuredExit) {
	h.t.Helper()
	runID := h.liveRunID()
	require.NotEmpty(h.t, runID, "a run is live")
	h.runner.release <- struct{}{}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-h.o.events:
			if ev.Type == EventWorkerExited && ev.RunID == runID && ev.RunEntry != nil {
				applyMeasuredExit(&ev, x)
			}
			h.state = h.o.handleEvent(h.t.Context(), h.state, ev)
			if ev.Type == EventWorkerExited && ev.RunID == runID {
				return
			}
		case <-deadline:
			h.t.Fatal("the run did not exit")
		}
	}
}

// TestPRLaneFailedRunsPushIsNeverAPersonsPush (#389): a lane run that
// pushed and then FAILED (its exit carries no PRURL) is still a round, and
// the head it left is itervox's own: CI failing on that head reads as the
// third round of the same kind — capped, one needs-person item — never as a
// person's push that resets the count.
func TestPRLaneFailedRunsPushIsNeverAPersonsPush(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		MaxRounds: config.PRLaneMaxRounds{Default: 2}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})

	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h1", head: "h2", own: []string{"h2"}})
	require.Equal(t, map[string]int{"ci": 1}, h.lane().Rounds)

	h.deliver(checkEvent("h2", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{failed: true, start: "h2", head: "h3", own: []string{"h3"}})
	l := h.lane()
	assert.Equal(t, map[string]int{"ci": 2}, l.Rounds, "the failed run pushed: a round")
	assert.Equal(t, "h3", l.OwnHead)
	assert.Equal(t, "h3", l.LastHead)

	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	l = h.lane()
	assert.Equal(t, 0, l.PersonPushes, "the failed run's own push is not a person's")
	assert.Equal(t, map[string]int{"ci": 2}, l.Rounds, "the count is not reset")
	assert.Empty(t, h.state.Running, "the third round is not started")
	assert.Empty(t, l.QueueID)
	assert.Len(t, h.state.NeedsPerson, 1, "the cap raised its item")
	assert.Equal(t, 2, h.runner.promptCount())
}

// TestPRLaneOwnPushSeenDuringAFailedRunDoesNotFireTheLane (#389): the
// lane's own push, reported (pr_synchronized) while its run was going, is
// dropped when that run exits — here FAILED — so it starts no follow-up
// run; a person's push afterwards still fires the lane.
func TestPRLaneOwnPushSeenDuringAFailedRunDoesNotFireTheLane(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted},
		PREventAutomation{ID: "on-push", TriggerType: config.AutomationTriggerPRSynchronized})
	push := func(sha string) PREvent {
		return PREvent{TriggerType: config.AutomationTriggerPRSynchronized, PRURL: testPRURL, PRNumber: 42,
			Branch: "itervox/eng-1", HeadSHA: sha, Source: "webhook"}
	}
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.deliver(push("h2")) // the run's own push, seen while it runs
	require.Len(t, h.lane().Pending, 1)

	h.finishRunMeasured(measuredExit{failed: true, start: "h1", head: "h2", own: []string{"h2"}})
	l := h.lane()
	assert.Empty(t, l.Pending, "the run's own push is dropped")
	assert.Empty(t, l.QueueID, "no follow-up run waits")
	assert.Empty(t, l.RunID)
	assert.Equal(t, uint64(1), h.state.AutomationDropsSelfReentryTotal)
	assert.Contains(t, l.LaneHeads, "h2")
	assert.Equal(t, 1, h.runner.promptCount())

	h.deliver(push("h7")) // a person's push
	l = h.lane()
	assert.Equal(t, 1, l.PersonPushes)
	assert.NotEmpty(t, l.QueueID, "a person's push fires the lane (its run waits for the failed run's retry)")
}

// laneAtTwoRounds runs a capped lane (max_rounds 2) through two rounds of
// CI fixes; the second run pushed two commits, h2a and then h3.
func laneAtTwoRounds(t *testing.T) *laneHarness {
	t.Helper()
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		MaxRounds: config.PRLaneMaxRounds{Default: 2}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h1", head: "h2", own: []string{"h2"}})
	h.deliver(checkEvent("h2", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h2", head: "h3", own: []string{"h3", "h2a"}})
	require.Equal(t, map[string]int{"ci": 2}, h.lane().Rounds)
	require.Equal(t, "h3", h.lane().LastHead)
	return h
}

// TestPRLaneLateCheckOnAnIntermediateOwnCommitIsNotAPersonsPush (#389): CI
// on an intermediate commit the lane's run pushed (h2a, before h3) that
// completes after the run's exit is itervox's own: no reset, LastHead stays
// h3, and no third round starts.
func TestPRLaneLateCheckOnAnIntermediateOwnCommitIsNotAPersonsPush(t *testing.T) {
	h := laneAtTwoRounds(t)
	h.deliver(checkEvent("h2a", "ci", "failure", time.Now()))
	l := h.lane()
	assert.Equal(t, 0, l.PersonPushes, "the run's own intermediate commit is not a person's push")
	assert.Equal(t, map[string]int{"ci": 2}, l.Rounds)
	assert.Equal(t, "h3", l.LastHead, "an older head never moves LastHead")
	assert.Empty(t, h.state.Running, "no third round")
	assert.Equal(t, 1, l.CappedEvents, "the CI result is the capped kind's")
}

// TestPRLaneLateCheckOnAnOwnCommitKeepsTheCapItem (#389): at the cap (one
// needs-person item for h3), a late CI result on the older own commit h2a
// clears nothing and starts nothing: the item still names the current head.
func TestPRLaneLateCheckOnAnOwnCommitKeepsTheCapItem(t *testing.T) {
	h := laneAtTwoRounds(t)
	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	require.Len(t, h.state.NeedsPerson, 1)
	h.deliver(checkEvent("h2a", "ci", "timed_out", time.Now()))
	l := h.lane()
	require.Len(t, h.state.NeedsPerson, 1, "the cap item for the current head stays")
	for _, it := range h.state.NeedsPerson {
		assert.Equal(t, "h3", it.HeadSHA)
	}
	assert.Equal(t, "h3", l.LastHead)
	assert.Equal(t, map[string]int{"ci": 2}, l.Rounds)
	assert.Equal(t, 0, l.PersonPushes)
	assert.Empty(t, h.state.Running, "no third round")
	assert.Equal(t, 2, l.CappedEvents, "both CI results stayed capped")
}

// TestPRLaneRoundIsANewHeadTheWorkerMeasured (#389): a round is a lane run
// whose worker measured another head at its exit than before its first turn.
// A sweep that starts while the lane's head is stale (the PR was opened at
// h1; it is at h2 now) and pushes nothing is no round, and h2 is not the
// lane's own head; a run measured from h2 to h4 is one.
func TestPRLaneRoundIsANewHeadTheWorkerMeasured(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		Automations: []string{"sweep"}, MaxRounds: config.PRLaneMaxRounds{Default: 2}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.state = h.o.handleEvent(t.Context(), h.state, OrchestratorEvent{Type: EventDispatchAutomation, Issue: &h.issue,
		Automation: &AutomationDispatch{AutomationID: "sweep", ProfileName: "fixer", Instructions: laneInstructions,
			Trigger: AutomationTriggerContext{Type: config.AutomationTriggerCron, AutomationID: "sweep", FiredAt: time.Now()}}})
	require.Equal(t, "h1", h.lane().RunHead, "the lane knows only the head the PR was opened at")
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h2", head: "h2"})
	l := h.lane()
	assert.Zero(t, l.RoundsTotal, "the run pushed nothing: no round")
	assert.Empty(t, l.Rounds)
	assert.Empty(t, l.OwnHead, "h2 is not the lane's own head")
	assert.NotContains(t, l.LaneHeads, "h2")
	assert.Equal(t, "h2", l.LastHead, "the measured head is the newest the lane knows")

	h.deliver(checkEvent("h2", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h2", head: "h4", own: []string{"h4"}})
	l = h.lane()
	assert.Equal(t, 1, l.RoundsTotal)
	assert.Equal(t, map[string]int{"ci": 1}, l.Rounds)
	assert.Equal(t, "h4", l.OwnHead)
}

// TestPRLaneStalledRunsRoundIsDecidedByItsOwnExit (#389): stall detection's
// exit ends the lane's run without heads; the worker's own exit, which
// follows with what it measured, decides the round: the stalled run had
// pushed, so it is one, and its head is the lane's own.
func TestPRLaneStalledRunsRoundIsDecidedByItsOwnExit(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	runID := h.liveRunID()
	require.NotEmpty(t, runID)

	// Stall detection kills the run; the stall's exit and the worker's own
	// exit both arrive. The loop handles the stall's first.
	h.state = ReconcileStalls(h.state, h.o.cfg, map[string]int{h.issue.ID: 1000}, time.Now().Add(time.Hour), h.o.events, nil)
	var stallExit, ownExit *OrchestratorEvent
	var others []OrchestratorEvent
	deadline := time.After(10 * time.Second)
	for stallExit == nil || ownExit == nil {
		select {
		case ev := <-h.o.events:
			switch {
			case ev.Type == EventWorkerExited && ev.RunID == runID && ev.RunEntry != nil && ev.RunEntry.TerminalReason == TerminalStalled:
				stallExit = &ev
			case ev.Type == EventWorkerExited && ev.RunID == runID:
				ownExit = &ev
			default:
				others = append(others, ev)
			}
		case <-deadline:
			t.Fatal("the stalled run's exits did not arrive")
		}
	}
	for _, ev := range others {
		h.state = h.o.handleEvent(t.Context(), h.state, ev)
	}
	h.state = h.o.handleEvent(t.Context(), h.state, *stallExit)
	assert.Empty(t, h.lane().RunID, "the stall's exit ends the lane's run")
	assert.Zero(t, h.lane().RoundsTotal, "its round is not decided yet")
	applyMeasuredExit(ownExit, measuredExit{start: "h1", head: "h2", own: []string{"h2"}})
	h.state = h.o.handleEvent(t.Context(), h.state, *ownExit)
	l := h.lane()
	assert.Equal(t, map[string]int{"ci": 1}, l.Rounds, "the stalled run pushed: a round")
	assert.Equal(t, "h2", l.OwnHead)
	assert.Contains(t, l.LaneHeads, "h2")
	assert.Empty(t, l.OpenRoundRunID)
}

// TestPRLaneRunHoldsTheLaneWhenThePRMovesToAnotherIssue (#389): the lane's
// run is live for the issue it started for, even when the pull request is
// recorded by another issue meanwhile: that issue's event waits for the
// run instead of starting a second run on the same pull request.
func TestPRLaneRunHoldsTheLaneWhenThePRMovesToAnotherIssue(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	a := h.issue
	b := domain.Issue{ID: "id2", Identifier: "ENG-2", Title: "T2", State: "In Review"}
	h.o.tracker = tracker.NewMemoryTracker([]domain.Issue{a, b}, h.o.cfg.Tracker.ActiveStates, h.o.cfg.Tracker.TerminalStates)
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	runA := h.liveRunID()
	require.Equal(t, a.ID, h.lane().RunIssueID)

	managePR(&h.state, b, time.Now().Add(-time.Hour), "h1") // B's run recorded the same PR
	h.issue = b
	h.deliver(checkEvent("h2", "lint", "failure", time.Now()))
	l := h.lane()
	assert.Nil(t, h.state.Running[b.ID], "no second run on the pull request")
	assert.Equal(t, runA, l.RunID, "A's run is still the lane's")
	assert.Equal(t, a.ID, l.RunIssueID, "a later event never changes the run's issue")
	assert.Equal(t, b.ID, l.IssueID, "the pull request is B's now")
	require.Len(t, l.Pending, 1)
	assert.True(t, l.FollowUp)

	h.issue = a
	h.finishRun("")
	l = h.lane()
	require.NotNil(t, h.state.Running[b.ID], "the follow-up starts after A's run, for B")
	assert.Equal(t, b.ID, l.RunIssueID)
	assert.Nil(t, h.state.Running[a.ID])
	h.waitPrompt()
	h.issue = b
	h.finishRun("")
}

// TestPRLaneDoesNotTakeARuleOfAnotherTrigger (#389): config refuses a lane
// rule whose trigger is not a PR event, cron or tracker_comment_added; should
// one reach the loop anyway, the lane does not take it (notePRLaneEvent
// reports false) and it is dispatched as if it were in no lane — never held,
// skipped by once_per_head or capped while its producer counts it dispatched.
func TestPRLaneDoesNotTakeARuleOfAnotherTrigger(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		Automations: []string{"rl"}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRun("") // the lane ran on h1: once_per_head would skip a non-PR event
	fallback := AutomationDispatch{AutomationID: "rl", ProfileName: "fixer",
		Trigger: AutomationTriggerContext{Type: config.AutomationTriggerRateLimited, AutomationID: "rl", FiredAt: time.Now(),
			FailedProfile: "fixer"}}
	lane, _ := h.o.cfg.PRLane(laneTestID)
	assert.False(t, h.o.notePRLaneEvent(t.Context(), &h.state, h.issue, fallback, lane, h.key, testPRURL, time.Now()),
		"the lane does not take a rate_limited dispatch")
	assert.Empty(t, h.lane().Pending)

	require.True(t, h.o.dispatchOrQueueAutomation(t.Context(), &h.state, h.issue, fallback, time.Now()))
	run := h.state.Running[h.issue.ID]
	require.NotNil(t, run, "the fallback runs as it would in no lane")
	assert.Equal(t, "rl", run.AutomationID)
	assert.Empty(t, run.PRLane, "not as the lane's run")
	assert.Zero(t, h.lane().OncePerHeadSkips)
	assert.Empty(t, h.lane().Pending)
	h.waitPrompt()
	h.finishRun("")
}

// TestPRLaneRunKeepsTheIssueDescription (#389): the lane keeps the issue as
// the automation queue does — description and comments — so the lane's run
// starts with them (the claim check refreshes only the tracker-owned
// fields), and pr_lanes.json keeps them across a restart.
func TestPRLaneRunKeepsTheIssueDescription(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.o.SetPRLanesFile(t.TempDir() + "/pr_lanes.json")
	desc := "Fix the flaky payments test in the billing service"
	h.issue.Description = &desc
	h.issue.Comments = []domain.Comment{{ID: "c1", Body: "It fails on Mondays"}}
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	run := h.state.Running[h.issue.ID]
	require.NotNil(t, run)
	require.NotNil(t, run.Issue.Description, "the run's entry has the description startRun's choices read")
	assert.Equal(t, desc, *run.Issue.Description)
	require.NotNil(t, h.lane().Issue.Description)
	assert.Equal(t, desc, *h.lane().Issue.Description)

	h.o.savePRLanesToDisk(h.state.Clone())
	h.o.flushPersistence()
	loaded := h.o.loadPRLanesFromDisk(NewState(h.o.cfg)).PRLanes[h.key]
	require.NotNil(t, loaded.Issue.Description)
	assert.Equal(t, desc, *loaded.Issue.Description)
	assert.Equal(t, "It fails on Mondays", loaded.Issue.Comments[0].Body)
	h.waitPrompt()
	h.finishRun("")
}

// laneAfterOneRound runs a lane through one CI round (h1 → h2) and returns
// it with no run in flight.
func laneAfterOneRound(t *testing.T) *laneHarness {
	t.Helper()
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		MaxRounds: config.PRLaneMaxRounds{Default: 2}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRunMeasured(measuredExit{start: "h1", head: "h2", own: []string{"h2"}})
	require.Equal(t, map[string]int{"ci": 1}, h.lane().Rounds)
	return h
}

// TestPRLaneRemembersTheHeadsOfAnIssueRunThatNamedNoPR (#389): the exit of
// another itervox run of the lane's issue — one that did not look for its
// pull request (an input-required resume) and failed, so its exit names no
// pull request — still reports the heads its worker measured; the lanes of
// the issue remember them, and CI on that head is not a person's push.
func TestPRLaneRemembersTheHeadsOfAnIssueRunThatNamedNoPR(t *testing.T) {
	h := laneAfterOneRound(t)
	h.o.settlePRLaneExit(&h.state, "", "run-resume", &RunEntry{Issue: h.issue, TerminalReason: TerminalFailed,
		StartHeadSHA: "h2", HeadSHA: "h3", OwnHeads: []string{"h3"}}, time.Now())
	assert.Contains(t, h.lane().Heads, "h3")
	assert.Equal(t, "h3", h.lane().LastHead, "the issue's branch head, new to the lane, is its newest head")

	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	l := h.lane()
	assert.Equal(t, 0, l.PersonPushes, "itervox's push is not a person's")
	assert.Equal(t, map[string]int{"ci": 1}, l.Rounds, "the count is not reset")
	h.waitPrompt()
	h.finishRun("")
}

// TestPRLaneRemembersTheHeadsOfASupersededRunsExit (#389): the exit of a
// run that is no longer its issue's current one changes no run, but the
// heads its worker measured are still itervox's own.
func TestPRLaneRemembersTheHeadsOfASupersededRunsExit(t *testing.T) {
	h := laneAfterOneRound(t)
	require.NotEqual(t, "run-old", h.state.LatestRun[h.issue.ID].ID)
	h.state = h.o.handleEvent(t.Context(), h.state, OrchestratorEvent{Type: EventWorkerExited, IssueID: h.issue.ID, RunID: "run-old",
		RunEntry: &RunEntry{Issue: h.issue, TerminalReason: TerminalFailed, HeadPRURL: testPRURL,
			StartHeadSHA: "h2", HeadSHA: "h3", OwnHeads: []string{"h3"}}})
	assert.Contains(t, h.lane().Heads, "h3")

	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	l := h.lane()
	assert.Equal(t, 0, l.PersonPushes, "the superseded run's push is not a person's")
	assert.Equal(t, map[string]int{"ci": 1}, l.Rounds)
	h.waitPrompt()
	h.finishRun("")
}
