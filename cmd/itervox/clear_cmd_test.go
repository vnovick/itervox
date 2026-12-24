package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// #400: `itervox clear <identifier>` removes the issue's worktree in
// worktree mode, under its folder name now and under the one an earlier
// version gave it (the identifier as is).
func TestClearIdentifiersFindsWorktrees(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		out, err := gitexec.Command(ctx, root, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	legacy := filepath.Join(root, "worktrees", "#7")
	out, err := gitexec.Command(ctx, root, "-C", root, "worktree", "add", legacy, "-b", "itervox/7").CombinedOutput()
	require.NoError(t, err, string(out))

	cfg := &config.Config{}
	cfg.Workspace.Root = root
	cfg.Workspace.Worktree = true
	wm := workspace.NewManager(cfg)
	ws, err := wm.EnsureWorkspace(ctx, "#12", "itervox/12")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "worktrees", "_12"), ws.Path)

	var stdout, stderr bytes.Buffer
	clearIdentifiers(wm, []string{"#12", "#7", "#99"}, &stdout, &stderr)
	assert.Empty(t, stderr.String())
	assert.NoDirExists(t, ws.Path)
	assert.NoDirExists(t, legacy)
	assert.Contains(t, stdout.String(), "removed "+ws.Path)
	assert.Contains(t, stdout.String(), "removed "+legacy)
	assert.Contains(t, stdout.String(), "skip "+filepath.Join(root, "worktrees", "_99"))
	_, err = os.Stat(root)
	assert.NoError(t, err)
}
