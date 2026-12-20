//go:build unix

package orchestrator

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pointOutside is what an agent can do during its run: move the worktree's
// dir aside and leave a symlink to outside in its place.
func pointOutside(t *testing.T, dir, outside string) {
	t.Helper()
	require.NoError(t, os.Rename(dir, dir+".moved"))
	require.NoError(t, os.Symlink(outside, dir))
}

// TestPackSkillCleanupNeverLeavesTheWorktree: the cleanup after a run
// removes the skills it delivered inside the worktree only. An agent that
// pointed .claude at the person's own folder during the run (their
// ~/.claude, say) does not get the daemon to delete the person's skill of
// the same name there, or an empty folder beside it; what the cleanup
// cannot remove is reported.
func TestPackSkillCleanupNeverLeavesTheWorktree(t *testing.T) {
	ws := gitWorktree(t)
	outside := t.TempDir()
	theirs := filepath.Join(outside, "skills", "secfix.sarif-reading")
	require.NoError(t, os.MkdirAll(theirs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(theirs, "SKILL.md"), []byte("their own skill\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "empty"), 0o755))

	var reports []string
	cleanup, err := deliverPackSkills(t.Context(), ws, "secfix", testPack(t, allNative).SkillFiles, func(m string) { reports = append(reports, m) })
	require.NoError(t, err)
	pointOutside(t, filepath.Join(ws, ".claude"), outside)
	cleanup()

	assert.Equal(t, "their own skill\n", readFile(t, filepath.Join(theirs, "SKILL.md")), "the person's own skill is untouched")
	assert.DirExists(t, filepath.Join(outside, "empty"))
	assert.NoDirExists(t, filepath.Join(ws, ".agents", "skills", "secfix.sarif-reading"), "the other root's delivery is still removed")
	assert.NotEmpty(t, reports, "the skill it could not reach is reported")
}

// TestPackMCPCleanupNeverLeavesTheWorktree: the cleanup after a Cursor run
// removes the .cursor/mcp.json it generated, or restores the repository's,
// inside the worktree only. An agent that pointed .cursor at the person's
// own folder (their ~/.cursor) does not get the daemon to delete their
// mcp.json there, or to write the repository's copy over it.
func TestPackMCPCleanupNeverLeavesTheWorktree(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	servers, err := packMCPServers(testPack(t, allNative), nil)
	require.NoError(t, err)
	const theirs = `{"mcpServers":{"their-own":{"command":"x"}}}`

	t.Run("a generated file", func(t *testing.T) {
		ws := gitWorktree(t)
		outside := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(outside, "mcp.json"), []byte(theirs), 0o644))
		var reports []string
		restore, err := writeCursorMCP(t.Context(), testPack(t, allNative), servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err)
		pointOutside(t, filepath.Join(ws, ".cursor"), outside)
		restore()
		assert.Equal(t, theirs, readFile(t, filepath.Join(outside, "mcp.json")), "the person's own mcp.json is not deleted")
		assert.NotEmpty(t, reports)
	})
	t.Run("the repository's file", func(t *testing.T) {
		ws, _, rp := cursorRepoRig(t)
		outside := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(outside, "mcp.json"), []byte(theirs), 0o644))
		var reports []string
		restore, err := writeCursorMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err)
		pointOutside(t, filepath.Join(ws, ".cursor"), outside)
		restore()
		assert.Equal(t, theirs, readFile(t, filepath.Join(outside, "mcp.json")), "the repository's copy is not written over the person's file")
		assert.NotEmpty(t, reports)
	})
}

// TestPackMCPLeftoverCheckNeverBlocksOnAFIFO: deciding whether a
// .cursor/mcp.json is a leftover of ours reads its marker; a FIFO an
// earlier run left there is no marker, read at once (opening it would wait
// for a writer forever and hang the run before it starts).
func TestPackMCPLeftoverCheckNeverBlocksOnAFIFO(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	servers, err := packMCPServers(testPack(t, allNative), nil)
	require.NoError(t, err)
	ws := gitWorktree(t)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".cursor", "mcp.json"), []byte(`{"mcpServers":{}}`), 0o644))
	marker := filepath.Join(ws, filepath.FromSlash(cursorMCPMarker))
	require.NoError(t, syscall.Mkfifo(marker, 0o644))
	withinDeadline(t, 5*time.Second, "the leftover check", func() { openFIFOWriter(marker) }, func() {
		_, err := writeCursorMCP(t.Context(), testPack(t, allNative), servers, ws, func(string) {})
		assert.ErrorIs(t, err, errCursorRepoMCP, "not a leftover of ours: the repository's file, refused")
	})
}

// TestPackMCPMarkerIsNeverWrittenThrough: a .cursor/.itervox-pack-mcp that
// an earlier run's agent left as a symlink to the person's file is
// replaced by the next run's marker, never written through: the file it
// pointed at keeps its content.
func TestPackMCPMarkerIsNeverWrittenThrough(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	servers, err := packMCPServers(testPack(t, allNative), nil)
	require.NoError(t, err)
	ws := gitWorktree(t)
	theirs := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(theirs, []byte("their notes\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755))
	marker := filepath.Join(ws, filepath.FromSlash(cursorMCPMarker))
	require.NoError(t, os.Symlink(theirs, marker))

	restore, err := writeCursorMCP(t.Context(), testPack(t, allNative), servers, ws, func(m string) { t.Error(m) })
	require.NoError(t, err)
	assert.Equal(t, "their notes\n", readFile(t, theirs), "the marker is not written into the person's file")
	info, err := os.Lstat(marker)
	require.NoError(t, err)
	assert.True(t, info.Mode().IsRegular(), "the symlink was replaced by the run's marker")
	restore()
	assert.Equal(t, "their notes\n", readFile(t, theirs))
	assert.NoFileExists(t, marker)
}
