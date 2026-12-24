package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/issueplan"
)

// fakePlans is an in-memory PlanService.
type fakePlans struct {
	mu        sync.Mutex
	plans     map[string]issueplan.Plan
	startErr  error
	notes     []string
	reverted  []int
	discarded []string
	splitErr  error
	splits    []bool
	drafts    []PlanDraftRequest
	continues []PlanContinueRequest
	contErr   error
}

func (f *fakePlans) SplitPlan(_ context.Context, id string, _ map[string]string, dispatch bool) (issueplan.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.splits = append(f.splits, dispatch)
	p := f.plans[id]
	p.Status = issueplan.StatusSplit
	p.Children = []issueplan.Child{{StepID: "s1", Identifier: "ENG-2"}}
	f.plans[id] = p
	return p, f.splitErr
}

func (f *fakePlans) Plan(id string) (issueplan.Plan, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.plans[id]
	return p, ok, nil
}

func (f *fakePlans) StartPlan(_ context.Context, id string, req PlanDraftRequest) (issueplan.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return issueplan.Plan{}, f.startErr
	}
	f.notes = append(f.notes, req.Note)
	f.drafts = append(f.drafts, req)
	p := issueplan.Plan{Identifier: id, Status: issueplan.StatusDrafting, Revision: f.plans[id].Revision + 1}
	f.plans[id] = p
	return p, nil
}

func (f *fakePlans) ContinuePlan(_ context.Context, id string, req PlanContinueRequest) (issueplan.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.contErr != nil {
		return issueplan.Plan{}, f.contErr
	}
	f.continues = append(f.continues, req)
	p, ok := f.plans[id]
	if !ok {
		return issueplan.Plan{}, issueplan.ErrNoPlan
	}
	p.Rounds = append(p.Rounds, issueplan.Round{Revision: p.Revision, Answers: req.Answers, Message: req.Message})
	p.Revision++
	p.Status = issueplan.StatusDrafting
	f.plans[id] = p
	return p, nil
}

func (f *fakePlans) ApprovePlan(id string, answers map[string]string) (issueplan.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.plans[id]
	if !ok {
		return issueplan.Plan{}, issueplan.ErrNoPlan
	}
	if p.Status != issueplan.StatusDraft {
		return issueplan.Plan{}, issueplan.ErrNotDraft
	}
	p.Status, p.Answers = issueplan.StatusApproved, issueplan.NormalizeAnswers(p, answers)
	f.plans[id] = p
	return p, nil
}

func (f *fakePlans) RevertApproval(id string, rev int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reverted = append(f.reverted, rev)
	p := f.plans[id]
	p.Status = issueplan.StatusDraft
	f.plans[id] = p
	return nil
}

func (f *fakePlans) DiscardPlan(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discarded = append(f.discarded, id)
	delete(f.plans, id)
	return nil
}

func draftPlan() issueplan.Plan {
	rec := 0
	return issueplan.Plan{Identifier: "ENG-1", Status: issueplan.StatusDraft, Revision: 3, Grounded: true,
		Summary: "Retry safely.", Steps: []issueplan.Step{{ID: "s1", Title: "Add lookup", Files: []string{"a.go"}}},
		Checks:    []string{"go test ./... passes"},
		Questions: []issueplan.Question{{ID: "q1", Text: "Fail?", Options: []string{"yes", "no"}, Recommended: &rec}}}
}

type planRig struct {
	continueRig
	plans *fakePlans
}

func newPlanRig(t *testing.T, live bool) planRig {
	t.Helper()
	base := newContinueRig(t, live)
	rig := planRig{continueRig: base, plans: &fakePlans{plans: map[string]issueplan.Plan{}}}
	rig.srv = New(Config{
		Snapshot:     func() StateSnapshot { return StateSnapshot{} },
		RefreshChan:  make(chan struct{}, 1),
		APIToken:     scopesTestBootstrap,
		Tokens:       base.srv.tokens,
		Changes:      base.changes,
		Sessions:     base.steers,
		ChangeReview: base.cont,
		Plans:        rig.plans,
	})
	return rig
}

func TestGetPlan(t *testing.T) {
	rig := newPlanRig(t, false)
	viewer := rig.secrets[apitokens.ScopeViewer]
	rec := doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/plan", viewer, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "no_plan")

	rig.plans.plans["ENG-1"] = draftPlan()
	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/plan", viewer, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got issueplan.Plan
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "Retry safely.", got.Summary)

	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/a..b/plan", viewer, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDraftPlanScopesAndErrors(t *testing.T) {
	rig := newPlanRig(t, false)
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", rig.secrets[apitokens.ScopeViewer], map[string]any{})
	assert.Equal(t, http.StatusForbidden, rec.Code, "a viewer cannot run the planner")

	op := rig.secrets[apitokens.ScopeOperator]
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", op, map[string]any{"note": "  keep it small  "})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"keep it small"}, rig.plans.notes)

	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", op, map[string]any{"note": strings.Repeat("x", issueplan.MaxNoteBytes+1)})
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	for err, want := range map[error]struct {
		status int
		code   string
	}{
		issueplan.ErrDrafting:      {http.StatusConflict, "plan_drafting"},
		issueplan.ErrNoPlanner:     {http.StatusBadRequest, "no_planner"},
		issueplan.ErrIssueNotFound: {http.StatusNotFound, "issue_not_found"},
		ErrDraining:                {http.StatusConflict, "draining"},
		ErrHalted:                  {http.StatusConflict, "halted"},
		ErrBackendLimited:          {http.StatusServiceUnavailable, "backend_limited"},
		issueplan.ErrRunLive:       {http.StatusConflict, "run_live"},
	} {
		rig.plans.startErr = err
		rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", op, nil)
		assert.Equal(t, want.status, rec.Code, err.Error())
		assert.Contains(t, rec.Body.String(), want.code)
	}
}

func TestDraftPlanRefusedWhileRunLive(t *testing.T) {
	rig := newPlanRig(t, true)
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", rig.secrets[apitokens.ScopeOperator], nil)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "run_live")
	assert.Empty(t, rig.plans.notes, "the planner never started")
}

// TestApprovePlanQueuesTheRenderedPlan: approving a draft queues the
// rendered plan (with the operator's answer) for the next run through the
// review-continue client, moveToActive defaulting to true.
func TestApprovePlanQueuesTheRenderedPlan(t *testing.T) {
	rig := newPlanRig(t, false)
	rig.plans.plans["ENG-1"] = draftPlan()
	op := rig.secrets[apitokens.ScopeOperator]
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", op, map[string]any{"answers": map[string]string{"q1": "no"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp PlanApproveResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, issueplan.StatusApproved, resp.Plan.Status)
	assert.Equal(t, "Todo", resp.MovedTo)
	assert.NotEmpty(t, resp.QueuedAt)

	q := rig.cont.queued()
	require.Len(t, q, 1)
	assert.True(t, q[0].MoveToActive)
	assert.Empty(t, q[0].Note)
	assert.Contains(t, q[0].Plan, "# Approved plan")
	assert.Contains(t, q[0].Plan, "Add lookup")
	assert.Contains(t, q[0].Plan, "Decision: no")
	assert.Equal(t, []string{"go test ./... passes"}, q[0].PlanChecks, "the checks become required evidence")

	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", op, nil)
	assert.Equal(t, http.StatusConflict, rec.Code, "an approved plan is not a draft")
	assert.Contains(t, rec.Body.String(), "plan_not_draft")
}

func TestApprovePlanRevertsWhenQueueingFails(t *testing.T) {
	rig := newPlanRig(t, false)
	rig.plans.plans["ENG-1"] = draftPlan()
	rig.cont.err = ErrReviewContinueInputRequired
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", rig.secrets[apitokens.ScopeOperator],
		map[string]any{"moveToActive": false})
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "input_required")
	assert.Equal(t, []int{3}, rig.plans.reverted)
	assert.Equal(t, issueplan.StatusDraft, rig.plans.plans["ENG-1"].Status, "the plan is a draft again")
	require.Len(t, rig.cont.queued(), 1)
	assert.False(t, rig.cont.queued()[0].MoveToActive)

	rig.cont.err = errors.New("tracker down")
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", rig.secrets[apitokens.ScopeOperator], nil)
	assert.GreaterOrEqual(t, rec.Code, 400)
	assert.Len(t, rig.plans.reverted, 2)
}

func TestApprovePlanRefusals(t *testing.T) {
	rig := newPlanRig(t, false)
	op := rig.secrets[apitokens.ScopeOperator]
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", op, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "no_plan")

	rig.plans.plans["ENG-1"] = draftPlan()
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", op,
		map[string]any{"answers": map[string]string{"q1": strings.Repeat("x", issueplan.MaxAnswerBytes+1)}})
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	live := newPlanRig(t, true)
	live.plans.plans["ENG-1"] = draftPlan()
	rec = doJSON(t, live.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/approve", live.secrets[apitokens.ScopeOperator], nil)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Empty(t, live.cont.queued())
	assert.Equal(t, issueplan.StatusDraft, live.plans.plans["ENG-1"].Status)
}

func TestDiscardPlan(t *testing.T) {
	rig := newPlanRig(t, false)
	rig.plans.plans["ENG-1"] = draftPlan()
	rec := doJSON(t, rig.srv, http.MethodDelete, "/api/v1/issues/ENG-1/plan", rig.secrets[apitokens.ScopeViewer], nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = doJSON(t, rig.srv, http.MethodDelete, "/api/v1/issues/ENG-1/plan", rig.secrets[apitokens.ScopeOperator], nil)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, []string{"ENG-1"}, rig.plans.discarded)
}

func TestPlanRoutesWithoutService(t *testing.T) {
	rig := newContinueRig(t, false)
	rec := doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/plan", rig.secrets[apitokens.ScopeViewer], nil)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestSplitPlanRoute(t *testing.T) {
	rig := newPlanRig(t, false)
	rig.plans.plans["ENG-1"] = draftPlan()
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", rig.secrets[apitokens.ScopeViewer], nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	op := rig.secrets[apitokens.ScopeOperator]
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", op, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"identifier":"ENG-2"`)
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", op, map[string]any{"dispatch": false})
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []bool{true, false}, rig.plans.splits, "dispatch defaults to true")

	rig.plans.splitErr = fmt.Errorf("%w: tracker down", issueplan.ErrSplitIncomplete)
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", op, nil)
	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Body.String(), "split_incomplete")
	assert.Contains(t, rec.Body.String(), `"children"`, "the sub-issues made so far come back")

	for err, code := range map[error]string{issueplan.ErrParentActive: "parent_active", issueplan.ErrNothingToSplit: "plan_too_small",
		issueplan.ErrNoSplitState: "no_state", issueplan.ErrSplitting: "plan_splitting"} {
		rig.plans.splitErr = err
		rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", op, nil)
		assert.Contains(t, rec.Body.String(), code)
	}

	live := newPlanRig(t, true)
	live.plans.plans["ENG-1"] = draftPlan()
	rec = doJSON(t, live.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan/split", live.secrets[apitokens.ScopeOperator], nil)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Empty(t, live.plans.splits)
}
