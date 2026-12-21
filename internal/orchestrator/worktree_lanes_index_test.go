package orchestrator

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestWorktreeLanesNeverWritesTheIndex: the Lanes view reads a run's live
// worktree without rewriting its git index (the agent's own `git add` would
// fail on index.lock, and a read stopped at its cap would leave the lock
// behind), and a file only touched since the base (a build step, a reverted
// edit) is no change: it is not listed and puts nothing in a lane.
func TestWorktreeLanesNeverWritesTheIndex(t *testing.T) {
	root := t.TempDir()
	cfg := automationBaseCfg()
	cfg.Workspace.Root = root
	cfg.Workspace.BaseBranch = "main"
	cfg.Guardrails.Enabled = true
	cfg.Guardrails.Lanes.Human = []string{".github/**", "Makefile"}
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, workspace.NewManager(cfg))
	dir := filepath.Join(root, "ENG-1")
	write := func(name, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))
	gitRun(t, dir, "init", "-q", "-b", "main")
	gitRun(t, dir, "config", "user.email", "t@t")
	gitRun(t, dir, "config", "user.name", "t")
	write("main.go", "package main\n")
	write("Makefile", "test:\n\tgo test ./...\n")
	write(".github/workflows/ci.yml", "jobs: {}\n")
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-q", "-m", "base")
	gitRun(t, dir, "checkout", "-q", "-b", "itervox/eng-1")
	write("main.go", "package main\n\nfunc main() {}\n")
	later := time.Now().Add(time.Hour)
	for _, name := range []string{"Makefile", ".github/workflows/ci.yml"} {
		require.NoError(t, os.Chtimes(filepath.Join(dir, name), later, later))
	}
	index := filepath.Join(dir, ".git", "index")
	before, err := os.Stat(index)
	require.NoError(t, err)
	beforeBytes, err := os.ReadFile(index)
	require.NoError(t, err)

	v, err := o.WorktreeLanes(context.Background(), "ENG-1")
	require.NoError(t, err)
	paths := make([]string, 0, len(v.Files))
	for _, f := range v.Files {
		paths = append(paths, f.Path)
	}
	assert.Equal(t, []string{"main.go"}, paths)
	assert.NotEqual(t, guardrails.LaneHuman, v.Lane, "a touched Makefile or workflow is no pipeline change")
	assert.Empty(t, v.Reasons)

	after, err := os.Stat(index)
	require.NoError(t, err)
	afterBytes, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "the index was replaced: git took index.lock and renamed it over the index")
	assert.True(t, bytes.Equal(beforeBytes, afterBytes), "the index bytes changed")
	assert.NoFileExists(t, index+".lock")
}
