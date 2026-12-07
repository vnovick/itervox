package main

import (
	"context"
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

// TestIssueTitlesForNeedsYou: the "Needs you" lane names an issue by the
// title its running row or run history carries, the running row winning.
func TestIssueTitlesForNeedsYou(t *testing.T) {
	got := issueTitles(
		[]server.RunningRow{{Identifier: "ENG-1", Title: "Live title"}, {Identifier: "ENG-3"}},
		[]server.HistoryRow{{Identifier: "ENG-1", Title: "Old title"}, {Identifier: "ENG-2", Title: "Past run"}},
	)
	assert.Equal(t, map[string]string{"ENG-1": "Live title", "ENG-2": "Past run"}, got)

	lane := server.BuildNeedsYou([]server.InputRequiredRow{{Identifier: "ENG-2", State: "input_required", Context: "Q?",
		QueuedAt: "2026-10-22T10:00:00Z"}}, got, "web-app")
	assert.Equal(t, "Past run", lane[0].Title)
}

// TestSnapshotCarriesNeedsYouLane: the daemon's own snapshot (buildSnapFunc,
// the one producer of StateSnapshot.NeedsYou) fills the lane from the
// orchestrator's waiting questions, oldest first, each with the title the
// run history carries and the daemon's project name.
func TestSnapshotCarriesNeedsYouLane(t *testing.T) {
	dir := t.TempDir()
	historyFile := filepath.Join(dir, "history.json")
	require.NoError(t, os.WriteFile(historyFile, []byte(`[{"Identifier":"ENG-2","Title":"Past run","Status":"failed",`+
		`"StartedAt":"2026-10-22T09:00:00Z","FinishedAt":"2026-10-22T09:30:00Z"}]`), 0o644))
	irFile := filepath.Join(dir, "input_required.json")
	require.NoError(t, os.WriteFile(irFile, []byte(`{
  "awaiting": {
    "ENG-2": {"issue_id": "issue-2", "identifier": "ENG-2", "session_id": "s2", "context": "Which database?\nmore",
      "backend": "claude", "command": "claude", "queued_at": "2026-10-22T11:00:00Z"},
    "ENG-1": {"issue_id": "issue-1", "identifier": "ENG-1", "session_id": "s1", "context": "Ship it?",
      "backend": "claude", "command": "claude", "queued_at": "2026-10-22T10:00:00Z"}
  }
}`), 0o644))

	cfg := &config.Config{Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}, ProjectSlug: "web-app"}}
	mt := tracker.NewMemoryTracker([]domain.Issue{
		{ID: "issue-1", Identifier: "ENG-1", Title: "Ship", State: "Todo"},
		{ID: "issue-2", Identifier: "ENG-2", Title: "Database", State: "Todo"},
	}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	orch.SetHistoryFile(historyFile)
	orch.SetInputRequiredFile(irFile)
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
		return len(got.InputRequired) == 2 && len(got.History) == 1
	}, 5*time.Second, 10*time.Millisecond, "the fixture loaded")
	assert.Equal(t, []server.NeedsYouRow{
		{Kind: server.NeedsYouQuestion, Identifier: "ENG-1", Project: "web-app", SessionID: "s1", Summary: "Ship it?",
			WaitingSince: "2026-10-22T10:00:00Z"},
		{Kind: server.NeedsYouQuestion, Identifier: "ENG-2", Title: "Past run", Project: "web-app", SessionID: "s2",
			Summary: "Which database?", WaitingSince: "2026-10-22T11:00:00Z"},
	}, got.NeedsYou)
}
