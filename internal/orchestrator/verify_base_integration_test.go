package orchestrator_test

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
)

// runBaseVerifyWorker dispatches ENG-1 once with the verify check run, in a
// repository whose main has one commit and whose feat branch is checked out
// on it; the agent commits main.go on feat. It returns once the run held the
// issue.
func runBaseVerifyWorker(t *testing.T, run string) (*orchestrator.Orchestrator, *tracker.MemoryTracker) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("verify commands are sh command lines")
	}
	ws := t.TempDir()
	remote := filepath.Join(t.TempDir(), "remote.git")
	require.NoError(t, gitexec.Command(context.Background(), filepath.Dir(remote), "init", "-q", "--bare", "-b", "main", remote).Run())
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "t@t"},
		{"config", "user.name", "t"},
		{"commit", "-q", "--allow-empty", "-m", "base"},
		{"remote", "add", "origin", remote}, // the base is read from the remote
		{"push", "-q", "origin", "main"},
		{"checkout", "-q", "-b", "feat"},
	} {
		out, err := gitexec.Command(context.Background(), ws, args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	cfg := baseConfig()
	cfg.Polling.IntervalMs = 20
	cfg.Agent.MaxTurns = 1
	cfg.Tracker.CompletionState = "Done"
	cfg.Workspace.CloneURL = remote // #390: the base rerun reads its base there
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"implementer": {Command: "claude", Instructions: "Implement it.",
			Verify: []config.VerifyCheck{{Name: "test", Run: run, TimeoutMs: 60_000}}},
	}
	mt := tracker.NewMemoryTracker([]domain.Issue{makeIssue("id1", "ENG-1", "In Progress", nil, nil)},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &evidenceRunner{gitCommit: true}, &recordingWorkspaceProvider{path: ws})
	orch.SetIssueProfile("ENG-1", "implementer")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	go orch.Run(ctx) //nolint:errcheck
	require.Eventually(t, func() bool {
		_, held := orch.Snapshot().InputRequiredIssues["ENG-1"]
		return held && len(orch.RunHistory()) > 0
	}, 12*time.Second, 20*time.Millisecond, "the failed check holds the run")
	return orch, mt
}

// TestVerifyCheckRedOnTheBaseHoldsTheRunAsBlockedOnItsBase (#390,
// acceptance 5): a verify check that also fails on the merge base holds the
// run as blocked on its base instead of failing it as the agent's; a check
// the run broke is held as before.
func TestVerifyCheckRedOnTheBaseHoldsTheRunAsBlockedOnItsBase(t *testing.T) {
	t.Run("red on the base too", func(t *testing.T) {
		orch, mt := runBaseVerifyWorker(t, "echo 'FAIL base' && exit 3")
		entry := orch.Snapshot().InputRequiredIssues["ENG-1"]
		require.NotNil(t, entry)
		assert.Contains(t, entry.Context, "Blocked on its base")
		assert.Contains(t, entry.Context, "`test` exited with code 3")
		assert.Equal(t, orchestrator.FaultCauseBaseRed, entry.FaultCause)
		hist := orch.RunHistory()
		rec := hist[len(hist)-1]
		assert.Equal(t, "input_required", rec.Status, "held, not failed")
		assert.Equal(t, orchestrator.FaultExogenous, rec.FaultClass)
		assert.Equal(t, orchestrator.FaultCauseBaseRed, rec.FaultCause)
		assert.Equal(t, "In Progress", issueState(t, mt))
	})
	t.Run("broken by the run", func(t *testing.T) {
		// Fails once main.go exists: the agent's own commit broke it.
		orch, _ := runBaseVerifyWorker(t, "test ! -f main.go")
		entry := orch.Snapshot().InputRequiredIssues["ENG-1"]
		require.NotNil(t, entry)
		assert.Contains(t, entry.Context, "Signed checks failed (verify)")
		assert.NotContains(t, entry.Context, "Blocked on its base")
		assert.Empty(t, entry.FaultCause)
		hist := orch.RunHistory()
		assert.Empty(t, hist[len(hist)-1].FaultClass, "the run's own hold carries no fault class")
	})
}
