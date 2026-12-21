package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
)

// TestHookBranchFollowsTheWorkspace (#377): in worktree mode a hook is told
// the worktree's branch; in directory mode the branch the workspace is on,
// and none while that is still the default branch.
func TestHookBranchFollowsTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		out, err := gitexec.Command(context.Background(), dir, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	o := &Orchestrator{cfg: &config.Config{}}
	ctx := context.Background()
	assert.Empty(t, o.hookBranch(ctx, dir, "itervox/eng-1"), "directory mode on the default branch: none yet")
	git("checkout", "-q", "-b", "eng-1-fix")
	assert.Equal(t, "eng-1-fix", o.hookBranch(ctx, dir, "itervox/eng-1"), "directory mode: the branch the agent made")
	assert.Empty(t, o.hookBranch(ctx, "", "itervox/eng-1"), "no workspace")
	o.cfg.Workspace.Worktree = true
	assert.Equal(t, "itervox/eng-1", o.hookBranch(ctx, dir, "itervox/eng-1"), "worktree mode: the worktree's branch")
}
