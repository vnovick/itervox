package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/filelock"
	"github.com/vnovick/itervox/internal/guardrails"
)

// TestPackSkillCleanupFailuresAreReported (C3): a delivered skill folder
// the cleanup cannot remove is reported, never dropped.
func TestPackSkillCleanupFailuresAreReported(t *testing.T) {
	ws := gitWorktree(t)
	var reports []string
	cleanup, err := deliverPackSkills(t.Context(), ws, "secfix", testPack(t, allNative).SkillFiles, func(m string) { reports = append(reports, m) })
	require.NoError(t, err)
	// .claude/skills becomes a file: removing the folder under it fails
	// (ENOTDIR), whoever runs the test.
	root := filepath.Join(ws, ".claude", "skills")
	require.NoError(t, os.Rename(root, root+".moved"))
	require.NoError(t, os.WriteFile(root, []byte("x"), 0o644))
	cleanup()
	require.NotEmpty(t, reports)
	assert.Contains(t, reports[0], "could not remove the delivered skill")
	assert.Contains(t, reports[0], "secfix.sarif-reading")
}

// TestLeftoverCursorMCPIsReplacedNotRefused (C4): a .cursor/mcp.json an
// earlier run generated and could not remove (its marker still matches)
// is not taken for the repository's file: the next run replaces it and
// its cleanup removes both. A generated file the cleanup cannot remove is
// reported.
func TestLeftoverCursorMCPIsReplacedNotRefused(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	servers, err := packMCPServers(testPack(t, allNative), nil)
	require.NoError(t, err)
	rp := testPack(t, allNative) // no cursor_approve_repo_mcps

	t.Run("a failed removal is reported and the leftover is replaced", func(t *testing.T) {
		ws := gitWorktree(t)
		var reports []string
		restore, err := writeCursorMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err)
		target := filepath.Join(ws, ".cursor", "mcp.json")
		generated := readFile(t, target)
		// Make the removal fail: the file becomes a non-empty directory
		// for the cleanup, then the generated file comes back.
		require.NoError(t, os.Rename(target, target+".keep"))
		require.NoError(t, os.MkdirAll(filepath.Join(target, "x"), 0o755))
		restore()
		require.Len(t, reports, 1)
		assert.Contains(t, reports[0], "could not remove the generated .cursor/mcp.json")
		require.NoError(t, os.RemoveAll(target))
		require.NoError(t, os.Rename(target+".keep", target))
		assert.FileExists(t, filepath.Join(ws, filepath.FromSlash(cursorMCPMarker)), "the marker stays with the file")

		// The next run: not refused as the repository's file.
		assert.NoError(t, CursorRepoMCPRefusal(ws, rp), "doctor does not report the leftover either")
		reports = nil
		restore, err = writeCursorMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err, "a leftover of ours is replaced, not refused")
		assert.Equal(t, generated, readFile(t, target))
		restore()
		assert.Empty(t, reports)
		assert.NoFileExists(t, target)
		assert.NoFileExists(t, filepath.Join(ws, filepath.FromSlash(cursorMCPMarker)))
		assert.Empty(t, gitStatus(t, ws))
	})
	t.Run("a file edited since is the repository's again", func(t *testing.T) {
		ws := gitWorktree(t)
		require.NoError(t, os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(ws, filepath.FromSlash(cursorMCPMarker)), []byte("deadbeef\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(ws, ".cursor", "mcp.json"), []byte(`{"mcpServers":{}}`), 0o644))
		_, err := writeCursorMCP(t.Context(), rp, servers, ws, func(string) {})
		require.ErrorIs(t, err, errCursorRepoMCP)
	})
}

// TestPatchOutRunUnsetIsTheWorkersStripRule (S4): doctor's prediction of
// what a push: daemon run loses is the worker's strip list
// (patchOutStripEnv) through guardrails.PatchOutUnset, and nothing for a
// run that is not patches only or runs without guardrails.
func TestPatchOutRunUnsetIsTheWorkersStripRule(t *testing.T) {
	t.Setenv("MY_TRACKER_KEY", "lin_api_secret123")
	cfg := automationBaseCfg()
	cfg.Tracker.APIKey = "lin_api_secret123"
	cfg.Guardrails.Enabled = true
	cfg.Agent.Push = config.PushDaemon
	o := &Orchestrator{cfg: cfg}
	got := PatchOutRunUnset(cfg, config.AgentProfile{})
	assert.Equal(t, guardrails.PatchOutUnset(o.patchOutStripEnv()), got)
	assert.Contains(t, got, "MY_TRACKER_KEY")
	assert.Contains(t, got, "GITHUB_TOKEN")
	cfg.Guardrails.Enabled = false
	assert.Nil(t, PatchOutRunUnset(cfg, config.AgentProfile{}))
	cfg.Guardrails.Enabled = true
	assert.Nil(t, PatchOutRunUnset(cfg, config.AgentProfile{Push: config.PushAgent}))
}

// TestStalePackMCPDirsAreSwept (S6): the janitor removes only an old
// itervox-mcp-* dir holding nothing but a run's files whose lock no
// process holds; a live run's, a young, a foreign or an unprefixed dir
// stays.
func TestStalePackMCPDirsAreSwept(t *testing.T) {
	base := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	mk := func(name string, files ...string) string {
		d := filepath.Join(base, name)
		require.NoError(t, os.MkdirAll(d, 0o700))
		for _, f := range files {
			require.NoError(t, os.WriteFile(filepath.Join(d, f), []byte("{}"), 0o600))
		}
		require.NoError(t, os.Chtimes(d, old, old))
		return d
	}
	stale := mk("itervox-mcp-stale", packMCPConfigName, packMCPLockName)
	live := mk("itervox-mcp-live", packMCPConfigName)
	unlock, err := filelock.Acquire(filepath.Join(live, packMCPLockName), time.Now())
	require.NoError(t, err)
	defer unlock()
	require.NoError(t, os.Chtimes(live, old, old))
	foreign := mk("itervox-mcp-foreign", packMCPConfigName, "notes.txt")
	other := mk("something-else", packMCPConfigName)
	young := filepath.Join(base, "itervox-mcp-young")
	require.NoError(t, os.MkdirAll(young, 0o700))

	removed := sweepStalePackMCPDirs(base, time.Now())
	assert.Equal(t, []string{stale}, removed)
	assert.NoDirExists(t, stale)
	for _, d := range []string{live, foreign, other, young} {
		assert.DirExists(t, d)
	}
}

// TestPackMCPTempDirIsLockedForTheRun (S6): a run's dir is locked until
// its release, which removes it.
func TestPackMCPTempDirIsLockedForTheRun(t *testing.T) {
	base := t.TempDir()
	dir, release, err := makePackMCPTempDir(base)
	require.NoError(t, err)
	_, err = filelock.Acquire(filepath.Join(dir, packMCPLockName), time.Now())
	if err == nil {
		t.Skip("no cross-process lock on this platform")
	}
	assert.ErrorIs(t, err, filelock.ErrLocked)
	require.NoError(t, release())
	assert.NoDirExists(t, dir)
}
