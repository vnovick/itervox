package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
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
	assert.Zero(t, clearIdentifiers(wm, []string{"#12", "#7", "#99"}, &stdout, &stderr), "an identifier not found is not a failure")
	assert.Empty(t, stderr.String())
	assert.NoDirExists(t, ws.Path)
	assert.NoDirExists(t, legacy)
	assert.Contains(t, stdout.String(), "removed "+ws.Path)
	assert.Contains(t, stdout.String(), "removed "+legacy)
	assert.Contains(t, stdout.String(), "skip "+filepath.Join(root, "worktrees", "_99"))
	_, err = os.Stat(root)
	assert.NoError(t, err)
}

// #400: "#12" and "_12" are two issues: neither's itervox run lock holds
// the other.
func TestRunIssueLockIsPerIssue(t *testing.T) {
	dir := t.TempDir()
	a, err := lockRunIssue(dir, "#12")
	require.NoError(t, err)
	defer a()
	b, err := lockRunIssue(dir, "_12")
	require.NoError(t, err, "not #12's lock")
	defer b()
	_, err = lockRunIssue(dir, "#12")
	require.Error(t, err, "the same issue is still refused")
	assert.FileExists(t, filepath.Join(dir, ".itervox", "run", "issue-_12.lock"), "#12's lock")
	// _12's lock has its own (escaped) name; the old SanitizeKey naming gave
	// both issues issue-_12.lock.
	assert.FileExists(t, filepath.Join(dir, ".itervox", "run", "issue-___12.5F.lock"), "_12's lock")
}

// #400: clearing one issue's agent logs leaves another's that the old
// name shared alone.
func TestClearIssueSubLogsIsPerIssue(t *testing.T) {
	logDir := t.TempDir()
	cfg := &config.Config{}
	orch := orchestrator.New(cfg, tracker.NewMemoryTracker(nil, nil, nil), &agenttest.FakeRunner{}, nil)
	orch.SetAgentLogDir(logDir)
	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, notify: func() {}}
	for _, id := range []string{"#12", "_12"} {
		dir := workspace.IssueLogDir(logDir, id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte("{}\n"), 0o644))
	}
	gh, other := filepath.Join(logDir, "_12", "s.jsonl"), filepath.Join(logDir, "___12.5F", "s.jsonl")
	require.NoError(t, adapter.ClearSessionSublog("_12", "s"))
	assert.NoFileExists(t, other)
	assert.FileExists(t, gh, "#12's session is not _12's")
	require.NoError(t, os.WriteFile(other, []byte("{}\n"), 0o644))
	require.NoError(t, adapter.ClearIssueSubLogs("_12"))
	assert.NoFileExists(t, other)
	assert.FileExists(t, gh, "#12's logs are not _12's")
	require.NoError(t, adapter.ClearIssueSubLogs("#12"))
	assert.NoFileExists(t, gh)
}

// #400: `itervox clear` reports a folder it cannot look at and goes on.
func TestClearIdentifiersReportsUnreadableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Workspace.Root = root
	wm := workspace.NewManager(cfg)
	require.NoError(t, os.Chmod(root, 0))
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 1, clearIdentifiers(wm, []string{"__a b"}, &stdout, &stderr), "a folder that cannot be read fails the command")
	assert.Contains(t, stderr.String(), "itervox clear: __a b:")
	assert.Empty(t, stdout.String())
}
