package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/answers"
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
// cfgMu getter on every listing (so a Settings page change reaches the
// next build, and a concurrent change is no data race); a remote one gives
// none (the index covers the polled issues); the plans are wired either
// way. Off, wireRelatedWork wires nothing, reads nothing and says nothing.
func TestRelatedSourcesListEveryStateOnlyWhenLocal(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tracker.Kind = "local"
	cfg.Tracker.ActiveStates = []string{"Todo"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Tracker.BacklogStates = []string{"Backlog"}
	issues := []domain.Issue{{ID: "a", Identifier: "ENG-1", State: "Backlog"}, {ID: "b", Identifier: "ENG-2", State: "Done"},
		{ID: "c", Identifier: "ENG-3", State: "Todo"}, {ID: "d", Identifier: "ENG-4", State: "In Progress"}}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, nil, nil)
	store := issueplan.NewStore(t.TempDir())
	src := relatedSources(cfg, mt, true, store, orch.TrackerStatesCfg)
	require.NotNil(t, src.Issues)
	require.NotNil(t, src.Plans)
	listed := func(src orchestrator.RelatedSources) []string {
		got, err := src.Issues(context.Background())
		require.NoError(t, err)
		var ids []string
		for _, is := range got {
			ids = append(ids, is.Identifier)
		}
		return ids
	}
	assert.ElementsMatch(t, []string{"ENG-1", "ENG-2", "ENG-3"}, listed(src), "backlog, active and terminal states")

	// The states come from the getter, not from cfg directly...
	viaGetter := relatedSources(cfg, mt, true, store, func() ([]string, []string, string) {
		return []string{"Todo", "In Progress"}, []string{"Done"}, ""
	})
	assert.ElementsMatch(t, []string{"ENG-1", "ENG-2", "ENG-3", "ENG-4"}, listed(viaGetter))
	// ...on every listing: a runtime change (the Settings page) reaches
	// the next one...
	orch.SetTrackerStatesCfg([]string{"Todo", "In Progress"}, []string{"Done"}, "")
	assert.ElementsMatch(t, []string{"ENG-1", "ENG-2", "ENG-3", "ENG-4"}, listed(src))
	// ...and a concurrent one is read under cfgMu (-race).
	stop, setterDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(setterDone)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				orch.SetTrackerStatesCfg([]string{"Todo", "In Progress"}, []string{"Done"}, fmt.Sprint(i%2))
			}
		}
	}()
	for range 20 {
		_ = listed(src)
	}
	close(stop)
	<-setterDone

	remote := relatedSources(cfg, mt, false, store, orch.TrackerStatesCfg)
	assert.Nil(t, remote.Issues, "a remote listing costs requests: none")
	assert.NotNil(t, remote.Plans)

	// Off: nothing is wired, so the index has no sources (and never runs);
	// the answers log is not read and nothing is logged about related work.
	path := filepath.Join(t.TempDir(), answers.FileName)
	_, err := answers.New(path).Append(answers.Entry{At: time.Now(), Identifier: "ENG-9", Question: "Which CSV delimiter?", Answer: "Semicolon", Via: "dashboard"})
	require.NoError(t, err)
	log := answers.New(path)
	orch.SetAnswersLog(log)
	logs := captureSlog(t)
	wireRelatedWork(orch, cfg, mt, false, store)
	assert.Empty(t, log.Recent(), "off: the answers log is not read")
	assert.NotContains(t, logs.String(), "related work", "off: nothing is said about related work")
	assert.Equal(t, orchestrator.RelatedWorkResult{}, orch.RelatedWork(context.Background(), "ENG-1"))
}

// TestRelatedWorkWiringFindsAnswersFromBeforeRestart (manager.md §3.2):
// through the daemon's own wiring — the answers log set on a fresh
// orchestrator, wireRelatedWork with related work on, then Run — an answer
// given before the restart reaches the related work of an issue it bears
// on: the startup read fills the log's in-memory copy, the answers source
// is wired, and the query asks it.
func TestRelatedWorkWiringFindsAnswersFromBeforeRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), answers.FileName)
	at := time.Now().Add(-time.Hour)
	_, err := answers.New(path).Append(answers.Entry{At: at, Identifier: "ENG-1", Via: "dashboard",
		Question: "Should invoice totals round half-up?", Answer: "Round invoice totals half-up to the cent."})
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.Tracker.Kind = "memory"
	cfg.Tracker.ActiveStates = []string{"Todo"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Tracker.BacklogStates = []string{"Backlog"}
	cfg.Polling.IntervalMs = 20
	cfg.Related = config.RelatedConfig{Enabled: true, MaxItems: config.DefaultRelatedMaxItems,
		TokenBudget: config.DefaultRelatedTokenBudget, MaxAgeDays: config.DefaultRelatedMaxAgeDays}
	// Nothing to dispatch: one finished issue, one in the backlog, sharing
	// no words, so only the answer can relate them.
	mt := tracker.NewMemoryTracker([]domain.Issue{
		{ID: "id1", Identifier: "ENG-1", Title: "Billing settings page", State: "Done", UpdatedAt: &at},
		{ID: "id9", Identifier: "ENG-9", Title: "Invoice totals round wrong", State: "Backlog", UpdatedAt: &at},
	}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, nil, tempWorkspaceProvider{root: t.TempDir()})
	orch.SetAnswersLog(answers.New(path)) // a restarted daemon: nothing read yet
	wireRelatedWork(orch, cfg, mt, true, issueplan.NewStore(t.TempDir()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = orch.Run(ctx); close(done) }() // test driver
	t.Cleanup(func() { cancel(); <-done })

	var res orchestrator.RelatedWorkResult
	require.Eventually(t, func() bool {
		res = orch.RelatedWork(context.Background(), "ENG-9")
		return res.Ready
	}, 5*time.Second, 10*time.Millisecond, "the index is built")
	require.Len(t, res.Items, 1, "%+v", res.Items)
	assert.Equal(t, "ENG-1", res.Items[0].Identifier)
	assert.Equal(t, related.KindAnswer, res.Items[0].Kind)
	assert.Equal(t, `answered here: "Should invoice totals round half-up?"`, res.Items[0].Reason)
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

// TestRelatedAdapterKeepsUnavailable: a result marked unavailable (the
// tracker did not answer for the issue) reaches the route marked, with
// the links known locally.
func TestRelatedAdapterKeepsUnavailable(t *testing.T) {
	resp := relatedAdapter{work: func(context.Context, string) orchestrator.RelatedWorkResult {
		return orchestrator.RelatedWorkResult{Enabled: true, Ready: true, Unavailable: true, Items: []related.Item{
			{Identifier: "ENG-1", Title: "Export orders as CSV", State: "Todo", Kind: related.KindDeclared, Reason: related.ReasonBlockedByThis}}}
	}}.Related(context.Background(), "ENG-2")
	assert.True(t, resp.Unavailable)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, "ENG-1", resp.Items[0].Identifier)
	assert.False(t, relatedAdapter{work: func(context.Context, string) orchestrator.RelatedWorkResult {
		return orchestrator.RelatedWorkResult{Enabled: true, Ready: true}
	}}.Related(context.Background(), "ENG-2").Unavailable)
}
