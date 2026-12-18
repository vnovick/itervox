package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestIssuePRURLPicksTheLatestManagedPR (#238): an issue's PR is the
// managed PR its runs recorded most recently; other issues' PRs and an
// unknown issue give "".
func TestIssuePRURLPicksTheLatestManagedPR(t *testing.T) {
	now := time.Now()
	o := &Orchestrator{}
	o.lastSnap = State{ManagedPRs: map[string]ManagedPR{
		"https://github.com/acme/app/pull/1": {PRURL: "https://github.com/acme/app/pull/1", Identifier: "ENG-1", RecordedAt: now.Add(-time.Hour)},
		"https://github.com/acme/app/pull/2": {PRURL: "https://github.com/acme/app/pull/2", Identifier: "ENG-1", RecordedAt: now},
		"https://github.com/acme/app/pull/3": {PRURL: "https://github.com/acme/app/pull/3", Identifier: "ENG-2", RecordedAt: now.Add(time.Hour)},
	}}
	assert.Equal(t, "https://github.com/acme/app/pull/2", o.IssuePRURL("ENG-1"))
	assert.Equal(t, "https://github.com/acme/app/pull/3", o.IssuePRURL("ENG-2"))
	assert.Empty(t, o.IssuePRURL("ENG-9"))
	assert.Empty(t, o.IssuePRURL(""))
	assert.Empty(t, o.WorktreePath("ENG-1"), "no workspace manager: no path")
}

// TestWorktreePathIsAbsoluteForARelativeRoot: with a relative
// workspace.root the worktree path the daemon hands clients is absolute,
// resolved against the daemon's working directory like the registry's
// workspace_root. Before, it was served relative, and the editor refused
// to open it.
func TestWorktreePathIsAbsoluteForARelativeRoot(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cfg := &config.Config{}
	cfg.Workspace.Root = "workspaces"
	o := &Orchestrator{workspace: workspace.NewManager(cfg)}
	rel := workspace.WorkspacePath(cfg.Workspace.Root, "ENG-1")
	require.False(t, filepath.IsAbs(rel))
	require.NoError(t, os.MkdirAll(rel, 0o755))

	got := o.WorktreePath("ENG-1")
	assert.True(t, filepath.IsAbs(got), got)
	wd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(wd, rel), got)
	assert.Empty(t, o.WorktreePath("ENG-2"), "no workspace on disk: no path")
}
