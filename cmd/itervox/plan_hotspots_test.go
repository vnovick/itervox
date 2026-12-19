package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// TestPlanHotspotsFromTheHotspotJob: GET .../plan matches the plan's steps
// against the hotspot job's latest result. Before the first refresh lands
// it answers at once, while git is still blocked, with the hotspots
// pending and no matches; once the job has a result, a step's file gets its
// own row, a new file its folder's row, and a file in a folder without a row
// nothing, though a/ above it has one.
func TestPlanHotspotsFromTheHotspotJob(t *testing.T) {
	repo := hotspotFixture(t)
	release := make(chan struct{})
	gated := func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return gitexecHotspotGit(ctx, dir, args...)
	}
	hs := newHotspotService(gated, time.Now)
	runs := hotspotRuns(time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC))
	hs.bind(func() []orchestrator.CompletedRun { return runs }, hotspotSource{repo: repo, base: "main"})

	plans, _ := newTestPlanService(t, &planDraftFake{})
	_, err := plans.store.Update("ENG-9", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.Revision = issueplan.StatusDraft, 1
		p.Steps = []issueplan.Step{
			{ID: "s1", Title: "Change x", Files: []string{"a/x.go"}},
			{ID: "s2", Title: "Add a file next to it", Files: []string{"a/new.go"}},
			{ID: "s3", Title: "Update the readme", Files: []string{"README.md"}},
			{ID: "s4", Title: "Add a subpackage", Files: []string{"a/sub/new.go"}},
		}
		return nil
	})
	require.NoError(t, err)
	srv := server.New(server.Config{
		Snapshot:     func() server.StateSnapshot { return server.StateSnapshot{} },
		RefreshChan:  make(chan struct{}, 1),
		AllowedHosts: []string{"example.com"},
		Plans:        plans,
		RepoHotspots: hs.get,
	})
	get := func() server.PlanResponse {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/issues/ENG-9/plan", nil))
			done <- w
		}()
		select {
		case w := <-done:
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var p server.PlanResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
			return p
		case <-time.After(5 * time.Second):
			t.Fatal("GET .../plan waited for the hotspot job")
			return server.PlanResponse{}
		}
	}

	first := get()
	require.NotNil(t, first.Hotspots)
	assert.Equal(t, server.PlanHotspotsPending, first.Hotspots.Status, "no result yet: the plan says so")
	require.Len(t, first.Steps, 4)
	for _, s := range first.Steps {
		assert.Empty(t, s.Hotspots, "no result yet means no matches")
	}

	close(release)
	hs.wait()
	ready := get()
	require.NotNil(t, ready.Hotspots)
	assert.Equal(t, server.PlanHotspotsReady, ready.Hotspots.Status)
	require.NotNil(t, ready.Hotspots.GeneratedAt)
	require.Len(t, ready.Steps, 4)

	require.Len(t, ready.Steps[0].Hotspots, 1)
	x := ready.Steps[0].Hotspots[0]
	assert.Equal(t, "a/x.go", x.Path)
	assert.Equal(t, 1, x.Failed)
	assert.Equal(t, 1, x.ChangeRequests)
	assert.Equal(t, 2, x.Total)
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, x.Issues)

	require.Len(t, ready.Steps[1].Hotspots, 1)
	assert.Equal(t, "a/", ready.Steps[1].Hotspots[0].Path, "a new file: its folder's row")
	assert.Equal(t, []string{"a/new.go"}, ready.Steps[1].Hotspots[0].Files)

	assert.Empty(t, ready.Steps[2].Hotspots, "no run that went wrong changed README.md")
	assert.Empty(t, ready.Steps[3].Hotspots, "a/sub/ has no row, and a/ above it is never matched")
}
