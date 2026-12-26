package orchestrator

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// laneInstructions render the lane's trigger variables into the prompt, so
// a test reads what the agent was given.
const laneInstructions = "LANE events=[{% for e in trigger.events %}{{ e.kind }}@{{ e.head_sha }}/{{ e.automation_id }};{% endfor %}] " +
	"round={{ trigger.round }} prev={{ trigger.previous_runs_on_head }} ci_rounds={{ trigger.rounds_by_kind.ci | default: 0 }} pr={{ trigger.pr_url }}"

// laneRunner is a fake agent whose turns wait until the test releases them,
// so a test can deliver events while a run is live. It records each
// prompt. Safe for the worker goroutines.
type laneRunner struct {
	mu      sync.Mutex
	prompts []string
	started chan string
	release chan struct{}
}

func newLaneRunner() *laneRunner {
	return &laneRunner{started: make(chan string, 16), release: make(chan struct{}, 16)}
}

func (r *laneRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, prompt, _, _, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	r.mu.Lock()
	r.prompts = append(r.prompts, prompt)
	r.mu.Unlock()
	r.started <- prompt
	select {
	case <-r.release:
	case <-ctx.Done():
		return agent.TurnResult{}, ctx.Err()
	}
	return agent.TurnResult{SessionID: "lane-session", InputTokens: 1, OutputTokens: 1, TotalTokens: 2, ResultText: "fixed"}, nil
}

func (r *laneRunner) promptCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prompts)
}

// laneHarness drives a real orchestrator (memory tracker, fake runner, real
// workers) through its event-loop handlers with a real State.
type laneHarness struct {
	t      *testing.T
	o      *Orchestrator
	state  State
	issue  domain.Issue
	runner *laneRunner
	key    string
}

const laneTestID = "pr-fix"

// newLaneHarness returns a harness whose lane groups the PR-event rules
// given, with the lane settings lane sets (its ID is filled in, and the
// rules join its automations; an automation it already names is a cron
// rule of the lane), on a managed testPRURL at head "h1".
func newLaneHarness(t *testing.T, lane config.PRLaneConfig, rules ...PREventAutomation) *laneHarness {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // no user rules or memory files
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Agent.Profiles["fixer"] = config.AgentProfile{Command: "claude"}
	lane.ID = laneTestID
	for _, id := range lane.Automations {
		cfg.Automations = append(cfg.Automations, config.AutomationConfig{ID: id, Enabled: true, Profile: "fixer",
			Trigger: config.AutomationTriggerConfig{Type: config.AutomationTriggerCron, Cron: "0 * * * *"}})
	}
	for i := range rules {
		rules[i].ProfileName = "fixer"
		rules[i].Instructions = laneInstructions
		lane.Automations = append(lane.Automations, rules[i].ID)
		cfg.Automations = append(cfg.Automations, config.AutomationConfig{ID: rules[i].ID, Enabled: true, Profile: "fixer",
			Trigger: config.AutomationTriggerConfig{Type: rules[i].TriggerType}})
	}
	if lane.Concurrency == "" {
		lane.Concurrency, lane.OnCap = config.PRLaneConcurrencyPerPR, config.PRLaneOnCapNeedsPerson
	}
	cfg.PRLanes = []config.PRLaneConfig{lane}
	require.NoError(t, config.ValidatePRLanes(cfg.PRLanes, cfg.Automations))
	issue := automationIssue("In Review")
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	runner := newLaneRunner()
	o := New(cfg, mt, runner, nil)
	o.SetPREventAutomations(rules)
	h := &laneHarness{t: t, o: o, state: NewState(cfg), issue: issue, runner: runner, key: prLaneKey(laneTestID, testPRURL)}
	managePR(&h.state, issue, time.Now().Add(-time.Hour), "h1")
	t.Cleanup(func() {
		// Let any run still blocked end, so no worker outlives the test.
		for range 8 {
			select {
			case runner.release <- struct{}{}:
			default:
			}
		}
	})
	return h
}

// deliver runs ev through the producer and then the event loop's handler
// over every event queued until the producer's dispatches are handled: a
// live run's worker updates arrive on the same channel, in order.
func (h *laneHarness) deliver(ev PREvent) {
	h.t.Helper()
	n := h.o.DispatchPREventAutomations(h.t.Context(), h.issue, ev)
	for n > 0 {
		select {
		case e := <-h.o.events:
			h.state = h.o.handleEvent(h.t.Context(), h.state, e)
			if e.Type == EventDispatchAutomation {
				n--
			}
		case <-time.After(5 * time.Second):
			h.t.Fatal("dispatch event not sent")
		}
	}
}

// lane is the harness lane's state.
func (h *laneHarness) lane() PRLane { return h.state.PRLanes[h.key] }

// liveRunID is the issue's live run, "" for none.
func (h *laneHarness) liveRunID() string {
	if e := h.state.Running[h.issue.ID]; e != nil {
		return e.RunID
	}
	return ""
}

// waitPrompt returns the next prompt a run's turn received.
func (h *laneHarness) waitPrompt() string {
	h.t.Helper()
	select {
	case p := <-h.runner.started:
		return p
	case <-time.After(10 * time.Second):
		h.t.Fatal("no run's turn started")
		return ""
	}
}

// finishRun releases the live run's turn and handles every event its
// worker sends until its exit. head, when set, is what the exit carries as
// the PR head it left on the remote (what a worker that detected the PR and
// read its remote head reports): the run pushed.
func (h *laneHarness) finishRun(head string) {
	h.t.Helper()
	runID := h.liveRunID()
	require.NotEmpty(h.t, runID, "a run is live")
	h.runner.release <- struct{}{}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-h.o.events:
			if ev.Type == EventWorkerExited && ev.RunID == runID && ev.RunEntry != nil && head != "" {
				ev.RunEntry.PRURL, ev.RunEntry.HeadSHA = testPRURL, head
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

// TestPRLaneCoalescesEventsOnOneHead (#389, acceptance 1): two checks that
// complete on one head within the coalesce window start ONE run, and its
// trigger.events lists both.
func TestPRLaneCoalescesEventsOnOneHead(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 60, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})

	at := time.Now()
	h.deliver(checkEvent("h1", "CI", "failure", at))
	h.deliver(checkEvent("h1", "lint", "failure", at.Add(20*time.Second)))
	require.Equal(t, uint64(2), h.state.AutomationDispatchesPREventTotal, "both checks passed the PR-event dedup")
	assert.Empty(t, h.state.Running, "nothing starts inside the window")
	assert.Empty(t, h.state.AutomationQueue, "the lane holds the events, not the automation queue")
	require.Len(t, h.lane().Pending, 2)
	assert.Equal(t, []string{"ci", "lint"}, []string{h.lane().Pending[0].Kind, h.lane().Pending[1].Kind}, "a check's kind is its name, lower case")

	// The tick after the window starts the lane's run.
	h.state = h.o.tickPrelude(t.Context(), h.state, time.Now().Add(61*time.Second))
	require.Len(t, h.state.Running, 1, "ONE run")
	run := h.state.Running[h.issue.ID]
	require.NotNil(t, run)
	assert.Equal(t, h.key, run.PRLane, "the run carries its lane")
	assert.Equal(t, "check-done", run.AutomationID)
	assert.Equal(t, h.key, h.state.LatestRun[h.issue.ID].PRLane, "and so does its record")
	assert.Equal(t, run.RunID, h.lane().RunID, "the lane records the run's ID")
	assert.Empty(t, h.lane().Pending)
	assert.Equal(t, []string{"ci", "lint"}, h.lane().InFlightKinds)
	assert.Empty(t, h.state.AutomationQueue)

	prompt := h.waitPrompt()
	assert.Contains(t, prompt, "LANE events=[ci@h1/check-done;lint@h1/check-done;]", "trigger.events lists both checks")
	assert.Contains(t, prompt, "round=1 prev=0")
	assert.Contains(t, prompt, "pr="+testPRURL)

	// The run pushes h2: a round for each kind among its events.
	h.finishRun("h2")
	l := h.lane()
	assert.Empty(t, l.RunID)
	assert.Equal(t, map[string]int{"ci": 1, "lint": 1}, l.Rounds)
	assert.Equal(t, 1, l.RoundsTotal)
	assert.Equal(t, "h2", l.OwnHead)
	assert.Equal(t, "h2", l.LastHead)
	assert.Empty(t, h.state.Running, "nothing was pending: no follow-up")
	assert.Equal(t, 1, h.runner.promptCount(), "one run in all")
}

// TestPRLaneFollowUpRunsAfterNotBeside (#389, acceptance 2): an event that
// arrives while the lane's run is live starts no run beside it; one
// follow-up run starts after the exit, with every event that arrived
// meanwhile.
func TestPRLaneFollowUpRunsAfterNotBeside(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted},
		PREventAutomation{ID: "review-changes", TriggerType: config.AutomationTriggerPRReviewSubmitted})

	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	first := h.liveRunID()
	require.NotEmpty(t, first, "a window of 0 starts a lone event at once")
	assert.Equal(t, first, h.lane().RunID)
	require.Contains(t, h.waitPrompt(), "LANE events=[ci@h1/check-done;]")

	// Two events during the run: neither starts a run nor waits in the
	// automation queue beside it.
	h.deliver(PREvent{TriggerType: config.AutomationTriggerPRReviewSubmitted, PRURL: testPRURL, PRNumber: 42,
		ReviewID: "r1", ReviewAuthor: "greptile-apps[bot]", ReviewState: "changes_requested",
		ReviewSubmittedAt: time.Now(), HeadSHA: "h1", Source: "webhook"})
	h.deliver(checkEvent("h1", "lint", "failure", time.Now()))
	assert.Equal(t, first, h.liveRunID(), "the first run is still the only one")
	assert.Len(t, h.state.Running, 1)
	assert.Empty(t, h.state.AutomationQueue, "no second dispatch waits beside the live run")
	require.Len(t, h.lane().Pending, 2)
	assert.True(t, h.lane().FollowUp)
	assert.Equal(t, 1, h.runner.promptCount())

	h.finishRun("")
	second := h.liveRunID()
	require.NotEmpty(t, second, "the follow-up starts as soon as the run exits")
	assert.NotEqual(t, first, second)
	assert.Equal(t, second, h.lane().RunID)
	assert.Empty(t, h.lane().Pending, "one follow-up takes every event")
	assert.False(t, h.lane().FollowUp)
	prompt := h.waitPrompt()
	assert.Contains(t, prompt, "LANE events=[review@h1/review-changes;lint@h1/check-done;]")
	assert.Contains(t, prompt, "prev=1", "one lane run already started on h1")
	assert.Equal(t, 2, h.lane().RunsOnHead)

	h.finishRun("")
	assert.Empty(t, h.state.Running, "nothing else was pending")
	assert.Equal(t, 2, h.runner.promptCount(), "two runs in all: the first and ONE follow-up")
	assert.Equal(t, 2, h.lane().Runs)
	assert.Empty(t, h.lane().Rounds, "no run left a new head: no round")
}

// TestPRLaneRoundCapRaisesNeedsPerson (#389, acceptance 3): with
// max_rounds 2 the third round is not started and one needs-person item
// appears (raising it again adds nothing); a person's push resets the
// count and clears the item.
func TestPRLaneRoundCapRaisesNeedsPerson(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		MaxRounds: config.PRLaneMaxRounds{Default: 2}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})

	// Round 1: CI fails on h1, the fix pushes h2.
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	require.Contains(t, h.waitPrompt(), "round=1")
	h.finishRun("h2")
	// Round 2: CI fails on the agent's own h2 (no reset), the fix pushes h3.
	h.deliver(checkEvent("h2", "ci", "failure", time.Now()))
	assert.Equal(t, 0, h.lane().PersonPushes, "the agent's own head is not a person's push")
	require.Contains(t, h.waitPrompt(), "round=2 prev=0 ci_rounds=1")
	h.finishRun("h3")
	require.Equal(t, map[string]int{"ci": 2}, h.lane().Rounds)

	// The third round is not started: one needs-person item instead.
	feedBefore := len(h.state.Feed)
	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	assert.Empty(t, h.state.Running, "the capped kind starts no run")
	assert.Empty(t, h.state.AutomationQueue)
	assert.Equal(t, 2, h.runner.promptCount())
	require.Len(t, h.state.NeedsPerson, 1)
	var item NeedsPersonItem
	for _, it := range h.state.NeedsPerson {
		item = it
	}
	assert.Equal(t, "ENG-1", item.Identifier)
	assert.Equal(t, "ci", item.Kind)
	assert.Equal(t, "h3", item.HeadSHA)
	assert.Equal(t, testPRURL, item.PRURL)
	assert.Equal(t, needsPersonSourcePRLaneCap, item.Source)
	assert.Equal(t, "PR "+testPRURL+" reached its round cap for ci at h3: a person needs to look.", item.Text)
	assert.Equal(t, needsPersonKey("ENG-1", "ci", item.Text, "h3"), item.Key)
	require.Len(t, h.state.Feed, feedBefore+1, "one needs_person feed event")
	ev := h.state.Feed[len(h.state.Feed)-1]
	assert.Equal(t, FeedNeedsPerson, ev.Kind)
	assert.Equal(t, "ENG-1", ev.Identifier)
	assert.Equal(t, "ci", ev.Payload.Kind)
	assert.Equal(t, testPRURL, ev.Payload.PRURL)
	assert.Equal(t, 1, h.lane().CappedEvents)

	// The same item again (another failing CI run on h3) adds nothing.
	h.deliver(checkEvent("h3", "ci", "timed_out", time.Now()))
	assert.Len(t, h.state.NeedsPerson, 1, "deduplicated by (issue, kind, text, head)")
	assert.Len(t, h.state.Feed, feedBefore+1, "and no second feed event")
	assert.Equal(t, 2, h.lane().CappedEvents)
	assert.Empty(t, h.state.Running)

	// A person pushes h9 (a head no run left, while none is live): the
	// count resets, the item for h3 is cleared, and CI on h9 runs again.
	h.deliver(checkEvent("h9", "ci", "failure", time.Now()))
	assert.Equal(t, 1, h.lane().PersonPushes)
	assert.Empty(t, h.state.NeedsPerson, "the item for the old head is cleared")
	require.NotEmpty(t, h.liveRunID(), "the reset kind runs again")
	assert.Contains(t, h.waitPrompt(), "round=1 prev=0")
	assert.Empty(t, h.lane().Rounds)
	h.finishRun("h10")
	assert.Equal(t, map[string]int{"ci": 1}, h.lane().Rounds)
}

// TestPRLaneCountsSurviveRestart (#389, acceptance 4): the rounds, heads
// and needs-person items persist through the ledger writer; a restarted
// daemon (a real event loop over the same files) still refuses the capped
// round without raising the item twice, and a person's push still resets
// the count.
func TestPRLaneCountsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	files := func(o *Orchestrator) {
		o.SetPREventsFile(dir + "/pr_events.json")
		o.SetPRLanesFile(dir + "/pr_lanes.json")
		o.SetNeedsPersonFile(dir + "/needs_person.json")
	}
	laneCfg := config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true,
		MaxRounds: config.PRLaneMaxRounds{Default: 2}}
	rule := PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted}
	h := newLaneHarness(t, laneCfg, rule)
	files(h.o)
	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRun("h2")
	h.deliver(checkEvent("h2", "ci", "failure", time.Now()))
	h.waitPrompt()
	h.finishRun("h3")
	h.deliver(checkEvent("h3", "ci", "failure", time.Now()))
	require.Len(t, h.state.NeedsPerson, 1)
	// The event loop's store: the ledger writer persists the lanes.
	h.o.storeSnap(h.state)
	h.o.flushPersistence()

	// Restart: a new orchestrator over the same files, its real loop.
	h2 := newLaneHarness(t, laneCfg, rule)
	files(h2.o)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		_ = h2.o.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	require.Eventually(t, func() bool {
		l, ok := h2.o.Snapshot().PRLanes[h2.key]
		return ok && l.Rounds["ci"] == 2
	}, 5*time.Second, 10*time.Millisecond, "the lane's rounds survive the restart")
	snap := h2.o.Snapshot()
	l := snap.PRLanes[h2.key]
	assert.Equal(t, 2, l.RoundsTotal)
	assert.Equal(t, "h3", l.OwnHead)
	assert.Equal(t, []string{"h1", "h2", "h3"}, l.Heads)
	require.Len(t, snap.NeedsPerson, 1, "so does the needs-person item")
	assert.Contains(t, snap.ManagedPRs, testPRURL)

	// Another failing CI run on h3: still capped, still one item. (Not a
	// cancelled run: since #390 an infrastructure conclusion starts nothing.)
	require.Equal(t, 1, h2.o.DispatchPREventAutomations(ctx, h2.issue, checkEvent("h3", "ci", "timed_out", time.Now())))
	require.Eventually(t, func() bool { return h2.o.Snapshot().PRLanes[h2.key].CappedEvents == 2 }, 5*time.Second, 10*time.Millisecond)
	snap = h2.o.Snapshot()
	assert.Empty(t, snap.Running, "the third round is still refused after the restart")
	assert.Len(t, snap.NeedsPerson, 1, "and its item is not raised twice")

	// A person's push still resets the count.
	require.Equal(t, 1, h2.o.DispatchPREventAutomations(ctx, h2.issue, checkEvent("h9", "ci", "failure", time.Now())))
	select {
	case p := <-h2.runner.started:
		assert.Contains(t, p, "round=1")
	case <-time.After(10 * time.Second):
		t.Fatal("the reset kind did not run")
	}
	// The worker can start the run before the loop publishes the snapshot
	// that reset the rounds, so wait for the publish instead of reading the
	// snapshot once (it failed 4 of 30 runs under make chaos).
	require.Eventually(t, func() bool {
		snap := h2.o.Snapshot()
		return len(snap.NeedsPerson) == 0 && len(snap.PRLanes[h2.key].Rounds) == 0
	}, 5*time.Second, 10*time.Millisecond, "the push cleared the item and reset the rounds")
}

// TestAutomationsOutsideLanesUnchanged (#389, acceptance 5): an automation
// in no lane — and a lane automation for an issue with no managed PR —
// dispatches exactly as without pr_lanes: same queue entry, same trigger,
// same counters, no lane state.
func TestAutomationsOutsideLanesUnchanged(t *testing.T) {
	scenario := func(withLane bool) State {
		cfg := automationBaseCfg()
		cfg.Agent.Profiles["fixer"] = config.AgentProfile{Command: "claude"}
		cfg.Agent.MaxConcurrentAgents = 0 // an accepted dispatch waits in the queue, where it can be compared
		if withLane {
			cfg.Automations = []config.AutomationConfig{{ID: "laned-check", Profile: "fixer"}, {ID: "laned-sweep", Profile: "fixer"}}
			cfg.PRLanes = []config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"laned-check", "laned-sweep"},
				Concurrency: config.PRLaneConcurrencyPerPR, Coalesce: true, CoalesceWindowSeconds: 0, OnCap: config.PRLaneOnCapNeedsPerson}}
		}
		o := newOrchestratorForTest(cfg)
		o.SetPREventAutomations([]PREventAutomation{
			{ID: "on-review", TriggerType: config.AutomationTriggerPRReviewSubmitted, ProfileName: "fixer"},
			{ID: "fix-ci", TriggerType: config.AutomationTriggerPRCheckCompleted, ProfileName: "fixer"},
		})
		state := NewState(cfg)
		issue := automationIssue("In Review")
		managePR(&state, issue, time.Now().Add(-time.Hour), "h1")
		at := time.Now()
		deliverPREvent(t, o, &state, issue, PREvent{TriggerType: config.AutomationTriggerPRReviewSubmitted, PRURL: testPRURL,
			ReviewID: "r1", ReviewAuthor: "greptile-apps[bot]", ReviewState: "commented", ReviewSubmittedAt: at, HeadSHA: "h1"})
		deliverPREvent(t, o, &state, issue, checkEvent("h1", "ci", "failure", at))
		// A lane automation on an issue that manages no PR is not laned.
		other := domain.Issue{ID: "id2", Identifier: "ENG-2", Title: "T", State: "In Review"}
		o.dispatchOrQueueAutomation(t.Context(), &state, other, AutomationDispatch{AutomationID: "laned-sweep", ProfileName: "fixer",
			Trigger: AutomationTriggerContext{Type: config.AutomationTriggerCron, AutomationID: "laned-sweep", FiredAt: at}}, at)
		return state
	}
	plain, laned := scenario(false), scenario(true)

	assert.Empty(t, laned.PRLanes, "no dispatch was laned")
	assert.Equal(t, plain.AutomationQueueOrder, laned.AutomationQueueOrder)
	require.Len(t, laned.AutomationQueue, 3)
	// The two scenarios ran at different instants: only the times differ.
	untimed := func(e AutomationQueueEntry) AutomationQueueEntry {
		e.QueuedAt, e.FiredAt, e.LastFiredAt, e.LastAttemptAt, e.Trigger.FiredAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}
		e.Trigger.CheckCompletedAt, e.Trigger.ReviewSubmittedAt = time.Time{}, time.Time{}
		return e
	}
	for id, want := range plain.AutomationQueue {
		got := laned.AutomationQueue[id]
		require.NotNil(t, got, id)
		assert.Equal(t, untimed(*want), untimed(*got), "queue entry %s is unchanged", id)
		assert.Empty(t, got.PRLane)
		assert.Nil(t, got.Trigger.Events)
		assert.Zero(t, got.Trigger.Round)
	}
	assert.Equal(t, plain.AutomationDispatchesPREventTotal, laned.AutomationDispatchesPREventTotal)
	assert.Equal(t, plain.AutomationDroppedPREventDedupTotal, laned.AutomationDroppedPREventDedupTotal)

	// The trigger variables of a run in no lane are empty or zero.
	vars := automationTriggerBindings(&AutomationDispatch{Trigger: laned.AutomationQueue[laned.AutomationQueueOrder[0]].Trigger})["trigger"].(map[string]any)
	assert.Equal(t, []map[string]any{}, vars["events"])
	assert.Equal(t, 0, vars["round"])
	assert.Equal(t, map[string]any{}, vars["rounds_by_kind"])
	assert.Equal(t, 0, vars["previous_runs_on_head"])
}

// TestPRLaneOncePerHeadSkipsCronOnHandledHead (#389): a cron sweep of a
// lane automation names the issue's managed PR; it is skipped (and
// counted) on a head the lane already ran on, until a PR event arrives
// after that run.
func TestPRLaneOncePerHeadSkipsCronOnHandledHead(t *testing.T) {
	// The sweep is a cron rule of the same lane.
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true, Automations: []string{"sweep"}},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	sweep := func() {
		h.state = h.o.handleEvent(t.Context(), h.state, OrchestratorEvent{Type: EventDispatchAutomation, Issue: &h.issue,
			Automation: &AutomationDispatch{AutomationID: "sweep", ProfileName: "fixer", Instructions: laneInstructions,
				Trigger: AutomationTriggerContext{Type: config.AutomationTriggerCron, AutomationID: "sweep", FiredAt: time.Now()}}})
	}

	sweep() // the lane never ran on h1: the sweep runs
	require.NotEmpty(t, h.liveRunID())
	assert.Contains(t, h.waitPrompt(), "LANE events=[cron@/sweep;]", "a cron event's kind is its trigger type")
	h.finishRun("")

	sweep() // a second sweep on h1, nothing new since: skipped
	assert.Empty(t, h.state.Running)
	assert.Equal(t, 1, h.lane().OncePerHeadSkips)
	assert.Empty(t, h.lane().Pending)

	// A check on h1 runs (a PR event is never skipped); the sweep after
	// it is again on a head the lane ran on, with nothing new since.
	h.deliver(checkEvent("h1", "ci", "success", time.Now()))
	require.NotEmpty(t, h.liveRunID(), "the check itself runs")
	h.waitPrompt()
	h.finishRun("")
	sweep()
	assert.Empty(t, h.state.Running)
	assert.Equal(t, 2, h.lane().OncePerHeadSkips)

	// The gate itself, on real lane values: a sweep alone is admitted when
	// the lane never ran on the head, when its last run was on another
	// head, or when a PR event arrived after that run started.
	lane, _ := h.o.cfg.PRLane(laneTestID)
	cron := []PRLanePending{{Kind: config.AutomationTriggerCron, Dispatch: AutomationDispatch{AutomationID: "sweep", ProfileName: "fixer",
		Trigger: AutomationTriggerContext{Type: config.AutomationTriggerCron}}}}
	ran := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		lane  PRLane
		admit bool
	}{
		{"never ran", PRLane{LastHead: "h1"}, true},
		{"ran on this head, nothing since", PRLane{LastHead: "h1", LastRunHead: "h1", LastRunAt: ran}, false},
		{"ran on this head, a PR event after", PRLane{LastHead: "h1", LastRunHead: "h1", LastRunAt: ran, LastPREventAt: ran.Add(time.Second)}, true},
		{"ran on an older head", PRLane{LastHead: "h2", LastRunHead: "h1", LastRunAt: ran}, true},
	} {
		l := tc.lane
		_, _, ok := h.o.prLaneRun(&h.state, h.key, &l, lane, cron, time.Now())
		assert.Equal(t, tc.admit, ok, tc.name)
	}
	off := lane
	off.OncePerHead = false
	l := PRLane{LastHead: "h1", LastRunHead: "h1", LastRunAt: ran}
	_, _, ok := h.o.prLaneRun(&h.state, h.key, &l, off, cron, time.Now())
	assert.True(t, ok, "once_per_head off: the sweep runs again on the same head")
}

// TestPRLaneRunQueuedHoldsTheLane (#389): a lane run that admission
// queues keeps the lane waiting — a new event adds to pending, never a
// second queue entry — and the run's start from the queue links it to the
// lane. A queue entry dropped without a start frees the lane.
func TestPRLaneRunQueuedHoldsTheLane(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.state.MaxConcurrentAgents = 0 // no slot: admission queues the lane's run

	h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
	require.Len(t, h.state.AutomationQueue, 1)
	entry := sortedAutomationQueue(h.state)[0]
	assert.Equal(t, h.key, entry.PRLane)
	assert.Equal(t, AutomationQueueReasonNoSlots, entry.Reason)
	assert.Equal(t, entry.ID, h.lane().QueueID)
	assert.Empty(t, h.lane().RunID)

	h.deliver(checkEvent("h1", "lint", "failure", time.Now()))
	assert.Len(t, h.state.AutomationQueue, 1, "the waiting lane run is not doubled")
	require.Len(t, h.lane().Pending, 1)
	assert.True(t, h.lane().FollowUp)

	// A slot frees: the queue starts the lane's run, which the lane records.
	h.state.MaxConcurrentAgents = 3
	h.o.drainAutomationQueue(t.Context(), &h.state, time.Now())
	require.NotEmpty(t, h.liveRunID())
	assert.Equal(t, h.liveRunID(), h.lane().RunID)
	assert.Empty(t, h.lane().QueueID)
	assert.Equal(t, h.key, h.state.Running[h.issue.ID].PRLane)
	assert.Contains(t, h.waitPrompt(), "LANE events=[ci@h1/check-done;]")
	h.finishRun("")
	assert.Contains(t, h.waitPrompt(), "LANE events=[lint@h1/check-done;]", "the event that waited is the follow-up")
	h.finishRun("")

	// A queued lane run whose entry is dropped (here: by hand) frees the lane.
	h.state.MaxConcurrentAgents = 0
	h.deliver(checkEvent("h1", "build", "failure", time.Now()))
	qid := h.lane().QueueID
	require.NotEmpty(t, qid)
	removeAutomationQueueEntry(&h.state, qid)
	h.o.pumpPRLanes(t.Context(), &h.state, time.Now())
	assert.Empty(t, h.lane().QueueID, "the lane no longer waits on an entry that is gone")
	assert.Empty(t, h.lane().InFlightKinds)
}

// TestPRLaneRunFreedAfterRestart (#389): a run the lane file names as live
// did not survive the restart; the first pump frees the lane and the
// events that waited start.
func TestPRLaneRunFreedAfterRestart(t *testing.T) {
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 60, OncePerHead: true},
		PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	l := PRLane{Lane: laneTestID, PRURL: testPRURL, IssueID: h.issue.ID, Identifier: h.issue.Identifier, Issue: h.issue,
		RunID: "run-before-restart", InFlightKinds: []string{"ci"},
		Pending: []PRLanePending{{Kind: "lint", ArrivedAt: time.Now(), Dispatch: AutomationDispatch{AutomationID: "check-done", ProfileName: "fixer",
			Instructions: laneInstructions, Trigger: AutomationTriggerContext{Type: config.AutomationTriggerPRCheckCompleted,
				AutomationID: "check-done", PRURL: testPRURL, HeadSHA: "h1", CheckName: "lint", CheckConclusion: "failure"}}}}}
	h.state.PRLanes[h.key] = l
	h.o.pumpPRLanes(t.Context(), &h.state, time.Now())
	require.NotEmpty(t, h.liveRunID(), "the lane is freed and its waiting event starts without the window")
	assert.NotEqual(t, "run-before-restart", h.lane().RunID)
	assert.Contains(t, h.waitPrompt(), "LANE events=[lint@h1/check-done;]")
}

// TestPRLaneStateIsPrunedWhenTheIssueTurnsTerminal (#389): the lanes and
// needs-person items of an issue that turned terminal are dropped.
func TestPRLaneStateIsPrunedWhenTheIssueTurnsTerminal(t *testing.T) {
	state := NewState(automationBaseCfg())
	state.PRLanes["pr-fix|"+testPRURL] = PRLane{Lane: "pr-fix", PRURL: testPRURL, Identifier: "ENG-1"}
	state.PRLanes["pr-fix|other"] = PRLane{Lane: "pr-fix", PRURL: "other", Identifier: "ENG-2"}
	state.NeedsPerson["k1"] = NeedsPersonItem{Key: "k1", Identifier: "ENG-1"}
	state.NeedsPerson["k2"] = NeedsPersonItem{Key: "k2", Identifier: "ENG-2"}
	pruneTerminalRuntimeLedgers(&state, map[string]struct{}{"ENG-1": {}})
	assert.NotContains(t, state.PRLanes, "pr-fix|"+testPRURL)
	assert.Contains(t, state.PRLanes, "pr-fix|other")
	assert.NotContains(t, state.NeedsPerson, "k1")
	assert.Contains(t, state.NeedsPerson, "k2")
}

// TestPRLaneLoadDropsUnconfiguredLanes (#389): a lane the configuration no
// longer has is dropped at load with its events; a malformed file is
// quarantined.
func TestPRLaneLoadDropsUnconfiguredLanes(t *testing.T) {
	dir := t.TempDir()
	h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true}, PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted})
	h.o.SetPRLanesFile(dir + "/pr_lanes.json")
	h.state.PRLanes[h.key] = PRLane{Lane: laneTestID, PRURL: testPRURL, Identifier: "ENG-1", Rounds: map[string]int{"ci": 1}}
	h.state.PRLanes[prLaneKey("gone", testPRURL)] = PRLane{Lane: "gone", PRURL: testPRURL, Identifier: "ENG-1"}
	h.o.savePRLanesToDisk(h.state.Clone())
	h.o.flushPersistence()

	loaded := h.o.loadPRLanesFromDisk(NewState(h.o.cfg))
	assert.Contains(t, loaded.PRLanes, h.key)
	assert.NotContains(t, loaded.PRLanes, prLaneKey("gone", testPRURL), "a lane no longer configured is dropped")
	assert.Equal(t, map[string]int{"ci": 1}, loaded.PRLanes[h.key].Rounds)

	require.NoError(t, writeTestFile(dir+"/pr_lanes.json", "{not json"))
	assert.Empty(t, h.o.loadPRLanesFromDisk(NewState(h.o.cfg)).PRLanes, "a corrupt file starts empty")
}

// TestPRLaneKinds (#389): what each event counts rounds by.
func TestPRLaneKinds(t *testing.T) {
	assert.Equal(t, "greptile review", prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerPRCheckCompleted, CheckName: " Greptile Review "}))
	assert.Equal(t, config.AutomationTriggerPRCheckCompleted, prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerPRCheckCompleted}))
	assert.Equal(t, "review", prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerPRReviewSubmitted}))
	assert.Equal(t, "conflict", prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerPRMergeableChanged}))
	assert.Equal(t, "push", prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerPRSynchronized}))
	assert.Equal(t, config.AutomationTriggerTrackerComment, prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerTrackerComment}))
	assert.Equal(t, config.AutomationTriggerCron, prLaneEventKind(AutomationTriggerContext{Type: config.AutomationTriggerCron}))
}

// writeTestFile writes content to path.
func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// TestPRLaneOwnPushDoesNotFireTheLane (#389): the push a lane's run makes
// does not start the lane again through its pr_synchronized rule, whether
// the push event arrives while the run is live or after its exit; a
// person's push does.
func TestPRLaneOwnPushDoesNotFireTheLane(t *testing.T) {
	push := func(sha string) PREvent {
		return PREvent{TriggerType: config.AutomationTriggerPRSynchronized, PRURL: testPRURL, PRNumber: 42,
			Branch: "itervox/eng-1", HeadSHA: sha, Source: "webhook"}
	}
	for _, during := range []bool{true, false} {
		h := newLaneHarness(t, config.PRLaneConfig{Coalesce: true, CoalesceWindowSeconds: 0, OncePerHead: true},
			PREventAutomation{ID: "check-done", TriggerType: config.AutomationTriggerPRCheckCompleted},
			PREventAutomation{ID: "on-push", TriggerType: config.AutomationTriggerPRSynchronized})
		h.deliver(checkEvent("h1", "ci", "failure", time.Now()))
		h.waitPrompt()
		if during {
			h.deliver(push("h2")) // the run's own push, seen while it runs
			require.Len(t, h.lane().Pending, 1)
			assert.Equal(t, 0, h.lane().PersonPushes, "a head first seen during the run is the run's")
		}
		h.finishRun("h2")
		if !during {
			h.deliver(push("h2")) // the same push, reported after the exit
		}
		assert.Empty(t, h.state.Running, "during=%v: the lane's own push starts nothing", during)
		assert.Empty(t, h.lane().Pending)
		assert.Equal(t, uint64(1), h.state.AutomationDropsSelfReentryTotal)
		assert.Equal(t, 1, h.runner.promptCount())

		h.deliver(push("h7")) // a person's push
		assert.Equal(t, 1, h.lane().PersonPushes)
		require.NotEmpty(t, h.liveRunID(), "a person's push fires the lane")
		assert.Contains(t, h.waitPrompt(), "LANE events=[push@h7/on-push;]")
		h.finishRun("")
	}
}
