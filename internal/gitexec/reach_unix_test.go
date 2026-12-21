//go:build unix

package gitexec

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepositoryInReach: a folder an agent may write is refused when it
// holds a .git (a full checkout, or a .git file naming a git directory),
// is a git directory or inside one, or holds the repository of a
// registered worktrees container; the top of a registered worktree, a
// folder inside a checkout and the container itself are not. Only the
// containers whose repository the folder may hold are resolved, and one
// that cannot be resolved fails the check closed.
func TestRepositoryInReach(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	base := filepath.Dir(f.marker)
	root := filepath.Dir(f.container)

	unregistered := filepath.Join(base, "linked")
	gitIn(t, f.src, "worktree", "add", "-q", "--detach", unregistered)
	nested := filepath.Join(f.wt1, "vendored")
	gitIn(t, base, "init", "-q", nested) // from outside: inside, the guard names the worktree's repository
	sub := filepath.Join(f.src, "pkg")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	linkToCheckout := filepath.Join(base, "via-link")
	require.NoError(t, os.Symlink(f.src, linkToCheckout))

	for _, c := range []struct {
		name, dir, why string
	}{
		{"a full checkout", f.src, "it is a git checkout"},
		{"a checkout reached through a symlink", linkToCheckout, "it is a git checkout"},
		{"a linked worktree no container registers", unregistered, "it is a git checkout"},
		{"a repository inside a registered worktree", nested, "it is a git checkout"},
		{"a checkout's git directory", filepath.Join(f.src, ".git"), "it is inside the git directory " + filepath.Join(f.src, ".git")},
		{"a folder inside a git directory", filepath.Join(f.src, ".git", "hooks"), "it is inside the git directory " + filepath.Join(f.src, ".git")},
		{"a bare repository", f.bare, "it is inside the git directory " + f.bare},
		{"the folder that holds the worktrees' repository", root, "it holds " + f.bare + ", the repository of Itervox's worktrees"},
		{"a folder above it", base, "it holds " + f.bare + ", the repository of Itervox's worktrees"},
		{"a registered worktree", f.wt1, ""},
		{"a folder inside a registered worktree", filepath.Join(f.wt1, "vendored", ".."), ""},
		{"a folder inside a checkout", sub, ""},
		{"the worktrees container", f.container, ""},
		{"a folder that holds no repository", t.TempDir(), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			why, err := RepositoryInReach(c.dir)
			require.NoError(t, err)
			assert.Equal(t, c.why, why)
		})
	}

	t.Run("a container whose repository may be in the folder is resolved, and fails closed", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "ws")
		require.NoError(t, os.MkdirAll(parent, 0o755))
		var calls atomic.Int32
		TrustWorktrees(filepath.Join(parent, "worktrees"), func() (string, error) {
			calls.Add(1)
			return "", errors.New("not a git repository")
		})
		_, err := RepositoryInReach(filepath.Dir(parent))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a git repository")
		assert.EqualValues(t, 1, calls.Load())

		why, err := RepositoryInReach(t.TempDir())
		require.NoError(t, err, "a container elsewhere is not resolved")
		assert.Empty(t, why)
		assert.EqualValues(t, 1, calls.Load())
	})
}

// TestPinnedWorktree: only the top of a worktree in a registered worktrees
// container is pinned; not a folder inside it, not the container, not a
// worktree no container registers.
func TestPinnedWorktree(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	assert.True(t, PinnedWorktree(f.wt1))
	require.NoError(t, os.MkdirAll(filepath.Join(f.wt1, "web"), 0o755))
	assert.False(t, PinnedWorktree(filepath.Join(f.wt1, "web")))
	assert.False(t, PinnedWorktree(f.container))
	assert.False(t, PinnedWorktree(f.src))

	AgentDirectories(filepath.Join(filepath.Dir(f.marker), "dirs"))
	assert.False(t, PinnedWorktree(filepath.Join(filepath.Dir(f.marker), "dirs", "ENG-1")),
		"a plain directory's repository is the agent's own: never pinned")
}
