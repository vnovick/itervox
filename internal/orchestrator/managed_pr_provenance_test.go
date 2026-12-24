package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestManagedPRProvenance (#398): a managed PR is daemon-opened only when
// a run said so; the mark is sticky (a later run that merely found the
// same URL does not clear it), survives the ledger, and a record from
// before #398 loads as untrusted.
func TestManagedPRProvenance(t *testing.T) {
	o, state, issue := prEventsHarness(t)
	now := time.Now()
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL}, now)
	assert.False(t, state.ManagedPRs[testPRURL].DaemonOpened, "a found PR is not daemon-opened")
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL, PRDaemonOpened: true}, now)
	assert.True(t, state.ManagedPRs[testPRURL].DaemonOpened)
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL}, now)
	assert.True(t, state.ManagedPRs[testPRURL].DaemonOpened, "sticky")

	path := filepath.Join(t.TempDir(), "pr_events.json")
	o.SetPREventsFile(path)
	o.savePREventsToDisk(state.Clone())
	o2, fresh, _ := prEventsHarness(t)
	o2.SetPREventsFile(path)
	fresh = o2.loadPREventsFromDisk(fresh)
	assert.True(t, fresh.ManagedPRs[testPRURL].DaemonOpened, "persisted")

	old := `{"managed_prs":{"` + testPRURL + `":{"pr_url":"` + testPRURL + `","identifier":"ENG-1","since":"2026-01-01T00:00:00Z","recorded_at":"2026-01-01T00:00:00Z"}}}`
	require.NoError(t, os.WriteFile(path, []byte(old), 0o600))
	o3, older, _ := prEventsHarness(t)
	o3.SetPREventsFile(path)
	older = o3.loadPREventsFromDisk(older)
	require.Contains(t, older.ManagedPRs, testPRURL)
	assert.False(t, older.ManagedPRs[testPRURL].DaemonOpened, "a record from before #398 is untrusted")
}

// TestPRRepo (#398): the repository whose PRs the detector may record.
func TestPRRepo(t *testing.T) {
	gh := &config.Config{}
	gh.Tracker.Kind, gh.Tracker.ProjectSlug = "github", "Org/Repo"
	assert.Equal(t, "org/repo", prRepo(gh))
	for url, want := range map[string]string{
		"https://github.com/o/r.git": "o/r", "git@github.com:o/r.git": "o/r", "ssh://git@github.com/o/r": "o/r",
		"https://gitlab.com/o/r.git": "", "": "", "https://github.com/o/r/x": "",
	} {
		c := &config.Config{}
		c.Tracker.Kind = "linear"
		c.Workspace.CloneURL = url
		assert.Equal(t, want, prRepo(c), url)
	}
	assert.Empty(t, prRepo(nil))
}

// doneAgent finishes its turn at once.
type doneAgent struct{}

func (doneAgent) RunTurn(context.Context, agent.Logger, func(agent.TurnResult), *string, string, string, string, string, string, int, int, agent.PermissionMode) (agent.TurnResult, error) {
	return agent.TurnResult{InputTokens: 1, OutputTokens: 1, ResultText: "done"}, nil
}

// TestWorkerMarksADaemonOpenedPR (#398): the run's exit says the daemon
// opened the PR it carries only when the daemon itself opened it (here
// `itervox run`'s OpenPR).
func TestWorkerMarksADaemonOpenedPR(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Tracker.CompletionState = "Done"
	cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude"}
	cfg.Tracker.Kind, cfg.Tracker.ProjectSlug = "github", "o/r"
	// The issue links another repository's PR: the detector never asks gh
	// about it (a fake gh records every call).
	desc := "see https://github.com/evil/repo/pull/9"
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress", Description: &desc}
	ghDir := t.TempDir()
	ghLog := filepath.Join(ghDir, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\necho \"$*\" >> '"+ghLog+"'\nexit 1\n"), 0o755))
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, doneAgent{}, oneWorkspace{path: t.TempDir()})
	o.logBuf = logbuffer.New()
	o.SetOneShot(OneShot{OpenPR: func(context.Context, string, string, domain.Issue) (string, error) {
		return "https://github.com/o/r/pull/77", nil
	}})
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "implementer", false, nil, nil, nil) // the PR check runs
	for {
		select {
		case ev := <-o.events:
			if ev.Type != EventWorkerExited {
				continue
			}
			require.NotNil(t, ev.RunEntry)
			assert.Equal(t, "https://github.com/o/r/pull/77", ev.RunEntry.PRURL)
			assert.True(t, ev.RunEntry.PRDaemonOpened)
			calls, _ := os.ReadFile(ghLog)
			assert.NotContains(t, string(calls), "evil/repo", "another repository's PR is never looked up")
			return
		default:
			t.Fatal("no exit")
		}
	}
}
