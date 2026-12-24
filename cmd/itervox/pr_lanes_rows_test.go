package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

const lanePRURL = "https://github.com/acme/app/pull/42"

// TestSnapshotCarriesNeedsPersonAndPRLanes (#389): the daemon's snapshot
// (buildSnapFunc) lists the persisted needs-person items, puts each in the
// Needs you lane as a needs-person row with its key, and summarizes the PR
// lanes; the adapter's dismissal (server.NeedsPersonDismisser) clears the
// item through the event loop, and an unknown item is the server's 404.
func TestSnapshotCarriesNeedsPersonAndPRLanes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	raised := "2026-10-22T09:00:00Z"
	text := "PR " + lanePRURL + " reached its round cap for ci at h3abcdef: a person needs to look."
	require.NoError(t, os.WriteFile(filepath.Join(dir, "needs_person.json"), []byte(`{"version": 1, "items": {
  "any": {"identifier": "ENG-1", "issue_id": "issue-1", "kind": "ci", "text": "`+text+`", "pr_url": "`+lanePRURL+`",
    "head_sha": "h3abcdef9", "raised_at": "`+raised+`", "source": "pr_lane_cap"},
  "seen": {"identifier": "ENG-1", "issue_id": "issue-1", "kind": "review", "text": "dismissed already", "pr_url": "`+lanePRURL+`",
    "head_sha": "h3abcdef9", "raised_at": "2026-10-22T08:00:00Z", "source": "pr_lane_cap", "dismissed_at": "2026-10-22T08:30:00Z"},
  "told": {"identifier": "ENG-1", "issue_id": "issue-1", "kind": "owner", "text": "answered already", "run_id": "run-2",
    "raised_at": "2026-10-22T08:10:00Z", "source": "run_output", "answered_at": "2026-10-22T08:40:00Z"},
  "asks": {"identifier": "ENG-1", "issue_id": "issue-1", "kind": "product", "text": "Keep the old default?", "run_id": "run-3",
    "raised_at": "2026-10-22T09:30:00Z", "source": "run_output", "answer": "Keep it.", "answer_error": "not posted: down"}}}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pr_lanes.json"), []byte(`{"version": 1, "lanes": {
  "pr-fix|`+lanePRURL+`": {"lane": "pr-fix", "pr_url": "`+lanePRURL+`", "issue_id": "issue-1", "identifier": "ENG-1",
    "rounds": {"ci": 2}, "rounds_total": 2, "last_head": "h3abcdef9", "own_head": "h3abcdef9", "heads": ["h1", "h2", "h3abcdef9"],
    "last_run_head": "h2", "last_run_at": "2026-10-22T08:00:00Z", "runs_on_head": 1, "capped_events": 1,
    "updated_at": "2026-10-22T09:00:00Z"}}}`), 0o600))

	cfg := &config.Config{
		Tracker:     config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}, ProjectSlug: "web-app"},
		Automations: []config.AutomationConfig{{ID: "check-done", Profile: "fixer"}},
		PRLanes:     []config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"check-done"}, Concurrency: config.PRLaneConcurrencyPerPR}},
	}
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "issue-1", Identifier: "ENG-1", Title: "Fix CI", State: "In Review"}},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	orch.SetNeedsPersonFile(filepath.Join(dir, "needs_person.json"))
	orch.SetPRLanesFile(filepath.Join(dir, "pr_lanes.json"))
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	ob, err := outbox.New("")
	require.NoError(t, err)

	snap := buildSnapFunc(orch, mt, cfg, "sess-1", logbuffer.New(), filepath.Join(dir, "WORKFLOW.md"), nil, ob)
	var got server.StateSnapshot
	require.Eventually(t, func() bool {
		got = snap()
		return len(got.NeedsPerson) == 2 && len(got.PRLanes) == 1
	}, 5*time.Second, 10*time.Millisecond, "the fixture loaded; the items dismissed or answered already have no row")

	item, asks := got.NeedsPerson[0], got.NeedsPerson[1]
	assert.NotEmpty(t, item.Key)
	assert.Equal(t, server.NeedsPersonRow{Key: item.Key, Identifier: "ENG-1", Kind: "ci", Text: text, PRURL: lanePRURL,
		HeadSHA: "h3abcdef9", RaisedAt: time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC), Source: "pr_lane_cap"}, item)
	assert.Equal(t, server.NeedsPersonRow{Key: asks.Key, Identifier: "ENG-1", Kind: "product", Text: "Keep the old default?",
		RunID: "run-3", Answer: "Keep it.", AnswerError: "not posted: down",
		RaisedAt: time.Date(2026, 10, 22, 9, 30, 0, 0, time.UTC), Source: "run_output"}, asks, "#387: a run's item names its run and a failed answer")
	assert.Equal(t, []server.NeedsYouRow{{Kind: server.NeedsYouNeedsPerson, Identifier: "ENG-1", Project: "web-app",
		Summary: text, WaitingSince: raised, Key: item.Key, PersonKind: "ci"},
		{Kind: server.NeedsYouNeedsPerson, Identifier: "ENG-1", Project: "web-app", SessionID: "run-3",
			Summary: "Keep the old default?", WaitingSince: "2026-10-22T09:30:00Z", Key: asks.Key, PersonKind: "product",
			Answer: "Keep it.", AnswerError: "not posted: down"}}, got.NeedsYou)
	assert.Equal(t, server.PRLaneRow{Lane: "pr-fix", PRURL: lanePRURL, Identifier: "ENG-1", Rounds: map[string]int{"ci": 2},
		RoundsTotal: 2, LastHead: "h3abcdef9", OwnHead: "h3abcdef9", CappedEvents: 1,
		UpdatedAt: time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)}, got.PRLanes[0], "the last run was on another head")

	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, notify: func() {}}
	assert.ErrorIs(t, adapter.DismissNeedsPerson("ENG-1", "not-a-key"), server.ErrNeedsPersonNotFound)
	require.NoError(t, adapter.DismissNeedsPerson("ENG-1", item.Key))
	require.Eventually(t, func() bool {
		got = snap()
		return len(got.NeedsPerson) == 1 && len(got.NeedsYou) == 1
	}, 5*time.Second, 10*time.Millisecond, "the dismissal hides the item and its Needs you row")
	assert.ErrorIs(t, adapter.DismissNeedsPerson("ENG-1", item.Key), server.ErrNeedsPersonNotFound, "dismissed already")

	// #387: the adapter's answer (server.NeedsPersonAnswerer) maps the
	// orchestrator's refusals to the server's, and hides the item.
	assert.ErrorIs(t, adapter.AnswerNeedsPerson("ENG-1", asks.Key, " "), server.ErrNeedsPersonAnswer)
	assert.ErrorIs(t, adapter.AnswerNeedsPerson("ENG-1", "not-a-key", "Keep it."), server.ErrNeedsPersonNotFound)
	require.NoError(t, adapter.AnswerNeedsPerson("ENG-1", asks.Key, "Keep it."))
	require.Eventually(t, func() bool {
		got = snap()
		return len(got.NeedsPerson) == 0 && len(got.NeedsYou) == 0
	}, 5*time.Second, 10*time.Millisecond, "the answer hides the item and its Needs you row")
	assert.ErrorIs(t, adapter.AnswerNeedsPerson("ENG-1", asks.Key, "again"), server.ErrNeedsPersonNotFound, "answered already")
}

// TestSetAutomationsRefusesToDropALaneAutomation (#389): an automations
// save that would drop a rule a PR lane names is refused (409 through
// server.ErrAutomationInPRLane) before anything is written.
func TestSetAutomationsRefusesToDropALaneAutomation(t *testing.T) {
	cfg := &config.Config{
		Agent:       config.AgentConfig{Command: "claude", Profiles: map[string]config.AgentProfile{"fixer": {Command: "claude"}}},
		Automations: []config.AutomationConfig{{ID: "check-done", Profile: "fixer"}, {ID: "sweep", Profile: "fixer"}},
		PRLanes:     []config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"check-done", "sweep"}, Concurrency: config.PRLaneConcurrencyPerPR}},
	}
	orch := orchestrator.New(cfg, nil, &agenttest.FakeRunner{}, nil)
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\n---\nDo it.\n"), 0o644))
	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, workflowPath: wf, notify: func() {}}

	keep := server.AutomationDef{ID: "check-done", Enabled: true, Profile: "fixer"}
	keep.Trigger.Type = config.AutomationTriggerPRCheckCompleted
	err := adapter.SetAutomations([]server.AutomationDef{keep})
	require.Error(t, err)
	assert.True(t, errors.Is(err, server.ErrAutomationInPRLane), err)
	assert.Contains(t, err.Error(), `automation "sweep" is not defined in automations`)
	_, statErr := os.Stat(config.ProjectSettingsPath(wf))
	assert.True(t, os.IsNotExist(statErr), "nothing was written")
}

// gatedAnswerSink holds every comment until release closes (#387).
type gatedAnswerSink struct {
	orchestrator.WriteSink
	release chan struct{}
}

func (s gatedAnswerSink) CreateKeyedComment(ctx context.Context, issueID, identifier, key, body string) error {
	<-s.release
	return s.WriteSink.CreateKeyedComment(ctx, issueID, identifier, key, body)
}

// TestNeedsPersonRowsCarryTheAnswerState (#387): needsPersonRows copies a
// needs-person item's answer state into the server row (pending, error,
// kept answer) and leaves hidden items out.
func TestNeedsPersonRowsCarryTheAnswerState(t *testing.T) {
	rows := needsPersonRows(map[string]orchestrator.NeedsPersonItem{
		"a": {Key: "a", Identifier: "ENG-1", Kind: "product", Text: "Which name?", Answer: "Orbit.", AnswerPending: true},
		"b": {Key: "b", Identifier: "ENG-1", Kind: "owner", Text: "Who?", Answer: "Me.", AnswerError: "not posted: down",
			RaisedAt: time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)},
		"c": {Key: "c", Identifier: "ENG-1", Kind: "owner", Text: "Done", AnsweredAt: time.Now()},
	})
	require.Len(t, rows, 2)
	byKey := map[string]server.NeedsPersonRow{rows[0].Key: rows[0], rows[1].Key: rows[1]}
	assert.True(t, byKey["a"].AnswerPending)
	assert.Equal(t, "Orbit.", byKey["a"].Answer)
	assert.False(t, byKey["b"].AnswerPending)
	assert.Equal(t, "not posted: down", byKey["b"].AnswerError)
	assert.Equal(t, "Me.", byKey["b"].Answer)
}

// TestAdapterAnswerPendingIsTheServersConflict (#387): through the real
// adapter, answering an item whose answer is still being posted is
// server.ErrNeedsPersonAnswerPending (the route's 409).
func TestAdapterAnswerPendingIsTheServersConflict(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "needs_person.json"), []byte(`{"version": 1, "items": {
  "asks": {"identifier": "ENG-1", "issue_id": "issue-1", "kind": "product", "text": "Which name?", "run_id": "run-3",
    "raised_at": "2026-10-22T09:30:00Z", "source": "run_output"}}}`), 0o600))
	cfg := &config.Config{Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}, ProjectSlug: "web-app"}}
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "issue-1", Identifier: "ENG-1", Title: "Name it", State: "Todo"}},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	orch.SetNeedsPersonFile(filepath.Join(dir, "needs_person.json"))
	release := make(chan struct{})
	orch.SetWriteSink(gatedAnswerSink{WriteSink: orchestrator.NewDirectWriteSink(mt), release: release})
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = orch.Run(ctx)
	}()
	t.Cleanup(func() {
		close(release)
		cancel()
		<-runDone
	})
	ob, err := outbox.New("")
	require.NoError(t, err)
	snap := buildSnapFunc(orch, mt, cfg, "sess-1", logbuffer.New(), filepath.Join(dir, "WORKFLOW.md"), nil, ob)
	var got server.StateSnapshot
	require.Eventually(t, func() bool { got = snap(); return len(got.NeedsPerson) == 1 }, 5*time.Second, 10*time.Millisecond)
	key := got.NeedsPerson[0].Key

	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, notify: func() {}}
	require.NoError(t, adapter.AnswerNeedsPerson("ENG-1", key, "Orbit."))
	require.Eventually(t, func() bool {
		got = snap()
		return len(got.NeedsPerson) == 1 && got.NeedsPerson[0].AnswerPending
	}, 5*time.Second, 10*time.Millisecond, "the answer is being posted")
	assert.ErrorIs(t, adapter.AnswerNeedsPerson("ENG-1", key, "Orbit."), server.ErrNeedsPersonAnswerPending)
}
