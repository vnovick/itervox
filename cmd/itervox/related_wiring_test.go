package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/tracker"
)

// storedTracker stands for the tracker store in front of an adapter.
type storedTracker struct{ tracker.Tracker }

func (s storedTracker) Upstream() tracker.Tracker { return s.Tracker }

// TestTrackerListsLocally: the tracker store, local files and the demo
// tracker list without a tracker request; a remote adapter does not.
func TestTrackerListsLocally(t *testing.T) {
	mt := tracker.NewMemoryTracker(nil, nil, nil)
	kind := func(k string) *config.Config { return &config.Config{Tracker: config.TrackerConfig{Kind: k}} }
	assert.True(t, trackerListsLocally(kind("linear"), storedTracker{mt}), "the tracker store")
	assert.True(t, trackerListsLocally(kind("local"), mt))
	assert.True(t, trackerListsLocally(kind("memory"), mt))
	assert.False(t, trackerListsLocally(kind("linear"), mt), "a remote adapter without the store")
	assert.False(t, trackerListsLocally(kind("github"), mt))
}

// TestRelatedPlansReadsStepTitlesAndFiles: the plans source gives the index
// each plan's step titles and files.
func TestRelatedPlansReadsStepTitlesAndFiles(t *testing.T) {
	store := issueplan.NewStore(filepath.Join(t.TempDir(), ".itervox", issueplan.DirName))
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	_, err := store.Update("ENG-1", func(p *issueplan.Plan, _ bool) error {
		p.Status, p.UpdatedAt = issueplan.StatusDraft, at
		p.Steps = []issueplan.Step{{ID: "s1", Title: "Write the CSV writer", Files: []string{"src/csv.ts"}},
			{ID: "s2", Title: "Wire the export", Files: []string{"src/export.ts", "src/csv.ts"}}}
		return nil
	})
	require.NoError(t, err)
	got := relatedPlans(store)()
	require.Len(t, got, 1)
	assert.Equal(t, related.Plan{Identifier: "ENG-1", UpdatedAt: at,
		StepTitles: []string{"Write the CSV writer", "Wire the export"},
		Files:      []string{"src/csv.ts", "src/export.ts", "src/csv.ts"}}, got[0])
	assert.Empty(t, relatedPlans(issueplan.NewStore(filepath.Join(t.TempDir(), "none")))())
}

// TestRelatedSourcesListEveryStateOnlyWhenLocal: a tracker that lists from
// this machine gives the index every configured state, read through the
// cfgMu getter; a remote one gives none (the index covers the polled
// issues); the plans are wired either way. Off, wireRelatedWork wires
// nothing.
func TestRelatedSourcesListEveryStateOnlyWhenLocal(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tracker.Kind = "local"
	cfg.Tracker.ActiveStates = []string{"Todo"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Tracker.BacklogStates = []string{"Backlog"}
	issues := []domain.Issue{{ID: "a", Identifier: "ENG-1", State: "Backlog"}, {ID: "b", Identifier: "ENG-2", State: "Done"},
		{ID: "c", Identifier: "ENG-3", State: "Todo"}}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, nil, nil)
	store := issueplan.NewStore(t.TempDir())
	src := relatedSources(cfg, mt, true, store, orch.TrackerStatesCfg)
	require.NotNil(t, src.Issues)
	require.NotNil(t, src.Plans)
	got, err := src.Issues(context.Background())
	require.NoError(t, err)
	assert.Len(t, got, 3, "backlog, active and terminal states")

	remote := relatedSources(cfg, mt, false, store, orch.TrackerStatesCfg)
	assert.Nil(t, remote.Issues, "a remote listing costs requests: none")
	assert.NotNil(t, remote.Plans)

	// Off: nothing is wired, so the index has no sources (and never runs).
	wireRelatedWork(orch, cfg, mt, true, store)
	assert.Equal(t, orchestrator.RelatedWorkResult{}, orch.RelatedWork(context.Background(), "ENG-1"))
}

// TestRelatedAdapterServesCleanedItems: the route's items are the prompt's
// form: titles redacted and bounded, a non-http link dropped, the PR's link
// and outcome kept; an empty result is an empty list.
func TestRelatedAdapterServesCleanedItems(t *testing.T) {
	secret := "lin_api_" + strings.Repeat("d", 32)
	a := relatedAdapter{work: func(_ context.Context, id string) orchestrator.RelatedWorkResult {
		assert.Equal(t, "ENG-1", id)
		return orchestrator.RelatedWorkResult{Enabled: true, Ready: true, Items: []related.Item{
			{Identifier: "ENG-2", Title: "Key " + secret + "\nleaked", State: "Done", URL: "javascript:alert(1)",
				PR:   &related.PR{URL: "https://github.com/o/r/pull/87", Number: 87, State: "merged"},
				Kind: related.KindDeclared, Reason: related.ReasonBlocksThis},
			{Identifier: "ENG-3", Title: "Paginate", State: "In Progress", Live: true, URL: "https://linear.app/x/ENG-3",
				Kind: related.KindFiles, Reason: "also edits src/export.ts"},
		}}
	}}
	resp := a.Related(context.Background(), "ENG-1")
	assert.True(t, resp.Enabled)
	assert.True(t, resp.Ready)
	require.Len(t, resp.Items, 2)
	first := resp.Items[0]
	assert.NotContains(t, first.Title, secret)
	assert.NotContains(t, first.Title, "\n")
	assert.Empty(t, first.URL, "only http(s) links")
	assert.Equal(t, "https://github.com/o/r/pull/87", first.PRURL)
	assert.Equal(t, "merged", first.PRState)
	assert.Equal(t, "declared", first.Kind)
	assert.Equal(t, "blocks this", first.Reason)
	assert.True(t, resp.Items[1].Live)
	assert.Equal(t, "https://linear.app/x/ENG-3", resp.Items[1].URL)

	empty := relatedAdapter{work: func(context.Context, string) orchestrator.RelatedWorkResult {
		return orchestrator.RelatedWorkResult{}
	}}.Related(context.Background(), "ENG-1")
	assert.NotNil(t, empty.Items)
	assert.Empty(t, empty.Items)
}
