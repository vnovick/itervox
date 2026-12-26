package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/tracker"
)

// prHeadsRunner is a fake agent whose one turn commits and pushes twice on
// the run's pull request branch, as an agent fixing a PR does, and then
// fails. It records the commits it pushed.
type prHeadsRunner struct {
	branch string
	mu     sync.Mutex
	pushed []string
}

func (r *prHeadsRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, _, workspacePath, _, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	for _, msg := range []string{"fix one", "fix two"} {
		for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", msg}, {"push", "-q", "origin", r.branch}} {
			if out, err := gitexec.Command(ctx, workspacePath, args...).CombinedOutput(); err != nil {
				return agent.TurnResult{}, fmt.Errorf("git %v: %w: %s", args, err, out)
			}
		}
		head, err := gitexec.Command(ctx, workspacePath, "rev-parse", "HEAD").Output()
		if err != nil {
			return agent.TurnResult{}, err
		}
		r.mu.Lock()
		r.pushed = append(r.pushed, strings.TrimSpace(string(head)))
		r.mu.Unlock()
	}
	return agent.TurnResult{}, errors.New("the agent gave up after pushing")
}

// TestRunExitCarriesPRHeadsTheWorkerMeasured (#389): with pr_lanes
// configured, a run measures its branch before the first turn, and its exit
// — here a FAILED one, which never carried a head before — carries what the
// worker measured: the pull request it continues, the head before the run,
// the head the run left on the remote and the commits the run made, newest
// first. A run that did not look for its pull request (a forced
// re-analysis, an input-required resume) is measured too, with no pull
// request named. A failed exit still carries no PRURL (managed PRs and
// history are unchanged). Without pr_lanes nothing is measured: a project
// with no lanes runs exactly as before.
func TestRunExitCarriesPRHeadsTheWorkerMeasured(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir()) // no user rules or memory files
	const prURL = "https://github.com/acme/app/pull/77"
	const branch = "itervox/eng-1"
	// A fake gh: the issue's open pull request, on its own branch.
	ghDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte(`#!/bin/sh
case "$*" in
  "pr view `+prURL+` --json state,headRefName,body,isDraft,title,isCrossRepository") echo '{"state":"OPEN","headRefName":"`+branch+`","title":"ENG-1: fix","body":"","isDraft":false}' ;;
esac
`), 0o755))
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, tc := range []struct{ lanes, detectPR bool }{{true, true}, {true, false}, {false, true}} {
		lanes := tc.lanes
		// The pull request's branch on a remote, checked out in the run's worktree.
		root := t.TempDir()
		remote, ws := filepath.Join(root, "remote.git"), filepath.Join(root, "ws")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		gitRun(t, root, "init", "--bare", "-q", remote)
		gitRun(t, ws, "init", "-q", "-b", branch)
		gitRun(t, ws, "config", "user.email", "agent@test")
		gitRun(t, ws, "config", "user.name", "agent")
		gitRun(t, ws, "remote", "add", "origin", remote)
		gitRun(t, ws, "commit", "-q", "--allow-empty", "-m", "the PR so far")
		gitRun(t, ws, "push", "-q", "origin", branch)
		before := gitRun(t, ws, "rev-parse", "HEAD")

		cfg := automationBaseCfg()
		cfg.WorkflowPath = githubWorkflowPathIn(t, "acme/app") // the PR links are this repository's (#398)
		cfg.Agent.MaxTurns = 1
		if lanes {
			cfg.PRLanes = []config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"check-done"},
				Concurrency: config.PRLaneConcurrencyPerPR, OnCap: config.PRLaneOnCapNeedsPerson}}
		}
		desc := "Continue " + prURL
		issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress", Description: &desc}
		mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
		runner := &prHeadsRunner{branch: branch}
		o := New(cfg, mt, runner, &stubWorkspaceProvider{path: ws})
		o.events = make(chan OrchestratorEvent, 64)
		o.workersWg.Add(issue.Identifier)
		runCtx := context.WithValue(t.Context(), runHandleKey{}, &runHandle{id: "run-heads-1"})
		o.runWorker(runCtx, issue, 0, "", "claude", "claude", "", !tc.detectPR, nil, nil, nil)

		var exit *RunEntry
		for len(o.events) > 0 {
			if ev := <-o.events; ev.Type == EventWorkerExited {
				exit = ev.RunEntry
			}
		}
		require.NotNil(t, exit, "%+v: the run exited", tc)
		require.Len(t, runner.pushed, 2, "%+v: the agent pushed twice", tc)
		assert.Equal(t, TerminalFailed, exit.TerminalReason, "%+v", tc)
		assert.Empty(t, exit.PRURL, "%+v: a failed exit carries no PRURL, as before", tc)
		if !lanes {
			assert.Empty(t, exit.HeadPRURL, "no lanes: nothing measured")
			assert.Empty(t, exit.StartHeadSHA)
			assert.Empty(t, exit.HeadSHA)
			assert.Empty(t, exit.OwnHeads)
			continue
		}
		if tc.detectPR {
			assert.Equal(t, prURL, exit.HeadPRURL, "the pull request the heads are about")
		} else {
			assert.Empty(t, exit.HeadPRURL, "a run that did not look for its PR names none")
		}
		assert.Equal(t, before, exit.StartHeadSHA, "the head before the first turn")
		assert.Equal(t, runner.pushed[1], exit.HeadSHA, "the head the failed run left on the remote")
		assert.Equal(t, []string{runner.pushed[1], runner.pushed[0]}, exit.OwnHeads, "the run's commits, newest first")
	}
}
