package orchestrator

import (
	"context"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// labelCountingRunner finishes every turn at once and counts them.
type labelCountingRunner struct{ turns atomic.Int64 }

func (r *labelCountingRunner) RunTurn(context.Context, agent.Logger, func(agent.TurnResult), *string, string, string, string, string, string, int, int, agent.PermissionMode) (agent.TurnResult, error) {
	n := r.turns.Add(1)
	return agent.TurnResult{SessionID: "s", ResultText: "done " + strconv.FormatInt(n, 10), InputTokens: 1, OutputTokens: 1, TotalTokens: 2}, nil
}

// The issue's example: on Done, swap the dispatch label for a record label.
func doneSwap() config.LabelTransition {
	return config.LabelTransition{OnState: "Done", Remove: []string{"itervox-compatible"}, Add: []string{"itervox-built"}, OnlyManaged: true}
}

func labelCfg(transitions ...config.LabelTransition) *config.Config {
	cfg := automationBaseCfg()
	cfg.Polling.IntervalMs = 20
	cfg.Agent.MaxTurns = 1
	cfg.Tracker.TerminalStates = []string{"Done", "Canceled"}
	cfg.Tracker.CompletionState = "In Review" // neither active nor terminal
	cfg.Tracker.LabelTransitions = transitions
	return cfg
}

func labelIssue(id, ident, state string) domain.Issue {
	return domain.Issue{ID: id, Identifier: ident, Title: "T", State: state, Labels: []string{"itervox-compatible"}}
}

func labelsOf(t *testing.T, mt *tracker.MemoryTracker, id string) []string {
	t.Helper()
	issues, err := mt.FetchIssueStatesByIDs(context.Background(), []string{id})
	require.NoError(t, err)
	require.Len(t, issues, 1)
	return issues[0].Labels
}

// startLabelOrch runs a fresh orchestrator over mt with the ledger at path
// until the test ends (Run returns before the temp dir is removed).
func startLabelOrch(t *testing.T, cfg *config.Config, mt *tracker.MemoryTracker, path string) (*Orchestrator, *labelCountingRunner, context.CancelFunc) {
	t.Helper()
	runner := &labelCountingRunner{}
	o := New(cfg, mt, runner, &stubWorkspaceProvider{path: t.TempDir()})
	o.SetLabelTransitionsFile(path)
	o.labelReadEvery = 20 * time.Millisecond
	o.labelRetryEvery = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = o.Run(ctx); close(done) }() // test driver
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("Run did not return")
		}
	}
	t.Cleanup(stop)
	return o, runner, stop
}

func managedRunFinished(o *Orchestrator, ident string) bool {
	for _, h := range o.RunHistory() {
		if h.Identifier == ident {
			return true
		}
	}
	return false
}

// TestLabelTransitionManagedIssueToDone (#368 acceptance 1-3): a managed
// issue that moves to Done gets itervox-compatible removed and
// itervox-built added with no agent run; an unmanaged issue with the same
// label moving to Done is unchanged; a managed issue moving to Canceled is
// unchanged.
func TestLabelTransitionManagedIssueToDone(t *testing.T) {
	cfg := labelCfg(doneSwap())
	mt := tracker.NewMemoryTracker([]domain.Issue{
		labelIssue("id1", "ENG-1", "Todo"),
		labelIssue("id3", "ENG-3", "Todo"),
		labelIssue("id2", "ENG-2", "In Review"), // never dispatched: unmanaged
	}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o, runner, _ := startLabelOrch(t, cfg, mt, filepath.Join(t.TempDir(), "label_transitions.json"))

	require.Eventually(t, func() bool { return managedRunFinished(o, "ENG-1") && managedRunFinished(o, "ENG-3") },
		10*time.Second, 10*time.Millisecond, "both managed issues run once")
	require.Eventually(t, func() bool {
		s := o.Snapshot()
		return s.LabelWatch["id1"].State == "In Review" && s.LabelWatch["id3"].State == "In Review"
	}, 5*time.Second, 10*time.Millisecond, "the watched issues are seen in review")
	turns := runner.turns.Load()

	mt.SetIssueState("id1", "Done")
	mt.SetIssueState("id3", "Canceled")
	mt.SetIssueState("id2", "Done")

	require.Eventually(t, func() bool {
		l := labelsOf(t, mt, "id1")
		return len(l) == 1 && l[0] == "itervox-built"
	}, 5*time.Second, 10*time.Millisecond, "the managed Done issue's labels are swapped")
	require.Eventually(t, func() bool { return o.Snapshot().LabelWatch["id3"].State == "Canceled" },
		5*time.Second, 10*time.Millisecond, "the canceled issue's move is seen")
	time.Sleep(150 * time.Millisecond) // several more ticks and reads

	assert.Equal(t, []string{"itervox-compatible"}, labelsOf(t, mt, "id3"), "Canceled does not apply a Done transition")
	assert.Equal(t, []string{"itervox-compatible"}, labelsOf(t, mt, "id2"), "an unmanaged issue is unchanged")
	assert.Equal(t, 1, mt.LabelEdits(), "exactly one label write")
	assert.Equal(t, turns, runner.turns.Load(), "no agent starts for the transition")
	s := o.Snapshot()
	w := s.LabelWatch["id1"]
	assert.True(t, w.Managed)
	assert.Equal(t, "Done", w.AppliedState)
	assert.Empty(t, w.Owed)
	_, watched := s.LabelWatch["id2"]
	assert.False(t, watched, "only_managed transitions never watch an issue itervox did not run on")
	var applied int
	for _, ev := range s.Feed {
		if ev.Kind == FeedLabelTransition && ev.Identifier == "ENG-1" && ev.Payload.Outcome == labelApplied {
			applied++
			assert.Equal(t, "Done: -itervox-compatible +itervox-built", ev.Payload.Reason)
		}
	}
	assert.Equal(t, 1, applied, "the transition is recorded in the feed once")
}

// TestLabelTransitionNotReappliedAfterRestart (#368 acceptance 4): after a
// restart, an issue already transitioned is not written again, even though
// it is still in Done (here someone put the old label back by hand: a
// re-apply would remove it).
func TestLabelTransitionNotReappliedAfterRestart(t *testing.T) {
	cfg := labelCfg(doneSwap())
	mt := tracker.NewMemoryTracker([]domain.Issue{labelIssue("id1", "ENG-1", "Todo")},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	path := filepath.Join(t.TempDir(), "label_transitions.json")
	o, _, stop := startLabelOrch(t, cfg, mt, path)
	require.Eventually(t, func() bool { return o.Snapshot().LabelWatch["id1"].State == "In Review" },
		10*time.Second, 10*time.Millisecond)
	mt.SetIssueState("id1", "Done")
	require.Eventually(t, func() bool { return mt.LabelEdits() == 1 }, 5*time.Second, 10*time.Millisecond)
	stop()

	require.NoError(t, mt.EditIssueLabels(context.Background(), "id1", []string{"itervox-compatible"}, nil))
	edits := mt.LabelEdits()

	o2, runner2, _ := startLabelOrch(t, cfg, mt, path)
	require.Eventually(t, func() bool { return o2.Snapshot().LabelWatch["id1"].AppliedState == "Done" },
		5*time.Second, 10*time.Millisecond, "the restarted daemon loads the ledger")
	time.Sleep(200 * time.Millisecond) // many ticks and reads
	assert.Equal(t, edits, mt.LabelEdits(), "no label write after the restart")
	assert.ElementsMatch(t, []string{"itervox-built", "itervox-compatible"}, labelsOf(t, mt, "id1"))
	assert.Zero(t, runner2.turns.Load(), "the Done issue starts nothing")
	assert.True(t, o2.Snapshot().LabelWatch["id1"].Managed, "managed survives the restart")
}

// TestLabelTransitionFailedWriteRetriedAcrossRestart (#368): a failed label
// write stays owed, is logged in RecentFailures and the feed, is retried,
// and survives a restart; once the tracker accepts it, it lands once.
func TestLabelTransitionFailedWriteRetriedAcrossRestart(t *testing.T) {
	cfg := labelCfg(doneSwap())
	mt := tracker.NewMemoryTracker([]domain.Issue{labelIssue("id1", "ENG-1", "Todo")},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	path := filepath.Join(t.TempDir(), "label_transitions.json")
	o, _, stop := startLabelOrch(t, cfg, mt, path)
	require.Eventually(t, func() bool { return o.Snapshot().LabelWatch["id1"].State == "In Review" },
		10*time.Second, 10*time.Millisecond)
	mt.FailLabelEdits(&tracker.LabelNotFoundError{Adapter: "memory", Labels: []string{"itervox-built"}})
	mt.SetIssueState("id1", "Done")
	require.Eventually(t, func() bool { return o.Snapshot().LabelWatch["id1"].Attempts >= 2 },
		5*time.Second, 10*time.Millisecond, "the failed write is retried")
	s := o.Snapshot()
	assert.Equal(t, "Done", s.LabelWatch["id1"].Owed, "still owed")
	assert.Contains(t, s.LabelWatch["id1"].LastError, "itervox-built")
	var failures int
	for _, f := range s.RecentFailures {
		if f.Source == "label_transition" && f.Identifier == "ENG-1" {
			failures += f.Count
		}
	}
	assert.GreaterOrEqual(t, failures, 2, "every failure is recorded (coalesced, counted)")
	var failedFeed int
	for _, ev := range s.Feed {
		if ev.Kind == FeedLabelTransition && ev.Payload.Outcome == labelFailed {
			failedFeed++
		}
	}
	assert.Equal(t, 1, failedFeed, "the feed records the entry's first failure")
	stop()

	mt.FailLabelEdits(nil)
	o2, _, _ := startLabelOrch(t, cfg, mt, path)
	require.Eventually(t, func() bool {
		l := labelsOf(t, mt, "id1")
		return len(l) == 1 && l[0] == "itervox-built"
	}, 5*time.Second, 10*time.Millisecond, "the owed edit survives the restart and lands")
	require.Eventually(t, func() bool { return o2.Snapshot().LabelWatch["id1"].Owed == "" }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, mt.LabelEdits())
}

// TestLabelTransitionOnlyManagedFalseWatchesCandidates (#368): with
// only_managed: false the issues the poll offers are watched too, so an
// unmanaged issue entering the state is transitioned; the only_managed
// entries still skip it.
func TestLabelTransitionOnlyManagedFalseWatchesCandidates(t *testing.T) {
	everyone := config.LabelTransition{OnState: "Done", Add: []string{"closed-out"}, OnlyManaged: false}
	cfg := labelCfg(doneSwap(), everyone)
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	state := NewState(cfg)
	now := time.Now()
	o.observeLabelCandidates(&state, []domain.Issue{labelIssue("id9", "ENG-9", "Todo")}, now)
	require.Contains(t, state.LabelWatch, "id9")
	assert.False(t, state.LabelWatch["id9"].Managed)
	assert.Empty(t, state.LabelWatch["id9"].Owed, "the first sight is a baseline")

	o.observeLabelState(&state, "id9", "ENG-9", "Done", now)
	assert.Equal(t, "Done", state.LabelWatch["id9"].Owed)
	add, remove, _ := cfg.Tracker.LabelTransitionsFor("Done", state.LabelWatch["id9"].Managed)
	assert.Equal(t, []string{"closed-out"}, add, "only the only_managed: false entry applies")
	assert.Empty(t, remove)
}

// TestLabelTransitionFirstSightIsBaseline: an issue first seen already in
// on_state did not move into it while watched, so nothing is owed.
func TestLabelTransitionFirstSightIsBaseline(t *testing.T) {
	cfg := labelCfg(config.LabelTransition{OnState: "Todo", Add: []string{"queued"}, OnlyManaged: false})
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	state := NewState(cfg)
	o.observeLabelCandidates(&state, []domain.Issue{labelIssue("id9", "ENG-9", "Todo")}, time.Now())
	require.Contains(t, state.LabelWatch, "id9")
	assert.Equal(t, "Todo", state.LabelWatch["id9"].State)
	assert.Empty(t, state.LabelWatch["id9"].Owed, "first seen in on_state: a baseline, not an entry")
}

// TestLabelTransitionWatchAllOffIgnoresCandidates: without an only_managed:
// false entry, a candidate itervox did not run on is never watched, so a
// later Done cannot owe it anything.
func TestLabelTransitionWatchAllOffIgnoresCandidates(t *testing.T) {
	cfg := labelCfg(doneSwap())
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	state := NewState(cfg)
	o.observeLabelCandidates(&state, []domain.Issue{labelIssue("id9", "ENG-9", "Todo")}, time.Now())
	assert.NotContains(t, state.LabelWatch, "id9")
	assert.False(t, o.observeLabelState(&state, "id9", "ENG-9", "Done", time.Now()))
}

// TestLabelTransitionUnmanagedWatchNeverOwesManagedOnly: the managed flag
// is the gate even for a watched issue — an only_managed entry owes an
// unmanaged watch nothing.
func TestLabelTransitionUnmanagedWatchNeverOwesManagedOnly(t *testing.T) {
	cfg := labelCfg(doneSwap())
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	state := NewState(cfg)
	state.LabelWatch["id9"] = LabelWatch{IssueID: "id9", Identifier: "ENG-9", State: "In Review"}
	o.observeLabelState(&state, "id9", "ENG-9", "Done", time.Now())
	assert.Empty(t, state.LabelWatch["id9"].Owed)
}

// TestLabelTransitionReentryAppliesAgain: at most once per state entry —
// leaving Done and entering it again owes the edit again; a stale apply
// outcome for the earlier entry changes nothing.
func TestLabelTransitionReentryAppliesAgain(t *testing.T) {
	cfg := labelCfg(doneSwap())
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	state := NewState(cfg)
	t0 := time.Now()
	state.LabelWatch["id1"] = LabelWatch{IssueID: "id1", Identifier: "ENG-1", Managed: true, State: "In Review"}
	o.observeLabelState(&state, "id1", "ENG-1", "Done", t0)
	first := state.LabelWatch["id1"].OwedAt
	o.handleLabelTransitionSettled(&state, OrchestratorEvent{labelSettle: &labelSettle{issueID: "id1", owed: "Done", owedAt: first, outcome: labelApplied}}, t0)
	require.Empty(t, state.LabelWatch["id1"].Owed)
	o.observeLabelState(&state, "id1", "ENG-1", "Done", t0.Add(time.Second))
	assert.Empty(t, state.LabelWatch["id1"].Owed, "staying in Done owes nothing")

	o.observeLabelState(&state, "id1", "ENG-1", "Todo", t0.Add(2*time.Second))
	o.observeLabelState(&state, "id1", "ENG-1", "Done", t0.Add(3*time.Second))
	w := state.LabelWatch["id1"]
	require.Equal(t, "Done", w.Owed, "a new entry into Done owes the edit again")
	o.handleLabelTransitionSettled(&state, OrchestratorEvent{labelSettle: &labelSettle{issueID: "id1", owed: "Done", owedAt: first, outcome: labelApplied}}, t0)
	assert.Equal(t, "Done", state.LabelWatch["id1"].Owed, "an outcome for the earlier entry is ignored")
}

// TestLabelTransitionSupersededByLaterMove: the apply re-reads the issue;
// when it already left the owed state nothing is written and the new
// state is observed.
func TestLabelTransitionSupersededByLaterMove(t *testing.T) {
	cfg := labelCfg(doneSwap())
	mt := tracker.NewMemoryTracker([]domain.Issue{labelIssue("id1", "ENG-1", "Todo")}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	w := LabelWatch{IssueID: "id1", Identifier: "ENG-1", Managed: true, State: "Done", Owed: "Done"}
	add, remove, _ := cfg.Tracker.LabelTransitionsFor("Done", true)
	outcome, current, err := writeLabelTransition(mt, w, add, remove)
	require.NoError(t, err)
	assert.Equal(t, labelSuperseded, outcome)
	assert.Equal(t, "Todo", current)
	assert.Zero(t, mt.LabelEdits())

	mt.SetIssueState("id1", "Done")
	outcome, _, err = writeLabelTransition(mt, w, add, remove)
	require.NoError(t, err)
	assert.Equal(t, labelApplied, outcome)
	assert.Equal(t, []string{"itervox-built"}, labelsOf(t, mt, "id1"))
}

// TestLabelTransitionTrackerWithoutLabelEditor: a tracker that cannot edit
// labels fails the apply (retried, logged), never silently drops it.
func TestLabelTransitionTrackerWithoutLabelEditor(t *testing.T) {
	type plainTracker struct{ tracker.Tracker }
	mt := tracker.NewMemoryTracker([]domain.Issue{labelIssue("id1", "ENG-1", "Done")}, nil, nil)
	outcome, _, err := writeLabelTransition(plainTracker{mt}, LabelWatch{IssueID: "id1", Owed: "Done"}, []string{"x"}, nil)
	assert.Equal(t, labelFailed, outcome)
	assert.Error(t, err)
}

func TestLabelRetryDelayBackoff(t *testing.T) {
	assert.Equal(t, 30*time.Second, labelRetryDelay(30*time.Second, 1))
	assert.Equal(t, 60*time.Second, labelRetryDelay(30*time.Second, 2))
	assert.Equal(t, labelRetryMax, labelRetryDelay(30*time.Second, 50))
}

// TestLabelTransitionApplyParallelCap: a burst of owed edits never puts
// more than labelApplyParallel writes in flight; the rest wait a tick.
func TestLabelTransitionApplyParallelCap(t *testing.T) {
	cfg := labelCfg(doneSwap())
	var issues []domain.Issue
	state := NewState(cfg)
	now := time.Now()
	for i := range 12 {
		id := "id" + strconv.Itoa(i)
		issues = append(issues, labelIssue(id, "ENG-"+strconv.Itoa(i), "Done"))
		state.LabelWatch[id] = LabelWatch{IssueID: id, Identifier: "ENG-" + strconv.Itoa(i), Managed: true,
			State: "Done", Owed: "Done", OwedAt: now.Add(time.Duration(i) * time.Millisecond), NextAttemptAt: now}
	}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	o.events = make(chan OrchestratorEvent, 64)
	o.applyOwedLabelTransitions(&state, now)
	o.discardWg.Wait()
	started := 0
	for _, w := range state.LabelWatch {
		if !w.applyingSince.IsZero() {
			started++
		}
	}
	assert.Equal(t, labelApplyParallel, started)
	assert.Len(t, o.events, labelApplyParallel)
	assert.False(t, state.LabelWatch["id0"].applyingSince.IsZero(), "the oldest entries go first")
	assert.True(t, state.LabelWatch["id11"].applyingSince.IsZero())
	o.applyOwedLabelTransitions(&state, now)
	assert.Equal(t, labelApplyParallel, func() int {
		n := 0
		for _, w := range state.LabelWatch {
			if !w.applyingSince.IsZero() {
				n++
			}
		}
		return n
	}(), "nothing more starts while the cap is in flight")
}

// TestLabelWatchReadTargets: the by-ID read covers watched issues the poll
// did not offer and that were not last seen terminal — never a terminal
// issue (#155) — oldest seen first, bounded.
func TestLabelWatchReadTargets(t *testing.T) {
	cfg := labelCfg(doneSwap())
	state := NewState(cfg)
	now := time.Now()
	state.LabelWatch["review"] = LabelWatch{IssueID: "review", State: "In Review", SeenAt: now}
	state.LabelWatch["active-gone"] = LabelWatch{IssueID: "active-gone", State: "Todo", SeenAt: now.Add(-time.Minute)}
	state.LabelWatch["active-polled"] = LabelWatch{IssueID: "active-polled", State: "Todo", SeenAt: now}
	state.LabelWatch["done"] = LabelWatch{IssueID: "done", State: "Done", SeenAt: now}
	state.LabelWatch["canceled"] = LabelWatch{IssueID: "canceled", State: "canceled", SeenAt: now}
	got := labelWatchReadTargets(&state, func(id string) bool { return id == "active-polled" })
	assert.Equal(t, []string{"active-gone", "review"}, got)

	for i := range labelWatchReadBatch + 5 {
		id := "r" + strconv.Itoa(i)
		state.LabelWatch[id] = LabelWatch{IssueID: id, State: "In Review", SeenAt: now}
	}
	assert.Len(t, labelWatchReadTargets(&state, func(string) bool { return false }), labelWatchReadBatch)
}

// TestLabelWatchReadPacedAndBreaker: one read in flight, at most once per
// interval, none while the tracker breaker is open.
func TestLabelWatchReadPacedAndBreaker(t *testing.T) {
	cfg := labelCfg(doneSwap())
	mt := tracker.NewMemoryTracker([]domain.Issue{labelIssue("id1", "ENG-1", "Done")}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &labelCountingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	o.events = make(chan OrchestratorEvent, 8)
	state := NewState(cfg)
	now := time.Now()
	state.LabelWatch["id1"] = LabelWatch{IssueID: "id1", Identifier: "ENG-1", Managed: true, State: "In Review", SeenAt: now}

	state.TrackerBreaker.OpenUntil = now.Add(time.Minute)
	o.maybeReadLabelWatch(&state, nil, now)
	assert.False(t, state.LabelWatchReadInFlight, "no read while the breaker is open")
	state.TrackerBreaker.OpenUntil = time.Time{}

	o.maybeReadLabelWatch(&state, nil, now)
	require.True(t, state.LabelWatchReadInFlight)
	o.discardWg.Wait()
	ev := <-o.events
	require.Equal(t, EventLabelWatchRead, ev.Type)
	o.handleLabelWatchRead(&state, ev, now)
	assert.False(t, state.LabelWatchReadInFlight)
	assert.Equal(t, "Done", state.LabelWatch["id1"].Owed, "the read saw the move into Done")

	state.LabelWatch["id1"] = LabelWatch{IssueID: "id1", Identifier: "ENG-1", Managed: true, State: "In Review"}
	o.maybeReadLabelWatch(&state, nil, now.Add(time.Minute))
	assert.False(t, state.LabelWatchReadInFlight, "not again within the interval")
	o.maybeReadLabelWatch(&state, nil, now.Add(labelWatchReadInterval))
	assert.True(t, state.LabelWatchReadInFlight, "again once the interval passed")
	o.discardWg.Wait()
}
