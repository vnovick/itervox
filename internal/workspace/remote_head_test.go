package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestRemoteHeadSHA (#173): the head a run left on the remote is the pushed
// commit, not an unpushed local one; an unknown branch reads as "".
func TestRemoteHeadSHA(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	ws := filepath.Join(root, "ws")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	gitIn(t, root, "init", "--bare", "-q", remote)
	gitIn(t, ws, "init", "-q", "-b", "feat")
	gitIn(t, ws, "remote", "add", "origin", remote)
	gitIn(t, ws, "config", "user.email", "test@test.com")
	gitIn(t, ws, "config", "user.name", "test")
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "one")
	gitIn(t, ws, "push", "-q", "origin", "feat")
	pushed := headOf(t, ws)

	assert.Equal(t, pushed, workspace.RemoteHeadSHA(context.Background(), ws, "feat"))
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "unpushed")
	assert.Equal(t, pushed, workspace.RemoteHeadSHA(context.Background(), ws, "feat"), "unpushed commits are not the PR head")
	assert.Empty(t, workspace.RemoteHeadSHA(context.Background(), ws, "nope"))
	assert.Empty(t, workspace.RemoteHeadSHA(context.Background(), "", "feat"))
}

func headOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := gitexec.Command(context.Background(), dir, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

// TestCommitsSinceListsTheRunsCommits (#389): LocalHeadSHA reads HEAD, and
// CommitsSince lists the commits made on HEAD's first-parent line since a
// commit, newest first and bounded — a merged branch's own commits are not
// the run's — and nothing for an unknown or malformed start.
func TestCommitsSinceListsTheRunsCommits(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ws := t.TempDir()
	ctx := context.Background()
	gitIn(t, ws, "init", "-q", "-b", "feat")
	gitIn(t, ws, "config", "user.email", "test@test.com")
	gitIn(t, ws, "config", "user.name", "test")
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "base")
	start := workspace.LocalHeadSHA(ctx, ws)
	require.Equal(t, headOf(t, ws), start)

	gitIn(t, ws, "checkout", "-q", "-b", "side")
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "side work")
	sideWork := headOf(t, ws)
	gitIn(t, ws, "checkout", "-q", "feat")
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "one")
	one := headOf(t, ws)
	gitIn(t, ws, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	merge := headOf(t, ws)
	gitIn(t, ws, "commit", "-q", "--allow-empty", "-m", "two")
	two := headOf(t, ws)

	assert.Equal(t, []string{two, merge, one}, workspace.CommitsSince(ctx, ws, start, 32),
		"newest first, first parent only: the merged branch's commit is not listed")
	assert.NotContains(t, workspace.CommitsSince(ctx, ws, start, 32), sideWork)
	assert.Equal(t, []string{two, merge}, workspace.CommitsSince(ctx, ws, start, 2), "bounded")
	assert.Empty(t, workspace.CommitsSince(ctx, ws, two, 32), "no commit since HEAD")
	assert.Nil(t, workspace.CommitsSince(ctx, ws, "", 32), "an unknown start lists nothing")
	assert.Nil(t, workspace.CommitsSince(ctx, ws, "--all", 32), "a start that is not a commit id is never passed to git")
	assert.Nil(t, workspace.CommitsSince(ctx, ws, start, 0))
	assert.Empty(t, workspace.LocalHeadSHA(ctx, t.TempDir()), "not a repository")
}
