package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/issueplan"
)

// newHotspotPlanRig is newPlanRig with failure hotspots served by fn.
func newHotspotPlanRig(t *testing.T, fn RepoHotspotsFunc) planRig {
	t.Helper()
	rig := newPlanRig(t, false)
	rig.srv = New(Config{
		Snapshot:     func() StateSnapshot { return StateSnapshot{} },
		RefreshChan:  make(chan struct{}, 1),
		APIToken:     scopesTestBootstrap,
		Tokens:       rig.srv.tokens,
		Changes:      rig.changes,
		Sessions:     rig.steers,
		ChangeReview: rig.cont,
		Plans:        rig.plans,
		RepoHotspots: fn,
	})
	return rig
}

// hotspotsResult is a computed hotspots result: one file row and two
// directory rows.
func hotspotsResult() RepoHotspotsResponse {
	at := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	return RepoHotspotsResponse{
		GeneratedAt: &at,
		Files: []RepoHotspotRow{{Path: "internal/money/round.go", Failed: 2, Reverted: 1, Total: 3,
			Issues: []string{"DEMO-3", "DEMO-7"}, Runs: []RepoHotspotRun{{Identifier: "DEMO-3", Status: "failed"}}}},
		Directories: []RepoHotspotRow{
			{Path: "internal/", Failed: 2, Stalled: 1, Reverted: 1, Total: 4, Issues: []string{"DEMO-3", "DEMO-7", "DEMO-8"}},
			{Path: "internal/money/", Failed: 2, Reverted: 1, Total: 3, Issues: []string{"DEMO-3", "DEMO-7"}},
		},
	}
}

// hotspotPlan is a draft whose first step touches a hotspot file, second a
// file in a hotspot folder, third a file whose folder has no row (only
// internal/ above it has one).
func hotspotPlan() issueplan.Plan {
	return issueplan.Plan{Identifier: "DEMO-12", Status: issueplan.StatusDraft, Revision: 1, Grounded: true,
		Summary: "Round totals to the cent.",
		Steps: []issueplan.Step{
			{ID: "s1", Title: "Round once", Files: []string{"internal/money/round.go"}, Size: "S"},
			{ID: "s2", Title: "Round up too", Files: []string{"internal/money/ceil.go"}},
			{ID: "s3", Title: "Tax on the total", Files: []string{"internal/tax/rate.go"}},
		}}
}

func getPlanJSON(t *testing.T, rig planRig) map[string]any {
	t.Helper()
	rec := doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/DEMO-12/plan", rig.secrets[apitokens.ScopeViewer], nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

func stepsOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["steps"].([]any)
	require.True(t, ok, "steps is a list")
	out := make([]map[string]any, len(raw))
	for i, s := range raw {
		out[i], ok = s.(map[string]any)
		require.True(t, ok)
	}
	return out
}

// TestGetPlanCarriesStepHotspots: GET .../plan answers each step with the
// hotspot rows its files fall on — the file's own row, else its folder's
// row, never a folder further up — with that row's counts and issues, and
// says the hotspots were matched against a computed result. The plan's own
// fields are unchanged.
func TestGetPlanCarriesStepHotspots(t *testing.T) {
	calls := 0
	rig := newHotspotPlanRig(t, func(context.Context) RepoHotspotsResponse { calls++; return hotspotsResult() })
	rig.plans.plans["DEMO-12"] = hotspotPlan()

	body := getPlanJSON(t, rig)
	assert.Equal(t, 1, calls, "the hotspot job's latest result is read once per request")
	assert.Equal(t, map[string]any{"status": "ready", "generatedAt": "2026-12-09T09:00:00Z"}, body["hotspots"])
	assert.Equal(t, "Round totals to the cent.", body["summary"])
	assert.Equal(t, "draft", body["status"])

	steps := stepsOf(t, body)
	require.Len(t, steps, 3)
	assert.Equal(t, "s1", steps[0]["id"])
	assert.Equal(t, "Round once", steps[0]["title"])
	assert.Equal(t, []any{"internal/money/round.go"}, steps[0]["files"])
	assert.Equal(t, "S", steps[0]["size"])
	assert.Equal(t, []any{map[string]any{
		"path": "internal/money/round.go", "files": []any{"internal/money/round.go"},
		"failed": float64(2), "stalled": float64(0), "changeRequests": float64(0), "inputRequests": float64(0),
		"reverted": float64(1), "total": float64(3), "issues": []any{"DEMO-3", "DEMO-7"},
	}}, steps[0]["hotspots"], "the file's own row, not internal/money/ above it")

	s2, ok := steps[1]["hotspots"].([]any)
	require.True(t, ok)
	require.Len(t, s2, 1)
	m := s2[0].(map[string]any)
	assert.Equal(t, "internal/money/", m["path"], "a file without a row of its own: its folder's row")
	assert.Equal(t, []any{"internal/money/ceil.go"}, m["files"])
	assert.Equal(t, float64(2), m["failed"])
	assert.Equal(t, float64(1), m["reverted"])
	assert.Equal(t, []any{"DEMO-3", "DEMO-7"}, m["issues"])
	assert.NotContains(t, m, "runs", "a match carries counts and issues, not the runs")

	assert.NotContains(t, steps[2], "hotspots",
		"internal/tax/ has no row, and internal/ above it is never matched: no hotspots field")
}

// TestGetPlanHotspotsPendingBeforeTheFirstResult: before the hotspot job's
// first result the plan has no matches and says the hotspots are pending.
func TestGetPlanHotspotsPendingBeforeTheFirstResult(t *testing.T) {
	rig := newHotspotPlanRig(t, func(context.Context) RepoHotspotsResponse { return RepoHotspotsResponse{Refreshing: true} })
	rig.plans.plans["DEMO-12"] = hotspotPlan()

	body := getPlanJSON(t, rig)
	assert.Equal(t, map[string]any{"status": "pending"}, body["hotspots"])
	for _, s := range stepsOf(t, body) {
		assert.NotContains(t, s, "hotspots")
	}
}

// TestGetPlanWithoutHotspotsIsUnchanged: a daemon that serves no hotspots
// answers the plan exactly as before: no hotspots anywhere.
func TestGetPlanWithoutHotspotsIsUnchanged(t *testing.T) {
	rig := newPlanRig(t, false)
	rig.plans.plans["DEMO-12"] = hotspotPlan()
	rec := doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/DEMO-12/plan", rig.secrets[apitokens.ScopeViewer], nil)
	require.Equal(t, http.StatusOK, rec.Code)
	want, err := json.Marshal(hotspotPlan())
	require.NoError(t, err)
	assert.JSONEq(t, string(want), rec.Body.String(), "the plan file's JSON, nothing added")
}

// TestApproveAndSplitAnswerWithStepHotspots: the approve and split answers
// carry the same matches as GET, so the dashboard does not drop the step
// markers when it takes the plan from them.
func TestApproveAndSplitAnswerWithStepHotspots(t *testing.T) {
	rig := newHotspotPlanRig(t, func(context.Context) RepoHotspotsResponse { return hotspotsResult() })
	op := rig.secrets[apitokens.ScopeOperator]

	rig.plans.plans["DEMO-12"] = hotspotPlan()
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/DEMO-12/plan/approve", op, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var approved PlanApproveResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &approved))
	assert.Equal(t, issueplan.StatusApproved, approved.Plan.Status)
	require.Len(t, approved.Plan.Steps, 3)
	require.Len(t, approved.Plan.Steps[0].Hotspots, 1)
	assert.Equal(t, "internal/money/round.go", approved.Plan.Steps[0].Hotspots[0].Path)
	require.NotNil(t, approved.Plan.Hotspots)
	assert.Equal(t, PlanHotspotsReady, approved.Plan.Hotspots.Status)

	rig.plans.plans["DEMO-12"] = hotspotPlan()
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/DEMO-12/plan/split", op, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var split struct {
		Plan PlanResponse `json:"plan"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &split))
	assert.Equal(t, issueplan.StatusSplit, split.Plan.Status)
	require.Len(t, split.Plan.Steps, 3)
	require.Len(t, split.Plan.Steps[1].Hotspots, 1)
	assert.Equal(t, "internal/money/", split.Plan.Steps[1].Hotspots[0].Path)
	assert.Empty(t, split.Plan.Steps[2].Hotspots)
}

// TestApprovedPlanHandoffNotesHotspots: the plan queued for the next run
// carries a note under each step that touches a hotspot, naming the path,
// its counts and its issues. With no hotspots (none served, or no result
// yet) it is the plan's handoff byte for byte.
func TestApprovedPlanHandoffNotesHotspots(t *testing.T) {
	for name, fn := range map[string]RepoHotspotsFunc{
		"not served": nil,
		"pending":    func(context.Context) RepoHotspotsResponse { return RepoHotspotsResponse{Refreshing: true} },
	} {
		rig := newHotspotPlanRig(t, fn)
		rig.plans.plans["DEMO-12"] = hotspotPlan()
		rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/DEMO-12/plan/approve", rig.secrets[apitokens.ScopeOperator], nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		q := rig.cont.queued()
		require.Len(t, q, 1, name)
		assert.Equal(t, issueplan.RenderHandoff(rig.plans.plans["DEMO-12"], nil), q[0].Plan, name)
		assert.NotContains(t, q[0].Plan, "Earlier agent runs went wrong", name)
	}

	rig := newHotspotPlanRig(t, func(context.Context) RepoHotspotsResponse { return hotspotsResult() })
	rig.plans.plans["DEMO-12"] = hotspotPlan()
	rec := doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/DEMO-12/plan/approve", rig.secrets[apitokens.ScopeOperator], nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	q := rig.cont.queued()
	require.Len(t, q, 1)
	md := q[0].Plan
	assert.Contains(t, md, "   Files: `internal/money/round.go`\n"+
		"   Earlier agent runs went wrong here. Before you change these files, look at what went wrong in those runs' issues:\n"+
		"   - `internal/money/round.go`: 2 failed, 1 PR reverted (DEMO-3, DEMO-7)\n")
	assert.Contains(t, md, "   Files: `internal/money/ceil.go`\n"+
		"   Earlier agent runs went wrong here. Before you change these files, look at what went wrong in those runs' issues:\n"+
		"   - `internal/money/`: 2 failed, 1 PR reverted (DEMO-3, DEMO-7)\n")
	assert.NotContains(t, md, "`internal/`", "internal/ above a file's folder is never noted")
	assert.Equal(t, 2, strings.Count(md, "Earlier agent runs went wrong here"), "the step on internal/tax/ gets no note")
}
