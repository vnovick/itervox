package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issuefilter"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/local"
	"github.com/vnovick/itervox/internal/workspace"
)

// #388: a plan split's sub-issues take what the dispatch filter reads from
// the parent, are linked under it, and hold it until they are done.

// newSplitServiceWith is newSplitService with the parent's labels and
// assignees and a tracker filter.
func newSplitServiceWith(t *testing.T, parent domain.Issue, filter issuefilter.Filter) (*planService, *failingCreator) {
	t.Helper()
	svc, _ := newSplitService(t, parent.State, []string{"Backlog"})
	mt := tracker.NewMemoryTracker([]domain.Issue{parent}, []string{"Todo", "In Progress"}, []string{"Done"})
	fc := &failingCreator{MemoryTracker: mt}
	svc.tracker = fc
	svc.cfg.Tracker.Filter = filter
	svc.cfg.Tracker.TerminalStates = []string{"Done"}
	svc.cfg.Agent.MaxConcurrentAgents = 5
	return svc, fc
}

func splitChildren(t *testing.T, fc *failingCreator, p issueplan.Plan) map[string]*domain.Issue {
	t.Helper()
	out := map[string]*domain.Issue{}
	for _, c := range p.Children {
		iss, err := fc.FetchIssueByIdentifier(context.Background(), c.Identifier)
		require.NoError(t, err)
		out[c.StepID] = iss
	}
	return out
}

// TestPlanSplitChildrenDispatchUnderALabelAndAssigneeFilter: with
// tracker.filter labels_any [agent] and assignee me, splitting an issue
// labelled agent and assigned to me creates sub-issues carrying agent (and
// not the parent's other labels) and the same assignee: each matches the
// filter, so the tracker reads it, and the independent ones are eligible
// to dispatch. labels: all copies every label.
func TestPlanSplitChildrenDispatchUnderALabelAndAssigneeFilter(t *testing.T) {
	filter := issuefilter.Filter{{LabelsAny: []string{"Agent"}, Assignee: "me"}}
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog",
		Labels: []string{"agent", "backend"}, Assignees: []string{"user-me"}}
	svc, fc := newSplitServiceWith(t, parent, filter)
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 3)

	env := issuefilter.Env{Assignee: func(spec string) (string, bool) { return "user-me", spec == "me" },
		ActiveStates: []string{"Todo", "In Progress"}}
	m, known := filter.Match(parent, env)
	require.True(t, m && known, "the parent itself matches")
	state := orchestrator.NewState(svc.cfg)
	for step, child := range splitChildren(t, fc, p) {
		assert.Equal(t, []string{"agent"}, child.Labels, "step %s: the dispatch label only", step)
		assert.Equal(t, []string{"user-me"}, child.Assignees, "step %s", step)
		m, known := filter.Match(*child, env)
		assert.True(t, m && known, "step %s matches the dispatch filter", step)
		if step != "s3" { // s3 waits for its blocker step
			assert.Empty(t, orchestrator.IneligibleReason(*child, state, svc.cfg), "step %s dispatches", step)
		}
	}

	svc, fc = newSplitServiceWith(t, parent, filter)
	svc.cfg.Agent.PlanSplit.Labels = config.PlanSplitLabelsAll
	p, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"agent", "backend"}, splitChildren(t, fc, p)["s1"].Labels, "labels: all")
}

// TestPlanSplitLinksChildrenUnderTheParent: every sub-issue, the ones
// created from a sibling blocker included, is created with the parent as
// its tracker parent; parent: none links none.
func TestPlanSplitLinksChildrenUnderTheParent(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, fc.ins, 3)
	for i, in := range fc.ins {
		assert.Equal(t, "parent", in.ParentID, "sub-issue %d", i+1)
	}
	assert.True(t, fc.ins[2].BlockedBySource, "the dependent step is still created from its blocker")

	svc, fc = newSplitServiceWith(t, parent, nil)
	svc.cfg.Agent.PlanSplit.Parent = config.PlanSplitParentNone
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	for _, in := range fc.ins {
		assert.Empty(t, in.ParentID)
	}
}

// TestPlanSplitHoldsTheParentUntilItsChildrenAreDone: with the local
// tracker on disk, a split under parent_after_split: hold leaves the
// active parent where it is, blocked by each sub-issue, so the dispatch
// gate holds it; it is eligible again once every sub-issue is done.
func TestPlanSplitHoldsTheParentUntilItsChildrenAreDone(t *testing.T) {
	dir := t.TempDir()
	lt := local.New(local.Config{Dir: filepath.Join(dir, "issues"), Prefix: "ITX",
		ActiveStates: []string{"Todo", "In Progress"}, TerminalStates: []string{"Done"}})
	_, err := lt.CreateIssue(context.Background(), "", tracker.NewIssue{Title: "Fix retries", State: "Todo"})
	require.NoError(t, err)
	cfg := &config.Config{WorkflowPath: filepath.Join(dir, "WORKFLOW.md")}
	cfg.Tracker.ActiveStates = []string{"Todo", "In Progress"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Tracker.BacklogStates = []string{"Backlog"}
	cfg.Agent.MaxConcurrentAgents = 5
	svc := newPlanService(context.Background(), nil, cfg, lt, nil, cfg.WorkflowPath, "")
	_, err = svc.store.Update("ITX-1", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.Revision = issueplan.StatusDraft, 1
		p.Steps = []issueplan.Step{{ID: "s1", Title: "Lookup"}, {ID: "s2", Title: "Test", DependsOn: []string{"s1"}}}
		return nil
	})
	require.NoError(t, err)

	p, err := svc.SplitPlan(context.Background(), "ITX-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 2)

	state := orchestrator.NewState(cfg)
	parent, err := lt.FetchIssueByIdentifier(context.Background(), "ITX-1")
	require.NoError(t, err)
	assert.Equal(t, "Todo", parent.State, "held, not moved")
	assert.Len(t, parent.BlockedBy, 2, "each sub-issue blocks the parent")
	assert.True(t, strings.HasPrefix(orchestrator.IneligibleReason(*parent, state, cfg), orchestrator.IneligibleBlockedByPrefix),
		"the parent does not run while its sub-issues are open")
	detail, err := lt.FetchIssueDetail(context.Background(), "ITX-1")
	require.NoError(t, err)
	assert.Contains(t, detail.Comments[len(detail.Comments)-1].Body, "waits until they are done")

	require.NoError(t, lt.UpdateIssueState(context.Background(), p.Children[0].IssueID, "Done"))
	parent, _ = lt.FetchIssueByIdentifier(context.Background(), "ITX-1")
	assert.True(t, strings.HasPrefix(orchestrator.IneligibleReason(*parent, state, cfg), orchestrator.IneligibleBlockedByPrefix),
		"one sub-issue still open")
	require.NoError(t, lt.UpdateIssueState(context.Background(), p.Children[1].IssueID, "Done"))
	parent, _ = lt.FetchIssueByIdentifier(context.Background(), "ITX-1")
	assert.Empty(t, orchestrator.IneligibleReason(*parent, state, cfg), "every sub-issue done: the parent runs")
}

// TestPlanSplitChildWithAPlanLabelIsNotHeld: with the plan gate on and
// labels: all, the sub-issues carry the plan label but the split approves
// them, so the gate does not hold them, and the plan-required hook does
// not draft a plan for one (even when it asks before the approval lands).
func TestPlanSplitChildWithAPlanLabelIsNotHeld(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog", Labels: []string{"needs-plan"}}
	svc, fc := newSplitServiceWith(t, parent, nil)
	svc.cfg.Agent.PlanSplit.Labels = config.PlanSplitLabelsAll
	svc.cfg.Agent.PlanRequiredLabels = []string{"needs-plan"}
	svc.cfg.Agent.PlanAutoDraft = true
	svc.cfg.Polling.IntervalMs = 20
	svc.cfg.Agent.MaxConcurrentAgents = 0 // nothing is dispatched; the plan gate is checked first
	svc.cfg.Workspace.Root = t.TempDir()
	f := &planDraftFake{}
	svc.draft = f.draft
	svc.cfg.Agent.Command, svc.cfg.Agent.Backend = "claude", "claude" // a planner exists: only the sub-issue check stops a draft
	svc.checkout = func(context.Context, string) (issueplan.Checkout, func(), error) {
		return issueplan.Checkout{Dir: t.TempDir(), Grounded: true}, func() {}, nil
	}
	orch := orchestrator.New(svc.cfg, svc.tracker, nil, workspace.NewManager(svc.cfg))
	svc.orch = orch
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = orch.Run(ctx) }()
	defer func() { cancel(); <-done }()
	require.Eventually(t, func() bool { return orch.SetPlanApproval(ctx, false, "none") }, 5*time.Second, 10*time.Millisecond)

	p, err := svc.SplitPlan(ctx, "PAR-1", nil, true)
	require.NoError(t, err)
	children := splitChildren(t, fc, p)
	require.Len(t, children, 3)
	require.Eventually(t, func() bool {
		snap := orch.Snapshot()
		for _, c := range p.Children {
			if !snap.PlanApprovals[c.Identifier] {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond)
	snap := orch.Snapshot()
	for step, child := range children {
		assert.Contains(t, child.Labels, "needs-plan", "step %s carries the plan label", step)
		assert.NotEqual(t, orchestrator.IneligiblePlanRequired, orchestrator.IneligibleReason(*child, snap, svc.cfg), "step %s", step)
	}

	svc.planRequired(*children["s1"])
	svc.wg.Wait()
	_, exists, err := svc.store.Load(children["s1"].Identifier)
	require.NoError(t, err)
	assert.False(t, exists, "no plan is drafted for a sub-issue")
	f.mu.Lock()
	assert.Empty(t, f.calls)
	f.mu.Unlock()
}

// TestPlanSplitOffSettingsReproduceTheOldSplit: labels none, assignee
// none and parent_after_split run, and nothing else, send the create call
// the split sent before #388 (title, body, state, blocked_by_source; an
// unset parent follows run and links nothing) and move the active parent
// to the backlog, holding it by nothing. Titles and bodies are checked
// against issueplan.SplitPlan, not read back from the call.
func TestPlanSplitOffSettingsReproduceTheOldSplit(t *testing.T) {
	filter := issuefilter.Filter{{LabelsAny: []string{"agent"}}}
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Todo",
		Labels: []string{"agent"}, Assignees: []string{"user-me"}}
	svc, fc := newSplitServiceWith(t, parent, filter)
	svc.cfg.Agent.PlanSplit = config.PlanSplitConfig{Labels: "none", Assignee: "none", ParentAfterSplit: "run"}
	draft, _, err := svc.store.Load("PAR-1")
	require.NoError(t, err)
	subs := issueplan.SplitPlan(draft, "Fix retries")
	require.Len(t, subs, 3)

	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, fc.ins, 3)
	for i, in := range fc.ins {
		want := tracker.NewIssue{Title: subs[i].Title, Body: subs[i].Body, State: "Todo", BlockedBySource: i == 2}
		assert.Equal(t, want, in, "sub-issue %d", i+1)
	}
	assert.Equal(t, []string{"Lookup", "Write key", "Test"}, []string{fc.ins[0].Title, fc.ins[1].Title, fc.ins[2].Title})
	assert.Contains(t, fc.ins[2].Body, "Step 3 of 3 of PAR-1 (Fix retries)")
	got, _ := fc.FetchIssueByIdentifier(context.Background(), "PAR-1")
	assert.Equal(t, "Backlog", got.State, "run: the parent moves to the backlog")
	assert.Empty(t, got.BlockedBy, "and nothing holds it")
}

// partialCreator creates the issue without its blocks write on calls in
// partial (1-based) and says so with a FollowUpError, as an adapter does
// when the parent's hold fails; linkFails fails LinkIssue too.
type partialCreator struct {
	*failingCreator
	partial   map[int]bool
	linkFails bool
	links     int
}

func (p *partialCreator) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	blocks := in.BlocksID
	if p.partial[p.calls+1] {
		in.BlocksID = ""
	}
	iss, err := p.failingCreator.CreateIssue(ctx, source, in)
	if err == nil && p.partial[p.calls] && blocks != "" {
		return iss, &tracker.FollowUpError{Identifier: iss.Identifier, Failed: []string{tracker.FollowUpBlocks}, Err: errors.New("hold write failed")}
	}
	return iss, err
}

func (p *partialCreator) LinkIssue(ctx context.Context, issueID, source string, in tracker.NewIssue, parts []string) error {
	p.links++
	if p.linkFails {
		return &tracker.FollowUpError{Identifier: issueID, Failed: parts, Err: errors.New("still down")}
	}
	return p.MemoryTracker.LinkIssue(ctx, issueID, source, in, parts)
}

func lastComment(t *testing.T, tr tracker.Tracker, id string) string {
	t.Helper()
	d, err := tr.FetchIssueDetail(context.Background(), id)
	require.NoError(t, err)
	if len(d.Comments) == 0 {
		return ""
	}
	return d.Comments[len(d.Comments)-1].Body
}

// startHoldOrch runs an orchestrator for svc (nothing dispatched: no
// slots) seeded from svc's plan files, as the daemon is at start, and
// makes it svc's; reasonOf is an issue's ineligible reason with slots free.
func startHoldOrch(t *testing.T, svc *planService) (orch *orchestrator.Orchestrator, reasonOf func(domain.Issue) string) {
	t.Helper()
	cfg := *svc.cfg
	cfg.Agent.MaxConcurrentAgents = 0
	cfg.Polling.IntervalMs = 20
	cfg.Workspace.Root = t.TempDir()
	orch = orchestrator.New(&cfg, svc.tracker, nil, workspace.NewManager(&cfg))
	seedSplitHolds(orch, svc.store)
	svc.orch = orch
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = orch.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	// Run has started (a non-empty identifier goes through the loop's
	// channel) and has published a snapshot of its state.
	require.Eventually(t, func() bool { return orch.SetSplitHold(ctx, "PROBE-0", false) }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return orch.Snapshot().ActiveStates != nil }, 5*time.Second, 10*time.Millisecond)
	holdBarrier(t, orch)
	return orch, func(is domain.Issue) string {
		snap := orch.Snapshot()
		snap.MaxConcurrentAgents = 5
		return orchestrator.IneligibleReason(is, snap, svc.cfg)
	}
}

var barrierSeq atomic.Int64

// holdBarrier returns once the loop has applied every split-hold event
// sent before it: it sends a hold for a fresh identifier and its release
// and waits for the snapshot to show both, in order.
func holdBarrier(t *testing.T, orch *orchestrator.Orchestrator) {
	t.Helper()
	id := fmt.Sprintf("BARRIER-%d", barrierSeq.Add(1))
	require.True(t, orch.SetSplitHold(context.Background(), id, true))
	require.Eventually(t, func() bool { return orch.Snapshot().SplitHolds[id] }, 5*time.Second, 2*time.Millisecond)
	require.True(t, orch.SetSplitHold(context.Background(), id, false))
	require.Eventually(t, func() bool { return !orch.Snapshot().SplitHolds[id] }, 5*time.Second, 2*time.Millisecond)
}

// eventuallyReason waits until the parent's ineligible reason satisfies ok.
func eventuallyReason(t *testing.T, tr tracker.Tracker, reasonOf func(domain.Issue) string, identifier string, ok func(string) bool, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		is, err := tr.FetchIssueByIdentifier(context.Background(), identifier)
		return err == nil && ok(reasonOf(*is))
	}, 5*time.Second, 10*time.Millisecond, msg)
}

func isReason(want string) func(string) bool { return func(r string) bool { return r == want } }

func blockedReason(r string) bool {
	return strings.HasPrefix(r, orchestrator.IneligibleBlockedByPrefix)
}

// TestPlanSplitRetriesAFailedHoldWrite: a sub-issue (the last, so nothing
// created after it releases anything) whose hold on the parent failed is
// kept with the write pending and the error; the split
// does not say it is done, nor comment that the parent waits. Splitting
// again redoes the write (not the sub-issue) and fails again while it
// does; once it lands the parent is blocked by every sub-issue, Error is
// cleared and the comment is posted.
func TestPlanSplitRetriesAFailedHoldWrite(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Todo"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	pc := &partialCreator{failingCreator: fc, partial: map[int]bool{3: true}}
	svc.tracker = pc
	_, reasonOf := startHoldOrch(t, svc)
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete)
	require.Len(t, p.Children, 3, "the half-made last sub-issue is kept")
	assert.Equal(t, []string{tracker.FollowUpBlocks}, p.Children[2].Pending)
	assert.Contains(t, p.Error, "hold write failed")
	assert.NotContains(t, lastComment(t, fc, "parent"), "waits")
	eventuallyReason(t, fc, reasonOf, "PAR-1", isReason(orchestrator.IneligibleSplitHoldPending),
		"the parent is held while a hold write is owed")
	assert.Equal(t, []string{"PAR-1"}, splitHoldSeed(svc.store), "a restart seeds the hold from the plan file")

	pc.linkFails = true
	p, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete, "a write that still fails keeps the split open")
	assert.Equal(t, []string{tracker.FollowUpBlocks}, p.Children[2].Pending)
	assert.NotEmpty(t, p.Error)
	assert.Len(t, p.Children, 3)

	pc.linkFails = false
	p, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 3)
	assert.False(t, issueplan.ChildrenPending(p))
	assert.Empty(t, p.Error)
	assert.Equal(t, 3, fc.calls, "no sub-issue was created twice")
	assert.Equal(t, 2, pc.links)
	got, _ := fc.FetchIssueByIdentifier(context.Background(), "PAR-1")
	var blockers []string
	for _, b := range got.BlockedBy {
		blockers = append(blockers, *b.ID)
	}
	var ids []string
	for _, c := range p.Children {
		ids = append(ids, c.IssueID)
	}
	assert.ElementsMatch(t, ids, blockers, "every sub-issue holds the parent")
	assert.Contains(t, lastComment(t, fc, "parent"), "waits until they are done")
	eventuallyReason(t, fc, reasonOf, "PAR-1", blockedReason, "the split hold is released: the tracker blockers hold it now")
	assert.Empty(t, splitHoldSeed(svc.store))
}

// localPartial is the local tracker failing a create's blocks write on
// call failAt, as when the parent's file is briefly unwritable.
type localPartial struct {
	*local.Tracker
	calls, failAt int
}

func (l *localPartial) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	l.calls++
	if l.calls != l.failAt || in.BlocksID == "" {
		return l.Tracker.CreateIssue(ctx, source, in)
	}
	in.BlocksID = ""
	iss, err := l.Tracker.CreateIssue(ctx, source, in)
	if err != nil {
		return iss, err
	}
	return iss, &tracker.FollowUpError{Identifier: iss.Identifier, Failed: []string{tracker.FollowUpBlocks}, Err: errors.New("blocked_by write failed")}
}

// TestPlanSplitRetriesAFailedHoldWriteLocal: on disk, the parent missing
// one sub-issue's blocker gets it on the retry and then stays held until
// every sub-issue is done.
func TestPlanSplitRetriesAFailedHoldWriteLocal(t *testing.T) {
	dir := t.TempDir()
	lt := local.New(local.Config{Dir: filepath.Join(dir, "issues"), Prefix: "ITX",
		ActiveStates: []string{"Todo", "In Progress"}, TerminalStates: []string{"Done"}})
	_, err := lt.CreateIssue(context.Background(), "", tracker.NewIssue{Title: "Fix retries", State: "Todo"})
	require.NoError(t, err)
	tr := &localPartial{Tracker: lt, failAt: 1}
	cfg := &config.Config{WorkflowPath: filepath.Join(dir, "WORKFLOW.md")}
	cfg.Tracker.ActiveStates = []string{"Todo", "In Progress"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Agent.MaxConcurrentAgents = 5
	svc := newPlanService(context.Background(), nil, cfg, tr, nil, cfg.WorkflowPath, "")
	_, err = svc.store.Update("ITX-1", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.Revision = issueplan.StatusDraft, 1
		p.Steps = []issueplan.Step{{ID: "s1", Title: "Lookup"}, {ID: "s2", Title: "Test"}}
		return nil
	})
	require.NoError(t, err)

	_, reasonOf := startHoldOrch(t, svc)
	_, err = svc.SplitPlan(context.Background(), "ITX-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete)
	parent, _ := lt.FetchIssueByIdentifier(context.Background(), "ITX-1")
	assert.Empty(t, parent.BlockedBy, "the one sub-issue made does not block the parent in the tracker")
	eventuallyReason(t, lt, reasonOf, "ITX-1", isReason(orchestrator.IneligibleSplitHoldPending),
		"yet the parent is held: its plan owes a hold write")

	// A restart: a new orchestrator seeded from the plan files holds it
	// from its first tick, before any split event.
	restarted, restartedReason := startHoldOrch(t, svc) // waits for its first snapshot
	assert.True(t, restarted.Snapshot().SplitHolds["ITX-1"], "seeded from disk")
	assert.Equal(t, orchestrator.IneligibleSplitHoldPending, restartedReason(*parent))

	p, err := svc.SplitPlan(context.Background(), "ITX-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 2)
	parent, _ = lt.FetchIssueByIdentifier(context.Background(), "ITX-1")
	assert.Len(t, parent.BlockedBy, 2, "the retried write landed")
	eventuallyReason(t, lt, restartedReason, "ITX-1", blockedReason, "released to the tracker blockers")
	require.NoError(t, lt.UpdateIssueState(context.Background(), p.Children[1].IssueID, "Done"))
	eventuallyReason(t, lt, restartedReason, "ITX-1", blockedReason, "the sub-issue whose write was retried still holds the parent")
	require.NoError(t, lt.UpdateIssueState(context.Background(), p.Children[0].IssueID, "Done"))
	eventuallyReason(t, lt, restartedReason, "ITX-1", isReason(""), "every sub-issue done: the parent runs")
}

// TestPlanRequiredHookFailsClosedOnAnUnreadablePlan: a plan file that does
// not parse might be the split that made the issue, so the hook drafts
// nothing for it.
func TestPlanRequiredHookFailsClosedOnAnUnreadablePlan(t *testing.T) {
	f := &planDraftFake{}
	svc, _ := newTestPlanService(t, f)
	svc.cfg.Agent.PlanAutoDraft = true
	require.NoError(t, os.MkdirAll(svc.store.Dir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(svc.store.Dir(), "PAR-9.json"), []byte("{not json"), 0o600))
	assert.True(t, svc.isSplitChild("ENG-1"))
	svc.planRequired(domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "Fix retries", State: "Todo"})
	svc.wg.Wait()
	_, exists, err := svc.store.Load("ENG-1")
	require.NoError(t, err)
	assert.False(t, exists)
	f.mu.Lock()
	assert.Empty(t, f.calls)
	f.mu.Unlock()

	require.NoError(t, os.Remove(filepath.Join(svc.store.Dir(), "PAR-9.json")))
	assert.False(t, svc.isSplitChild("ENG-1"), "readable plans, no split: not a sub-issue")
}

// TestSplitFilterGaps: doctor warns when the dispatch filter needs labels
// or an assignee that agent.plan_split would not copy, and only then.
func TestSplitFilterGaps(t *testing.T) {
	both := issuefilter.Filter{{LabelsAll: []string{"agent"}}, {Assignee: "me"}}
	off := config.PlanSplitConfig{Labels: "none", Assignee: "none"}
	assert.Equal(t, []string{"labels", "assignee"}, splitFilterGaps(both, off))
	assert.Empty(t, splitFilterGaps(both, config.PlanSplitConfig{}), "the defaults copy both")
	assert.Empty(t, splitFilterGaps(issuefilter.Filter{{Projects: []string{"eng"}, LabelsNone: []string{"x"}}}, off),
		"a filter on neither needs neither")
	assert.Empty(t, splitFilterGaps(both, config.PlanSplitConfig{Labels: "all"}))

	var b strings.Builder
	renderPlanSplitGaps(&b, []string{"labels", "assignee"})
	assert.Contains(t, b.String(), "WARNING: the tracker filter needs labels, but agent.plan_split.labels is none")
	assert.Contains(t, b.String(), "WARNING: the tracker filter needs an assignee, but agent.plan_split.assignee is none")
}

// TestDoctorWarnsWhenASplitWouldNotMatchTheFilter: `itervox doctor` on a
// workflow whose scope needs a label and an assignee warns once per part
// agent.plan_split would not copy, and says nothing under the defaults.
func TestDoctorWarnsWhenASplitWouldNotMatchTheFilter(t *testing.T) {
	write := func(planSplit string) string {
		dir := t.TempDir()
		wf := filepath.Join(dir, "WORKFLOW.md")
		require.NoError(t, os.WriteFile(wf, []byte(`---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: test-token
  endpoint: http://127.0.0.1:1/graphql
  project_slug: eng
  labels: [agent]
  assignee: me
  active_states: ["Todo"]
  terminal_states: ["Done"]
`+planSplit+`---

Prompt.
`), 0o644))
		return wf
	}
	report, _ := collectDoctorReport(write("agent:\n  plan_split:\n    labels: none\n    assignee: none\n"))
	assert.Equal(t, []string{"labels", "assignee"}, report.PlanSplitGaps)
	out := renderDoctorReport(report)
	assert.Contains(t, out, "WARNING: the tracker filter needs labels, but agent.plan_split.labels is none")
	assert.Contains(t, out, "WARNING: the tracker filter needs an assignee, but agent.plan_split.assignee is none")

	report, _ = collectDoctorReport(write(""))
	assert.Empty(t, report.PlanSplitGaps)
	assert.NotContains(t, renderDoctorReport(report), "agent.plan_split")
}

// TestPlanRequiredHookWaitsForASplitInProgress: the plan gate can ask for a
// plan for a new sub-issue before its split has recorded it; the hook
// waits for the split, then sees a sub-issue and drafts nothing.
func TestPlanRequiredHookWaitsForASplitInProgress(t *testing.T) {
	f := &planDraftFake{}
	svc, _ := newTestPlanService(t, f)
	svc.cfg.Agent.PlanAutoDraft = true

	svc.splitsMu.RLock() // a split in progress
	svc.planRequired(domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "Fix retries", State: "Todo"})
	time.Sleep(100 * time.Millisecond) // time for an unwaiting hook to start the draft
	_, err := svc.store.Update("PAR-9", func(p *issueplan.Plan, _ bool) error {
		p.Status = issueplan.StatusSplit
		p.Steps = []issueplan.Step{{ID: "s1", Title: "One"}}
		p.Children = []issueplan.Child{{StepID: "s1", IssueID: "id-1", Identifier: "ENG-1"}}
		return nil
	})
	require.NoError(t, err)
	svc.splitsMu.RUnlock()
	svc.wg.Wait()

	_, exists, err := svc.store.Load("ENG-1")
	require.NoError(t, err)
	assert.False(t, exists, "no plan for the sub-issue")
	f.mu.Lock()
	assert.Empty(t, f.calls)
	f.mu.Unlock()
}

// hookCreator runs before on each CreateIssue call (1-based) and fails
// the blocks write of call failAt, like partialCreator.
type hookCreator struct {
	*partialCreator
	before func(call int)
}

func (h *hookCreator) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	if h.before != nil {
		h.before(h.calls + 1)
	}
	return h.partialCreator.CreateIssue(ctx, source, in)
}

// TestPlanSplitHoldsTheParentFromTheStart: under hold the parent is held
// before the first tracker write, so a dispatch check during any create,
// the one whose hold write then fails included, sees it held; a split that
// ends owing nothing releases it, and one that ends owing a hold write
// does not.
func TestPlanSplitHoldsTheParentFromTheStart(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Todo"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	pc := &partialCreator{failingCreator: fc, partial: map[int]bool{1: true}}
	hc := &hookCreator{partialCreator: pc}
	svc.tracker = hc
	orch, reasonOf := startHoldOrch(t, svc)
	var seen []string
	hc.before = func(call int) {
		holdBarrier(t, orch) // every hold decision sent so far is applied
		assert.True(t, orch.Snapshot().SplitHolds["PAR-1"], "create %d: the parent is held", call)
		seen = append(seen, reasonOf(parent))
	}
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete)
	assert.Equal(t, []string{orchestrator.IneligibleSplitHoldPending}, seen, "held during the create whose hold write fails")
	holdBarrier(t, orch)
	assert.True(t, orch.Snapshot().SplitHolds["PAR-1"], "ended owing a hold write: still held")

	seen = nil
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 3)
	assert.Equal(t, []string{orchestrator.IneligibleSplitHoldPending, orchestrator.IneligibleSplitHoldPending}, seen,
		"held during the creates of the continued split, after the owed write landed too")
	holdBarrier(t, orch)
	assert.False(t, orch.Snapshot().SplitHolds["PAR-1"], "nothing owed: released")
}

// errHoldDown is the tracker cause TestFinishChildKeepsTheTrackerCause
// looks for.
var errHoldDown = errors.New("hold write down")

// TestFinishChildKeepsTheTrackerCause: when redoing an owed write fails and
// the plan store cannot be written either, the split's error still carries
// the tracker's cause.
func TestFinishChildKeepsTheTrackerCause(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	pc := &partialCreator{failingCreator: fc, partial: map[int]bool{1: true}}
	lc := &linkHook{partialCreator: pc}
	svc.tracker = lc
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete)

	dir := svc.store.Dir()
	lc.onLink = func() error {
		require.NoError(t, os.Chmod(dir, 0o500)) // the plan store can no longer be written
		return &tracker.FollowUpError{Identifier: "x", Failed: []string{tracker.FollowUpBlocks}, Err: errHoldDown}
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.Error(t, err)
	assert.ErrorIs(t, err, errHoldDown, "the tracker cause survives the store failure")
}

// linkHook replaces LinkIssue with onLink.
type linkHook struct {
	*partialCreator
	onLink func() error
}

func (l *linkHook) LinkIssue(ctx context.Context, issueID, source string, in tracker.NewIssue, parts []string) error {
	if l.onLink != nil {
		return l.onLink()
	}
	return l.partialCreator.LinkIssue(ctx, issueID, source, in, parts)
}

// blockingCreator blocks the create of call blockAt until release closes,
// after closing reached.
type blockingCreator struct {
	*failingCreator
	blockAt          int
	reached, release chan struct{}
}

func (b *blockingCreator) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	if b.calls+1 == b.blockAt {
		close(b.reached)
		<-b.release
	}
	return b.failingCreator.CreateIssue(ctx, source, in)
}

// TestSplitHoldDecisionsCannotArriveOutOfOrder: a DiscardPlan during a
// split decides "held" (the split is running) while the split then ends
// and decides "released". Decision and send happen under one lock, so the
// discard's held cannot land after the split's release: the parent of a
// discarded plan ends unheld. The hook stalls the discard between its
// decision and its send, the moment the old code raced in.
func TestSplitHoldDecisionsCannotArriveOutOfOrder(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	bc := &blockingCreator{failingCreator: fc, blockAt: 3, reached: make(chan struct{}), release: make(chan struct{})}
	svc.tracker = bc
	orch, _ := startHoldOrch(t, svc)

	splitDone := make(chan struct{})
	go func() {
		defer close(splitDone)
		_, _ = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	}()
	<-bc.reached // the split is running, inside its last create

	var first atomic.Bool // not sync.Once: a second caller must not wait on the first
	svc.holdDecided = func(id string, held bool) {
		if id != "PAR-1" || !held || !first.CompareAndSwap(false, true) {
			return
		}
		// The discard's decision: held, the split is running.
		close(bc.release)
		select { // give the split time to end (and, unserialised, to release)
		case <-splitDone:
		case <-time.After(300 * time.Millisecond):
		}
	}
	require.NoError(t, svc.DiscardPlan("PAR-1"))
	<-splitDone
	svc.holdDecided = nil
	holdBarrier(t, orch)
	_, exists, err := svc.store.Load("PAR-1")
	require.NoError(t, err)
	if exists { // the ending split re-saves its record; it owes no hold write
		p, _, _ := svc.store.Load("PAR-1")
		require.False(t, issueplan.HoldPending(p))
	}
	assert.False(t, orch.Snapshot().SplitHolds["PAR-1"], "the last decision sent is the newest: released")
}

// TestSplitHoldSurvivesAFailedPlanWrite: a sub-issue whose hold write failed
// could not be recorded because the plan store write failed too; the plan
// file cannot say a hold is owed, yet the parent stays held after the split
// ends, and the error carries both causes. A later split that finishes
// owing nothing releases it.
func TestSplitHoldSurvivesAFailedPlanWrite(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	pc := &partialCreator{failingCreator: fc, partial: map[int]bool{1: true}}
	hc := &hookCreator{partialCreator: pc}
	svc.tracker = hc
	orch, _ := startHoldOrch(t, svc)
	dir := svc.store.Dir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	hc.before = func(call int) {
		if call == 1 {
			require.NoError(t, os.Chmod(dir, 0o500)) // the child's record cannot be written
		}
	}
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.Error(t, err)
	var fe *tracker.FollowUpError
	assert.ErrorAs(t, err, &fe, "the tracker cause is kept beside the store error")
	p, _, err2 := svc.store.Load("PAR-1")
	require.NoError(t, err2)
	assert.False(t, issueplan.HoldPending(p), "the plan file does not record the owed write")
	holdBarrier(t, orch)
	assert.True(t, orch.Snapshot().SplitHolds["PAR-1"], "yet the parent stays held")

	require.NoError(t, os.Chmod(dir, 0o700))
	hc.before = nil
	pc.partial = nil
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	holdBarrier(t, orch)
	assert.False(t, orch.Snapshot().SplitHolds["PAR-1"], "a split that finished owing nothing releases it")
}

// TestSplitRefusedWhenTheHoldCannotBeRecorded: under hold, a split asked
// for before the orchestrator runs (the dashboard serves before Run) is
// refused before any tracker write; under run it goes ahead.
func TestSplitRefusedWhenTheHoldCannotBeRecorded(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	svc.cfg.Workspace.Root = t.TempDir()
	svc.orch = orchestrator.New(svc.cfg, svc.tracker, nil, workspace.NewManager(svc.cfg)) // not running
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, errSplitHoldUnavailable)
	assert.Zero(t, fc.calls, "no tracker write")
	p, _, _ := svc.store.Load("PAR-1")
	assert.Equal(t, issueplan.StatusDraft, p.Status, "the plan is untouched")

	svc.cfg.Agent.PlanSplit.ParentAfterSplit = config.PlanSplitParentRun
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err, "nothing to hold under run")
}

// TestRefreshSplitHoldFailsClosedOnAnUnreadablePlan: a parent whose plan
// file cannot be read is held; a readable plan owing nothing releases it.
func TestRefreshSplitHoldFailsClosedOnAnUnreadablePlan(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, _ := newSplitServiceWith(t, parent, nil)
	orch, _ := startHoldOrch(t, svc)
	path := filepath.Join(svc.store.Dir(), "PAR-1.json")
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	require.True(t, svc.refreshSplitHold("PAR-1"))
	holdBarrier(t, orch)
	assert.True(t, orch.Snapshot().SplitHolds["PAR-1"])

	require.NoError(t, os.WriteFile(path, good, 0o600))
	require.True(t, svc.refreshSplitHold("PAR-1"))
	holdBarrier(t, orch)
	assert.False(t, orch.Snapshot().SplitHolds["PAR-1"])
}

// TestDiscardReleasesAFailedWriteHold: discarding the plan drops a hold
// kept for a plan write that failed; the operator dropped the split.
func TestDiscardReleasesAFailedWriteHold(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, _ := newSplitServiceWith(t, parent, nil)
	orch, _ := startHoldOrch(t, svc)
	svc.setHoldWriteFailed("PAR-1", true)
	require.True(t, svc.refreshSplitHold("PAR-1"))
	holdBarrier(t, orch)
	require.True(t, orch.Snapshot().SplitHolds["PAR-1"])
	require.NoError(t, svc.DiscardPlan("PAR-1"))
	holdBarrier(t, orch)
	assert.False(t, orch.Snapshot().SplitHolds["PAR-1"])
}
