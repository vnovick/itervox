package guardrails

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuditRangeWorkingTreeNeverWritesTheIndex: the working tree's audit
// (the Lanes view's) never rewrites the worktree's git index, which a
// running agent may be writing at the same time, and leaves a lock someone
// else holds in place. A file only touched since the base (its stat
// changed, its content not) is no change: it is not in Paths. A deleted
// file and a mode change still are.
func TestAuditRangeWorkingTreeNeverWritesTheIndex(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644))
	}
	git(t, dir, "init", "-q", "-b", "main")
	write("a.go", "package a\n")
	write("Makefile", "test:\n\tgo test ./...\n")
	write(".github/workflows/ci.yml", "jobs: {}\n")
	write("old.txt", "old\n")
	write("run.sh", "echo run\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")

	write("a.go", "package a\n\nfunc A() {}\n")
	require.NoError(t, os.Remove(filepath.Join(dir, "old.txt")))
	require.NoError(t, os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
	later := time.Now().Add(time.Hour)
	for _, rel := range []string{"Makefile", ".github/workflows/ci.yml"} {
		require.NoError(t, os.Chtimes(filepath.Join(dir, rel), later, later))
	}
	index := filepath.Join(dir, ".git", "index")
	before, err := os.Stat(index)
	require.NoError(t, err)
	beforeBytes, err := os.ReadFile(index)
	require.NoError(t, err)

	res, err := AuditRange(context.Background(), dir, base, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go", "old.txt", "run.sh"}, res.Paths, "only touched: not a change")
	assert.False(t, res.Truncated)

	after, err := os.Stat(index)
	require.NoError(t, err)
	afterBytes, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "the index was replaced: git took index.lock and renamed it over the index")
	assert.True(t, bytes.Equal(beforeBytes, afterBytes), "the index bytes changed")
	assert.NoFileExists(t, index+".lock")

	require.NoError(t, os.WriteFile(index+".lock", nil, 0o644))
	res, err = AuditRange(context.Background(), dir, base, "")
	require.NoError(t, err, "a lock someone else holds does not stop the audit")
	assert.Equal(t, []string{"a.go", "old.txt", "run.sh"}, res.Paths)
	assert.FileExists(t, index+".lock", "and the audit leaves it in place")
}

// TestKeepContentChangesKeepsWhatNumstatLists: the name-status records kept
// are exactly those whose path numstat lists, a path with a tab included;
// a file numstat does not list (only touched) is dropped.
func TestKeepContentChangesKeepsWhatNumstatLists(t *testing.T) {
	status := []byte("M\x00a.go\x00M\x00touched.txt\x00D\x00old.txt\x00M\x00img.bin\x00M\x00tab\tname.txt\x00")
	numstat := []byte("1\t1\ta.go\x000\t1\told.txt\x00-\t-\timg.bin\x002\t0\ttab\tname.txt\x00")
	assert.Equal(t, []string{"a.go", "old.txt", "img.bin", "tab\tname.txt"}, nameStatusPaths(keepContentChanges(status, numstat)))
	assert.Empty(t, nameStatusPaths(keepContentChanges(status, nil)), "numstat lists nothing: nothing changed")
}
