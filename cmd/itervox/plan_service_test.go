package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

type planDraftFake struct {
	mu      sync.Mutex
	calls   []issueplan.DraftInput
	release chan struct{}
	err     error
}

func (f *planDraftFake) draft(ctx context.Context, in issueplan.DraftInput) (issueplan.Content, issueplan.Tokens, error) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	f.mu.Unlock()
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return issueplan.Content{}, issueplan.Tokens{}, ctx.Err()
		}
	}
	if f.err != nil {
		return issueplan.Content{}, issueplan.Tokens{}, f.err
	}
	return issueplan.Content{Summary: "Do it.", Steps: []issueplan.Step{{ID: "s1", Title: "Add lookup", Files: []string{"a.go"}}}},
		issueplan.Tokens{Input: 7, Output: 3}, nil
}

func newTestPlanService(t *testing.T, f *planDraftFake) (*planService, string) {
	t.Helper()
	dir := t.TempDir()
	desc := "Body"
	issue := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "Fix retries", State: "Todo", Description: &desc,
		Labels: []string{"bug"}, Comments: []domain.Comment{{Body: "please hurry"}}}
	cfg := &config.Config{WorkflowPath: filepath.Join(dir, "WORKFLOW.md")}
	cfg.Agent.Command = "claude"
	cfg.Agent.Backend = "claude"
	svc := newPlanService(context.Background(), nil, cfg, tracker.NewMemoryTracker([]domain.Issue{issue}, []string{"Todo"}, []string{"Done"}),
		nil, cfg.WorkflowPath, "")
	svc.draft = f.draft
	svc.checkout = func(context.Context, string) (issueplan.Checkout, func(), error) {
		return issueplan.Checkout{Dir: dir, BaseCommit: "abc", Grounded: true}, func() {}, nil
	}
	return svc, dir
}

func TestPlanServiceDraftsAndSaves(t *testing.T) {
	f := &planDraftFake{}
	svc, dir := newTestPlanService(t, f)
	p, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{Note: "keep it small"})
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusDrafting, p.Status)
	assert.Equal(t, 1, p.Revision)
	assert.Equal(t, "agent.command", p.DraftedBy)
	svc.wg.Wait()

	got, ok, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, issueplan.StatusDraft, got.Status)
	assert.Equal(t, "Do it.", got.Summary)
	assert.Equal(t, "abc", got.BaseCommit)
	assert.True(t, got.Grounded)
	assert.Equal(t, &issueplan.Tokens{Input: 7, Output: 3}, got.Tokens)
	assert.Equal(t, "keep it small", got.Note)
	assert.FileExists(t, filepath.Join(dir, ".itervox", "plans", "ENG-1.json"))

	require.Len(t, f.calls, 1)
	req := f.calls[0].Request
	assert.Equal(t, "Fix retries", req.Title)
	assert.Equal(t, "Body", req.Description)
	assert.Equal(t, []string{"please hurry"}, req.Comments)
	assert.True(t, req.Grounded)
	assert.Equal(t, "claude", f.calls[0].Profile.Command)

	p, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	assert.Equal(t, 2, p.Revision, "a redraft is the next revision")
	svc.wg.Wait()
}

func TestPlanServiceOneDraftAtATimeAndDiscardCancels(t *testing.T) {
	f := &planDraftFake{release: make(chan struct{})}
	svc, _ := newTestPlanService(t, f)
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	_, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	assert.ErrorIs(t, err, issueplan.ErrDrafting)

	p, ok, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, issueplan.StatusDrafting, p.Status, "a running draft is not reported as interrupted")

	require.NoError(t, svc.DiscardPlan("ENG-1"))
	svc.wg.Wait()
	_, ok, err = svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.False(t, ok, "the cancelled draft does not bring the plan back")
}

func TestPlanServiceFailureAndInterruptedDraft(t *testing.T) {
	f := &planDraftFake{err: errors.New("planner said no")}
	svc, _ := newTestPlanService(t, f)
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	p, _, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusFailed, p.Status)
	assert.Contains(t, p.Error, "planner said no")

	// A plan left drafting by an earlier process.
	_, err = svc.store.Update("ENG-2", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.Revision = issueplan.StatusDrafting, 1
		return nil
	})
	require.NoError(t, err)
	p, ok, err := svc.Plan("ENG-2")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, issueplan.StatusFailed, p.Status)
	assert.Contains(t, p.Error, "interrupted")
}

func TestPlanServiceApproveAndRevert(t *testing.T) {
	svc, _ := newTestPlanService(t, &planDraftFake{})
	_, err := svc.ApprovePlan("ENG-1", nil)
	assert.ErrorIs(t, err, issueplan.ErrNoPlan)

	_, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	p, err := svc.ApprovePlan("ENG-1", map[string]string{"nope": "x"})
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusApproved, p.Status)
	require.NotNil(t, p.ApprovedAt)
	assert.Nil(t, p.Answers, "answers to unknown questions are dropped")
	_, err = svc.ApprovePlan("ENG-1", nil)
	assert.ErrorIs(t, err, issueplan.ErrNotDraft)

	require.NoError(t, svc.RevertApproval("ENG-1", p.Revision))
	p, _, _ = svc.Plan("ENG-1")
	assert.Equal(t, issueplan.StatusDraft, p.Status)
	assert.Nil(t, p.ApprovedAt)
	require.NoError(t, svc.RevertApproval("ENG-1", 99), "another revision: nothing to give back")
}

func TestPlanServiceRefusals(t *testing.T) {
	svc, _ := newTestPlanService(t, &planDraftFake{})
	_, err := svc.StartPlan(context.Background(), "ENG-404", server.PlanDraftRequest{})
	assert.ErrorIs(t, err, issueplan.ErrIssueNotFound)
	_, err = svc.StartPlan(context.Background(), "../x", server.PlanDraftRequest{})
	assert.ErrorIs(t, err, issueplan.ErrInvalidIdentifier)

	svc.cfg.Agent.PlannerProfile = "missing"
	_, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	assert.ErrorIs(t, err, issueplan.ErrNoPlanner)

	svc.cfg.Agent.PlannerProfile = "planner"
	svc.cfg.Agent.Profiles = map[string]config.AgentProfile{"planner": {Command: "codex", Backend: "codex"}}
	pl, err := svc.resolvePlanner()
	require.NoError(t, err)
	assert.Equal(t, "profile:planner", pl.draftedBy())

	svc.cfg.Agent.PlannerProfile = ""
	svc.cfg.Agent.Command = ""
	_, err = svc.resolvePlanner()
	assert.ErrorIs(t, err, issueplan.ErrNoPlanner)
}

func TestPlanServiceCancelledWhenDaemonContextEnds(t *testing.T) {
	f := &planDraftFake{release: make(chan struct{})}
	svc, _ := newTestPlanService(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	svc.ctx = ctx
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	cancel()
	done := make(chan struct{})
	go func() { svc.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the draft did not stop with the daemon")
	}
	p, _, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusFailed, p.Status)
	assert.Contains(t, p.Error, "cancelled")
}

// TestPlanServiceCloseStopsDrafts: Close cancels a draft in progress and
// waits for it; the plan records the cancellation.
func TestPlanServiceCloseStopsDrafts(t *testing.T) {
	f := &planDraftFake{release: make(chan struct{})}
	svc, _ := newTestPlanService(t, f)
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.Close()
	assert.False(t, svc.running("ENG-1"), "Close returns once the draft has stopped")
	p, _, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusFailed, p.Status)
}

// failingCreator fails CreateIssue on call failAt (1-based); 0 never.
type failingCreator struct {
	*tracker.MemoryTracker
	calls, failAt int
	ins           []tracker.NewIssue // what each call asked for
}

func (f *failingCreator) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	f.calls++
	f.ins = append(f.ins, in)
	if f.calls == f.failAt {
		return nil, errors.New("tracker down")
	}
	return f.MemoryTracker.CreateIssue(ctx, source, in)
}

func newSplitService(t *testing.T, parentState string, backlog []string) (*planService, *failingCreator) {
	t.Helper()
	dir := t.TempDir()
	parent := domain.Issue{ID: "parent", Identifier: "PAR-1", Title: "Fix retries", State: parentState}
	mt := tracker.NewMemoryTracker([]domain.Issue{parent}, []string{"Todo", "In Progress"}, []string{"Done"})
	fc := &failingCreator{MemoryTracker: mt}
	cfg := &config.Config{WorkflowPath: filepath.Join(dir, "WORKFLOW.md")}
	cfg.Tracker.ActiveStates = []string{"Todo", "In Progress"}
	cfg.Tracker.BacklogStates = backlog
	svc := newPlanService(context.Background(), nil, cfg, fc, nil, cfg.WorkflowPath, "")
	_, err := svc.store.Update("PAR-1", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.Revision, p.Summary = issueplan.StatusDraft, 1, "Retry safely."
		p.Steps = []issueplan.Step{
			{ID: "s1", Title: "Lookup"},
			{ID: "s2", Title: "Write key"},
			{ID: "s3", Title: "Test", DependsOn: []string{"s1", "s2"}},
		}
		return nil
	})
	require.NoError(t, err)
	return svc, fc
}

// TestPlanServiceSplitCreatesSubIssuesWithBlockers: one sub-issue per step
// in the first active state, independent steps blocked by nothing, a
// dependent step blocked by its last dependency's sub-issue; with
// agent.plan_split.parent_after_split: run the parent in an active state
// moves to the backlog and gets a comment naming them.
func TestPlanServiceSplitCreatesSubIssuesWithBlockers(t *testing.T) {
	svc, fc := newSplitService(t, "Todo", []string{"Backlog"})
	svc.cfg.Agent.PlanSplit.ParentAfterSplit = config.PlanSplitParentRun
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusSplit, p.Status)
	require.Len(t, p.Children, 3)
	assert.Empty(t, p.Error)

	byID := map[string]*domain.Issue{}
	for _, c := range p.Children {
		iss, err := fc.FetchIssueByIdentifier(context.Background(), c.Identifier)
		require.NoError(t, err)
		byID[c.StepID] = iss
	}
	assert.Equal(t, "Todo", byID["s1"].State, "dispatch: the first active state")
	assert.Empty(t, byID["s1"].BlockedBy)
	assert.Empty(t, byID["s2"].BlockedBy, "independent steps run in parallel")
	require.Len(t, byID["s3"].BlockedBy, 1)
	assert.Equal(t, byID["s2"].ID, *byID["s3"].BlockedBy[0].ID, "blocked by the last step it depends on")
	assert.Contains(t, *byID["s3"].Description, "Step 3 of 3 of PAR-1 (Fix retries)")

	parent, _ := fc.FetchIssueByIdentifier(context.Background(), "PAR-1")
	assert.Equal(t, "Backlog", parent.State, "the parent is not run as a whole as well")
	comments, _ := fc.FetchIssueDetail(context.Background(), "parent")
	require.NotEmpty(t, comments.Comments)
	assert.Contains(t, comments.Comments[len(comments.Comments)-1].Body, p.Children[0].Identifier)

	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	assert.ErrorIs(t, err, issueplan.ErrNotDraft, "a finished split is not split again")
	_, err = svc.StartPlan(context.Background(), "PAR-1", server.PlanDraftRequest{})
	assert.Error(t, err, "nor redrafted")
}

// TestPlanServiceSplitResumesAfterAFailure: a tracker failure keeps the
// sub-issues already made and the reason; splitting again creates only the
// missing ones.
func TestPlanServiceSplitResumesAfterAFailure(t *testing.T) {
	svc, fc := newSplitService(t, "Backlog", []string{"Backlog"})
	fc.failAt = 2
	p, err := svc.SplitPlan(context.Background(), "PAR-1", nil, false)
	assert.ErrorIs(t, err, issueplan.ErrSplitIncomplete)
	require.Len(t, p.Children, 1)
	assert.Contains(t, p.Error, "split stopped after 1 of 3")

	fc.failAt = 0
	p, err = svc.SplitPlan(context.Background(), "PAR-1", nil, false)
	require.NoError(t, err)
	require.Len(t, p.Children, 3)
	assert.Empty(t, p.Error)
	assert.Equal(t, 4, fc.calls, "the first sub-issue was not created twice")
	first, _ := fc.FetchIssueByIdentifier(context.Background(), p.Children[0].Identifier)
	assert.Equal(t, "Backlog", first.State, "no dispatch: the first backlog state")
}

func TestPlanServiceSplitRefusals(t *testing.T) {
	svc, _ := newSplitService(t, "Todo", nil)
	svc.cfg.Agent.PlanSplit.ParentAfterSplit = config.PlanSplitParentRun
	_, err := svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	assert.ErrorIs(t, err, issueplan.ErrParentActive, "an active parent with nowhere to move it")
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, false)
	assert.ErrorIs(t, err, issueplan.ErrNoSplitState)

	// #388: a held parent stays where it is, so it needs nowhere to go.
	svc, _ = newSplitService(t, "Todo", nil)
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	require.NoError(t, err, "hold (the default) splits an active parent with no backlog state")

	svc, _ = newSplitService(t, "Backlog", []string{"Backlog"})
	_, err = svc.store.Update("PAR-1", func(p *issueplan.Plan, _ bool) error {
		p.Steps = p.Steps[:1]
		return nil
	})
	require.NoError(t, err)
	_, err = svc.SplitPlan(context.Background(), "PAR-1", nil, true)
	assert.ErrorIs(t, err, issueplan.ErrNothingToSplit)
	p, _, _ := svc.Plan("PAR-1")
	assert.Equal(t, issueplan.StatusDraft, p.Status, "a refused split changes nothing")
}

// TestPlanServiceHandsThePlannerTheProjectContext: with an orchestrator,
// the planner's request carries the memory a worker run of the issue would
// get (the brief and playbook come through the same call,
// orchestrator.PlannerContextFor).
func TestPlanServiceHandsThePlannerTheProjectContext(t *testing.T) {
	f := &planDraftFake{}
	svc, dir := newTestPlanService(t, f)
	t.Setenv(memory.UserMemoryEnv, filepath.Join(t.TempDir(), "none.json"))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(memory.ProjectPath(svc.cfg.WorkflowPath),
		[]byte(`{"memories":[{"id":"retries","type":"fact","status":"active","text":"MEM-MARK retries go through the outbox."}]}`), 0o644))
	svc.cfg.Memory = config.MemoryConfig{Enabled: true, TokenBudget: 800, PromptShareTokens: 4000}
	svc.orch = orchestrator.New(svc.cfg, svc.tracker, nil, workspace.NewManager(svc.cfg))

	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	require.Len(t, f.calls, 1)
	req := f.calls[0].Request
	assert.Contains(t, req.MemoryBlock, "## Memory")
	assert.Contains(t, req.MemoryBlock, "MEM-MARK retries go through the outbox.")
	assert.Contains(t, issueplan.BuildPrompt(req), "MEM-MARK", "and it reaches the prompt")
}

// TestPlanGateAutoDraftsAndRecordsApproval: with the gate on, the loop
// holds the labelled issue and the plan service drafts its plan; approving
// it admits the issue (State.PlanApprovals), discarding takes it back, and
// a restart is seeded from the plan files.
func TestPlanGateAutoDraftsAndRecordsApproval(t *testing.T) {
	f := &planDraftFake{}
	svc, _ := newTestPlanService(t, f)
	svc.cfg.Agent.PlanRequiredLabels = []string{"BUG"}
	svc.cfg.Agent.PlanAutoDraft = true
	svc.cfg.Agent.MaxConcurrentAgents = 0 // nothing is dispatched; the gate is checked first
	svc.cfg.Tracker.ActiveStates = []string{"Todo"}
	svc.cfg.Tracker.TerminalStates = []string{"Done"}
	svc.cfg.Polling.IntervalMs = 20
	svc.cfg.Workspace.Root = t.TempDir()
	orch := orchestrator.New(svc.cfg, svc.tracker, nil, workspace.NewManager(svc.cfg))
	svc.orch = orch
	seedPlanGate(orch, svc.cfg.Agent.PlanRequiredLabels, svc.store)
	orch.SetPlanRequiredHook(svc.planRequired)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = orch.Run(ctx) }()
	defer cancel()

	require.Eventually(t, func() bool {
		p, ok, _ := svc.store.Load("ENG-1")
		return ok && p.Status == issueplan.StatusDraft
	}, 5*time.Second, 10*time.Millisecond, "the held issue's plan is drafted")
	assert.Equal(t, orchestrator.IneligiblePlanRequired, orchestrator.IneligibleReason(
		domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "Fix retries", State: "Todo", Labels: []string{"bug"}}, orch.Snapshot(), svc.cfg))

	_, err := svc.ApprovePlan("ENG-1", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return orch.Snapshot().PlanApprovals["ENG-1"] }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"ENG-1"}, planApprovalSeed(svc.store), "a restart seeds the approval")

	f.mu.Lock()
	assert.Len(t, f.calls, 1, "drafted once while held: the hook is asked once, not every tick")
	f.mu.Unlock()

	// Discarding closes the gate again, and the issue gets a fresh draft.
	require.NoError(t, svc.DiscardPlan("ENG-1"))
	require.Eventually(t, func() bool { return !orch.Snapshot().PlanApprovals["ENG-1"] }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		p, ok, _ := svc.store.Load("ENG-1")
		return ok && p.Status == issueplan.StatusDraft && p.Revision == 1
	}, 5*time.Second, 10*time.Millisecond, "a new plan is drafted for the held issue")
	assert.Empty(t, planApprovalSeed(svc.store), "a draft approves nothing")

	cancel()
	<-done
	svc.Close()
	svc.planRequired(domain.Issue{Identifier: "ENG-1"}) // after Close: starts nothing
	f.mu.Lock()
	assert.Len(t, f.calls, 2)
	f.mu.Unlock()
}
