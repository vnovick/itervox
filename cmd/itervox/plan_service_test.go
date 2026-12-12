package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/tracker"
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
	p, err := svc.StartPlan(context.Background(), "ENG-1", "keep it small")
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

	p, err = svc.StartPlan(context.Background(), "ENG-1", "")
	require.NoError(t, err)
	assert.Equal(t, 2, p.Revision, "a redraft is the next revision")
	svc.wg.Wait()
}

func TestPlanServiceOneDraftAtATimeAndDiscardCancels(t *testing.T) {
	f := &planDraftFake{release: make(chan struct{})}
	svc, _ := newTestPlanService(t, f)
	_, err := svc.StartPlan(context.Background(), "ENG-1", "")
	require.NoError(t, err)
	_, err = svc.StartPlan(context.Background(), "ENG-1", "")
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
	_, err := svc.StartPlan(context.Background(), "ENG-1", "")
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

	_, err = svc.StartPlan(context.Background(), "ENG-1", "")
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
	_, err := svc.StartPlan(context.Background(), "ENG-404", "")
	assert.ErrorIs(t, err, issueplan.ErrIssueNotFound)
	_, err = svc.StartPlan(context.Background(), "../x", "")
	assert.ErrorIs(t, err, issueplan.ErrInvalidIdentifier)

	svc.cfg.Agent.PlannerProfile = "missing"
	_, err = svc.StartPlan(context.Background(), "ENG-1", "")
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
	_, err := svc.StartPlan(context.Background(), "ENG-1", "")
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
	_, err := svc.StartPlan(context.Background(), "ENG-1", "")
	require.NoError(t, err)
	svc.Close()
	assert.False(t, svc.running("ENG-1"), "Close returns once the draft has stopped")
	p, _, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusFailed, p.Status)
}
