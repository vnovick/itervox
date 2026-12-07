package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

// LookupRemoteBranch tells a branch that is not on the remote ("" and no
// error) from a remote that could not be asked (an error naming why);
// RemoteBranchSHA keeps reporting "" for both.
func TestLookupRemoteBranchTellsAbsentFromUnknown(t *testing.T) {
	root := t.TempDir()
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@example.com"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@example.com"}, {"GIT_CONFIG_GLOBAL", os.DevNull}} {
		t.Setenv(kv[0], kv[1])
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitexec.Command(context.Background(), dir, args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	remote, ws := filepath.Join(root, "remote.git"), filepath.Join(root, "ws")
	git(root, "init", "-q", "--bare", "-b", "main", remote)
	git(root, "init", "-q", "-b", "main", ws)
	git(ws, "commit", "-q", "--allow-empty", "-m", "base")
	git(ws, "remote", "add", "origin", remote)
	git(ws, "push", "-q", "origin", "HEAD:refs/heads/pushed")
	ctx := context.Background()

	sha, err := LookupRemoteBranch(ctx, ws, "pushed")
	require.NoError(t, err)
	assert.Equal(t, git(ws, "rev-parse", "HEAD"), sha)

	sha, err = LookupRemoteBranch(ctx, ws, "absent")
	require.NoError(t, err, "an absent branch is known to be absent")
	assert.Empty(t, sha)

	git(ws, "remote", "set-url", "origin", filepath.Join(root, "missing.git"))
	sha, err = LookupRemoteBranch(ctx, ws, "pushed")
	require.Error(t, err, "a remote that cannot be asked is unknown, not absent")
	assert.Empty(t, sha)
	assert.Contains(t, err.Error(), "missing.git", "git's stderr names the cause")
	assert.Empty(t, RemoteBranchSHA(ctx, ws, "pushed"))
}
