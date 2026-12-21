package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/tracker"
)

// trustedWorktree is a linked worktree in a registered container, as the
// daemon's worktrees are: daemon git there names its repository. It has one
// commit and a remote, so a check that read "no repository" would see
// nothing. repo is the main checkout.
func trustedWorktree(t *testing.T) (ws, repo string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo, container := filepath.Join(root, "repo"), filepath.Join(root, "worktrees")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	gitT(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644))
	gitT(t, repo, "add", "a.txt")
	gitT(t, repo, "commit", "-q", "-m", "init")
	gitT(t, repo, "remote", "add", "origin", "git@github.com:org/r.git")
	ws = filepath.Join(container, "ENG-1")
	gitT(t, repo, "worktree", "add", "-q", "-b", "eng-1", ws, "main")
	common := filepath.Join(repo, ".git")
	gitexec.TrustWorktrees(container, func() (string, error) { return common, nil })
	_, err = gitexec.EnvironFor(ws)
	require.NoError(t, err, "the guard accepts an untouched worktree")
	return ws, repo
}

// refusedWorktree is a trustedWorktree whose daemon git the guard refuses:
// the repository turns on per-worktree settings, as `git sparse-checkout
// set` does.
func refusedWorktree(t *testing.T) string {
	t.Helper()
	ws, repo := trustedWorktree(t)
	gitT(t, repo, "config", "extensions.worktreeConfig", "true")
	_, err := gitexec.EnvironFor(ws)
	require.True(t, gitexec.Refused(err), "the guard refuses the worktree: %v", err)
	return ws
}

// gitT runs git for a fixture, with an identity.
func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)
	out, err := gitexec.Command(context.Background(), dir, args...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

// TestEvidenceGateFailsWhereGitIsRefused (C04): evidence counts only for
// the commit it names, with nothing uncommitted on top. In a worktree the
// daemon does not run git in, neither can be checked, so the evidence does
// not count; a directory that is no git work tree still has no stamp to
// check (the control).
func TestEvidenceGateFailsWhereGitIsRefused(t *testing.T) {
	rel := evidenceRelPathFor("implementer")
	body := `{"commit":"0123456789abcdef","checks":[{"name":"test","command":"make test","output":"ok","passed":true}]}`

	plain := t.TempDir()
	writeEvidence(t, plain, body)
	assert.True(t, checkEvidence(context.Background(), plain, rel, []string{"test"}, "", noChecks).ok(),
		"control: no git work tree, no stamp to check")

	ws := refusedWorktree(t)
	writeEvidence(t, ws, body)
	v := checkEvidence(context.Background(), ws, rel, []string{"test"}, "", noChecks)
	require.False(t, v.ok(), "the evidence does not count where its stamp cannot be checked")
	assert.Contains(t, v.Missing[0], "cannot be checked against the worktree")
}

// TestReviewerBranchCaptureFailsWhereGitIsRefused (C05): a read-only
// reviewer's verdict counts only when its branch is tracked. In a worktree
// the daemon does not run git in, the capture is an error (so the verdict
// counts as a block), never "untracked".
func TestReviewerBranchCaptureFailsWhereGitIsRefused(t *testing.T) {
	_, ok, err := captureReviewerBranchState(context.Background(), t.TempDir())
	require.NoError(t, err, "control: no git work tree")
	assert.False(t, ok)

	ws := refusedWorktree(t)
	_, ok, err = captureReviewerBranchState(context.Background(), ws)
	require.Error(t, err)
	assert.True(t, gitexec.Refused(err))
	assert.False(t, ok)

	_, tracked, err := reviewerBaseline(context.Background(), ws, "ENG-1", "reviewer", true)
	require.Error(t, err, "the baseline error makes the worker count the verdict as a block")
	assert.False(t, tracked)
	assert.Contains(t, reviewerBaselineUnknownReason(err), "could not be recorded")
}

// TestVerifyGateFailsWhenTheSealIsRefused: a check runs the agent's code in
// the worktree, which can change its .git. The daemon then no longer runs
// git there, so the seal cannot be compared with the tree the check ran
// on: the gate fails instead of skipping the comparison. A check that
// leaves .git alone passes (the control).
func TestVerifyGateFailsWhenTheSealIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("verify commands are bash command lines")
	}
	cfg := automationBaseCfg()
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &egressProbeRunner{}, &stubWorkspaceProvider{})
	run := verifyRun{issue: domain.Issue{ID: "id1", Identifier: "ENG-1"}, runID: "r1", profile: "implementer"}

	ws, _ := trustedWorktree(t)
	v := o.runVerifyChecks(context.Background(), ws, run, []config.VerifyCheck{{Name: "test", Run: "true", TimeoutMs: 60_000}})
	assert.True(t, v.ok(), "control: %v", v.Failed)

	ws, _ = trustedWorktree(t)
	v = o.runVerifyChecks(context.Background(), ws, run, []config.VerifyCheck{
		{Name: "test", Run: "printf 'gitdir: /nowhere\\n' > .git", TimeoutMs: 60_000},
	})
	require.False(t, v.ok(), "a seal the daemon cannot take fails the gate")
	assert.Contains(t, strings.Join(v.Failed, "\n"), "cannot be sealed")
}

// gitBreakingRunner is an agent that points its worktree's .git elsewhere
// and reports success.
type gitBreakingRunner struct{ ws string }

func (r *gitBreakingRunner) RunTurn(_ context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, _, _, _, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	if err := os.WriteFile(filepath.Join(r.ws, ".git"), []byte("gitdir: /nowhere\n"), 0o644); err != nil {
		return agent.TurnResult{Failed: true}, err
	}
	return agent.TurnResult{}, nil
}

// TestRunWhoseAgentBrokeItsWorktreeGitIsHeld: an agent that changed its
// worktree's .git during the run leaves a worktree the daemon no longer
// runs git in, so nothing after the run can be checked. The run is held
// input-required with the reason (no paths: it becomes a tracker comment),
// and the issue is not moved on.
func TestRunWhoseAgentBrokeItsWorktreeGitIsHeld(t *testing.T) {
	ws, _ := trustedWorktree(t)
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Polling.IntervalMs = 20
	cfg.Tracker.CompletionState = "Done"
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &gitBreakingRunner{ws: ws}, &stubWorkspaceProvider{path: ws})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = o.Run(ctx) }()
	defer func() { cancel(); <-done }()

	require.Eventually(t, func() bool { return o.Snapshot().InputRequiredIssues["ENG-1"] != nil },
		10*time.Second, 10*time.Millisecond, "the run is held")
	entry := o.Snapshot().InputRequiredIssues["ENG-1"]
	assert.Contains(t, entry.Context, "no longer runs git in this issue's worktree")
	assert.Contains(t, entry.Context, "does not name its own git directory")
	assert.NotContains(t, entry.Context, ws, "no local paths in what becomes a tracker comment")
	issues, err := mt.FetchIssueStatesByIDs(ctx, []string{"id1"})
	require.NoError(t, err)
	assert.Equal(t, "In Progress", issues[0].State, "not moved to the completion state")
}
