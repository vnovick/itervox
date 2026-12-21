package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/gitexec"
)

// ompNative is a pack that lists omp.
var ompNative = map[string]string{"claude": "native", "omp": "native"}

// TestPackRunOnOmp (packs §5.3): without a repository .omp/mcp.json an omp
// run gets one (mcpServers, env values as ${NAME}, excluded from git), no
// approval flag (omp needs none), the skills in both roots; everything is
// removed after the run.
func TestPackRunOnOmp(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	var statusDuring string
	runner, exit := runPackWorker(t, t.Context(), testPack(t, ompNative), "omp", "omp", ws, "", func(context.Context) (agent.TurnResult, error) {
		statusDuring = gitStatus(t, ws)
		return agent.TurnResult{ResultText: "done"}, nil
	})
	require.Len(t, runner.turns, 1)
	require.NotNil(t, exit)
	assert.Equal(t, TerminalSucceeded, exit.TerminalReason)
	assert.Equal(t, "omp", runner.turns[0].command, "omp loads project MCP files without an approval flag")
	for _, p := range skillPaths[:4] {
		assert.NotEqual(t, "<absent>", runner.turns[0].files[p], "omp run: %s", p)
	}
	during := runner.turns[0].files[agent.OmpMCPFile]
	assert.Contains(t, during, `"secfix_osv"`)
	assert.Contains(t, during, `"OSV_TOKEN": "${OSV_TOKEN}"`)
	assert.NotContains(t, during, `"x"`, "no variable value reaches the file")
	assert.Empty(t, statusDuring, "the generated file is excluded from git")
	assertNothingLeft(t, ws)
}

// TestPackRunOnOmpWithRepoMCPFile (design §5.3): omp already loads the
// repository's own .omp/mcp.json, so the run merges the pack's servers into
// a copy of it (no opt-in, no refusal), keeps the copy out of `git add`
// (skip-worktree) and restores the repository's file afterwards.
func TestPackRunOnOmpWithRepoMCPFile(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	repoFile := `{"mcpServers":{"repo-db":{"command":"db"}}}` + "\n"
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".omp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".omp", "mcp.json"), []byte(repoFile), 0o644))
	for _, args := range [][]string{{"add", ".omp/mcp.json"}, {"commit", "-q", "-m", "repo mcp"}} {
		out, err := gitexec.Command(t.Context(), ws, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	var statusDuring string
	runner, _ := runPackWorker(t, t.Context(), testPack(t, ompNative), "omp", "omp", ws, "", func(context.Context) (agent.TurnResult, error) {
		statusDuring = gitStatus(t, ws)
		return agent.TurnResult{ResultText: "done"}, nil
	})
	require.Len(t, runner.turns, 1)
	assert.Equal(t, "omp", runner.turns[0].command)
	during := runner.turns[0].files[agent.OmpMCPFile]
	assert.Contains(t, during, `"repo-db"`)
	assert.Contains(t, during, `"secfix_osv"`)
	assert.Empty(t, statusDuring, "the merged copy is not committable (skip-worktree)")
	assert.Equal(t, repoFile, readFile(t, filepath.Join(ws, ".omp", "mcp.json")), "restored")
	out, err := gitexec.Command(t.Context(), ws, "ls-files", "-v", ".omp/mcp.json").CombinedOutput()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(out), "H "), "skip-worktree cleared: %q", out)
	assert.Empty(t, gitStatus(t, ws))
	assert.NoFileExists(t, filepath.Join(ws, filepath.FromSlash(ompMCPMarker)))
}

// TestOmpMCPLeftoverIsReplacedAndRemoved: a .omp/mcp.json an earlier run
// generated and could not remove (its marker matches) is replaced by the
// next run and removed after it; a file whose content no longer matches
// the marker is the repository's and is merged into and restored, never
// removed.
func TestOmpMCPLeftoverIsReplacedAndRemoved(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	rp := testPack(t, ompNative)
	servers, err := packMCPServers(rp, nil)
	require.NoError(t, err)
	ws := gitWorktree(t)
	target := filepath.Join(ws, ".omp", "mcp.json")
	marker := filepath.Join(ws, filepath.FromSlash(ompMCPMarker))

	// A run whose cleanup cannot remove the file leaves file and marker.
	restore, err := writeOmpMCP(t.Context(), rp, servers, ws, func(string) {})
	require.NoError(t, err)
	assert.FileExists(t, target)
	assert.FileExists(t, marker)
	_, exists, err := repoWorktreeMCP(worktreeMCPFiles["omp"], ws, rp)
	require.NoError(t, err)
	assert.False(t, exists, "the file left behind is a leftover of ours, not the repository's")
	// (simulate the failed cleanup by not calling restore)
	_ = restore

	var reports []string
	restore, err = writeOmpMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
	require.NoError(t, err, "the leftover is the daemon's, not the repository's")
	restore()
	assert.Empty(t, reports)
	assert.NoFileExists(t, target)
	assert.NoFileExists(t, marker)

	// Edited since (marker no longer matches): the repository's own file.
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	own := `{"mcpServers":{"mine":{"command":"m"}}}`
	require.NoError(t, os.WriteFile(target, []byte(own), 0o644))
	require.NoError(t, os.WriteFile(marker, []byte("deadbeef\n"), 0o644))
	for _, args := range [][]string{{"add", "-f", ".omp/mcp.json"}, {"commit", "-q", "-m", "own"}} {
		out, err := gitexec.Command(t.Context(), ws, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	restore, err = writeOmpMCP(t.Context(), rp, servers, ws, func(m string) { t.Error(m) })
	require.NoError(t, err)
	assert.Contains(t, readFile(t, target), `"secfix_osv"`)
	assert.Contains(t, readFile(t, target), `"mine"`)
	restore()
	assert.Equal(t, own, readFile(t, target), "the repository's file is restored, not removed")
}

// TestOmpMCPRefusesWhatItCannotUse: no worktree, a .omp/mcp.json that is
// not a regular file, or a repository file that already defines the
// pack's server name refuses the run, and nothing is changed.
func TestOmpMCPRefusesWhatItCannotUse(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	rp := testPack(t, ompNative)
	servers, err := packMCPServers(rp, nil)
	require.NoError(t, err)

	_, err = writeOmpMCP(t.Context(), rp, servers, "", func(string) {})
	require.ErrorIs(t, err, agent.ErrNoMCPRoute)

	ws := gitWorktree(t)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".omp", "mcp.json"), 0o755))
	restore, err := writeOmpMCP(t.Context(), rp, servers, ws, func(m string) { t.Error(m) })
	require.ErrorIs(t, err, agent.ErrNoMCPRoute)
	restore()
	assert.DirExists(t, filepath.Join(ws, ".omp", "mcp.json"))

	ws = gitWorktree(t)
	clash := `{"mcpServers":{"secfix_osv":{"command":"theirs"}}}`
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".omp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".omp", "mcp.json"), []byte(clash), 0o644))
	restore, err = writeOmpMCP(t.Context(), rp, servers, ws, func(m string) { t.Error(m) })
	require.ErrorContains(t, err, "already defines an MCP server")
	restore()
	assert.Equal(t, clash, readFile(t, filepath.Join(ws, ".omp", "mcp.json")))
}
