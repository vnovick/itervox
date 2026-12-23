package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
// none and parent_after_split run send the create call the split sent
// before #388 (title, body, state, blocked_by_source and the parent link
// the default still adds; with parent none too, nothing else) and move the
// active parent to the backlog, holding it by nothing.
func TestPlanSplitOffSettingsReproduceTheOldSplit(t *testing.T) {
	filter := issuefilter.Filter{{LabelsAny: []string{"agent"}}}
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Todo",
		Labels: []string{"agent"}, Assignees: []string{"user-me"}}
	for _, link := range []bool{true, false} {
		svc, fc := newSplitServiceWith(t, parent, filter)
		svc.cfg.Agent.PlanSplit = config.PlanSplitConfig{Labels: "none", Assignee: "none", ParentAfterSplit: "run"}
		if !link {
			svc.cfg.Agent.PlanSplit.Parent = config.PlanSplitParentNone
		}
		_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
		require.NoError(t, err)
		require.Len(t, fc.ins, 3)
		for i, in := range fc.ins {
			want := tracker.NewIssue{Title: in.Title, Body: in.Body, State: "Todo", BlockedBySource: i == 2}
			if link {
				want.ParentID = "parent"
			}
			assert.Equal(t, want, in, "sub-issue %d", i+1)
		}
		got, _ := fc.FetchIssueByIdentifier(context.Background(), "PAR-1")
		assert.Equal(t, "Backlog", got.State, "run: the parent moves to the backlog")
		assert.Empty(t, got.BlockedBy, "and nothing holds it")
	}
}

// partialCreator creates the issue but fails its follow-up write on call
// failAt, as an adapter does when a blocker or the parent link fails.
type partialCreator struct {
	*failingCreator
	partialAt int
}

func (p *partialCreator) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	iss, err := p.failingCreator.CreateIssue(ctx, source, in)
	if err == nil && p.calls == p.partialAt {
		return iss, errors.New(iss.Identifier + " was created but its parent link failed")
	}
	return iss, err
}

// TestPlanSplitKeepsASubIssueWhoseFollowUpWriteFailed: a sub-issue that
// exists but whose link or blocker failed is recorded with the error, so
// continuing the split does not create it a second time.
func TestPlanSplitKeepsASubIssueWhoseFollowUpWriteFailed(t *testing.T) {
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: "Backlog"}
	svc, fc := newSplitServiceWith(t, parent, nil)
	pc := &partialCreator{failingCreator: fc, partialAt: 2}
	svc.tracker = pc
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.ErrorIs(t, err, issueplan.ErrSplitIncomplete)
	require.Len(t, p.Children, 2, "the half-made sub-issue is kept")
	assert.Contains(t, p.Error, "was created but its parent link failed")

	pc.partialAt = 0
	p, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	require.Len(t, p.Children, 3)
	assert.Equal(t, 3, fc.calls, "no sub-issue was created twice")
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
