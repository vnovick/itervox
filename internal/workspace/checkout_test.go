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

// checkoutRig is a bare remote and a clone of it on main.
func checkoutRig(t *testing.T) (remote, clone string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir()) // macOS: /var -> /private/var
	require.NoError(t, err)
	remote, clone = filepath.Join(root, "remote.git"), filepath.Join(root, "clone")
	git(t, root, "init", "-q", "--bare", "-b", "main", remote)
	git(t, root, "init", "-q", "-b", "main", clone)
	for _, kv := range [][2]string{{"user.name", "T"}, {"user.email", "t@example.invalid"}, {"commit.gpgsign", "false"}} {
		git(t, clone, "config", kv[0], kv[1])
	}
	writeFile(t, clone, "README.md", "x\n")
	git(t, clone, "add", "README.md")
	git(t, clone, "commit", "-q", "-m", "base")
	git(t, clone, "remote", "add", "origin", remote)
	git(t, clone, "push", "-q", "origin", "main")
	return remote, clone
}

// #252: in place, the issue branch is created in the checkout; a fresh
// checkout continues the branch a previous run pushed; nothing is ever
// removed.
func TestCheckoutProviderInPlaceContinuesOriginBranch(t *testing.T) {
	ctx := context.Background()
	remote, clone := checkoutRig(t)
	p := &workspace.CheckoutProvider{Dir: clone}

	ws, err := p.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err)
	assert.Equal(t, clone, ws.Path)
	assert.False(t, ws.CreatedNow, "the checkout was not created by itervox")
	assert.Equal(t, "itervox/eng-1", workspace.GetCurrentBranch(ctx, clone))
	writeFile(t, clone, "work.txt", "w\n")
	git(t, clone, "add", "work.txt")
	git(t, clone, "commit", "-q", "-m", "work")
	_, err = p.EnsureWorkspace(ctx, "ENG-1", "main")
	require.Error(t, err, "never works on a default branch")

	// A CI checkout holds only its own branch (actions/checkout fetches one
	// ref): cloned before the push, it has no origin/itervox/eng-1, so only
	// fetchBranch can bring what the previous run pushed.
	fresh := filepath.Join(filepath.Dir(clone), "fresh")
	git(t, filepath.Dir(clone), "clone", "-q", "--single-branch", "-b", "main", remote, fresh)
	git(t, clone, "push", "-q", "origin", "itervox/eng-1")
	assert.Empty(t, strings.TrimSpace(gitMayFail(fresh, "rev-parse", "--verify", "-q", "refs/remotes/origin/itervox/eng-1")), "the checkout does not have the pushed branch yet")
	p2 := &workspace.CheckoutProvider{Dir: fresh}
	_, err = p2.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(fresh, "work.txt"), "continued from origin's branch")
	require.NoError(t, p2.RemoveWorkspace(ctx, "ENG-1", "itervox/eng-1"))
	assert.DirExists(t, fresh)

	// The worktree variant of the origin-only path continues it too.
	wt := filepath.Join(filepath.Dir(clone), "fresh-wt")
	git(t, filepath.Dir(clone), "clone", "-q", "--single-branch", "-b", "main", remote, wt)
	p3 := &workspace.CheckoutProvider{Dir: wt, Worktree: true}
	ws3, err := p3.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(ws3.Path, "work.txt"), "the worktree continued from origin's branch")

	// A branch origin does not have is new, not an error.
	_, err = p3.EnsureWorkspace(ctx, "ENG-2", "itervox/eng-2")
	require.NoError(t, err)
}

// TestCheckoutProviderFetchFailureIsAnError: when origin cannot be asked
// (gone, unreachable), EnsureWorkspace fails with git's own message instead
// of silently starting from a stale copy; a checkout with no origin at all
// just starts the branch.
func TestCheckoutProviderFetchFailureIsAnError(t *testing.T) {
	ctx := context.Background()
	remote, clone := checkoutRig(t)
	require.NoError(t, os.Rename(remote, remote+".gone"))
	_, err := (&workspace.CheckoutProvider{Dir: clone}).EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workspace: ask origin for itervox/eng-1")
	assert.Contains(t, err.Error(), "remote.git", "git's message names the remote")
	assert.Equal(t, "main", workspace.GetCurrentBranch(ctx, clone), "nothing was checked out")

	git(t, clone, "remote", "remove", "origin")
	_, err = (&workspace.CheckoutProvider{Dir: clone}).EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err, "no origin: nothing pushed to continue from")
	assert.Equal(t, "itervox/eng-1", workspace.GetCurrentBranch(ctx, clone))
}

// TestCheckoutRootKeepsGitsError: a directory outside any checkout fails
// with git's own message, and a cancelled context is not reported as "not
// a checkout".
func TestCheckoutRootKeepsGitsError(t *testing.T) {
	outside := t.TempDir()
	_, err := workspace.CheckoutRoot(context.Background(), outside)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git rev-parse --show-toplevel")
	assert.Contains(t, strings.ToLower(err.Error()), "not a git repository", "git's stderr is kept")

	_, clone := checkoutRig(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = workspace.CheckoutRoot(cancelled, clone)
	require.Error(t, err)
	// S2: the clone is a real checkout, so "not a git repository" could
	// never appear; what matters is that the cancellation is the cause.
	assert.ErrorIs(t, err, context.Canceled, "the cancellation is kept as the cause")
}

// #252: --worktree puts the issue branch in a worktree under .itervox/run,
// which ExcludeRunDir keeps out of `git status`.
func TestCheckoutProviderWorktreeIsExcludedFromStatus(t *testing.T) {
	ctx := context.Background()
	_, clone := checkoutRig(t)
	require.NoError(t, workspace.ExcludeRunDir(ctx, clone))
	require.NoError(t, workspace.ExcludeRunDir(ctx, clone), "idempotent")
	p := &workspace.CheckoutProvider{Dir: clone, Worktree: true}

	ws, err := p.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err)
	assert.True(t, ws.CreatedNow)
	assert.Equal(t, filepath.Join(clone, ".itervox", "run", "worktrees", "ENG-1"), ws.Path)
	assert.Equal(t, "itervox/eng-1", workspace.GetCurrentBranch(ctx, ws.Path))
	assert.Equal(t, "main", workspace.GetCurrentBranch(ctx, clone), "the checkout keeps its branch")
	assert.Empty(t, strings.TrimSpace(git(t, clone, "status", "--porcelain")))
	again, err := p.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err)
	assert.False(t, again.CreatedNow, "reused")

	exclude, err := os.ReadFile(filepath.Join(clone, ".git", "info", "exclude"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(exclude), "/.itervox/run/"))
	// From a subdirectory and from the issue's worktree, not the root
	// itself: CheckoutRoot must resolve, not echo its input.
	sub := filepath.Join(clone, "a", "b")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	root, err := workspace.CheckoutRoot(ctx, sub)
	require.NoError(t, err)
	assert.Equal(t, clone, root)
	root, err = workspace.CheckoutRoot(ctx, filepath.Join(ws.Path, "."))
	require.NoError(t, err)
	assert.Equal(t, ws.Path, root, "a worktree is its own checkout root")
}

// gitMayFail runs git and returns its output whatever the exit status.
func gitMayFail(dir string, args ...string) string {
	out, _ := gitexec.Command(context.Background(), dir, args...).CombinedOutput()
	return string(out)
}
