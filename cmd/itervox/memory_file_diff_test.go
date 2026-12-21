package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

// TestMemoryFileDiffNeverWritesTheIndex: the promote's diff of the project
// memory file reads the person's checkout, which they may be committing in
// at the same time, without rewriting its git index: a memory file written
// back unchanged (only its stat changed) has no diff and leaves the index
// as it was; a changed one shows its change, and the index stays as it was.
func TestMemoryFileDiffNeverWritesTheIndex(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	git := func(args ...string) {
		t.Helper()
		out, err := gitexec.Command(context.Background(), repo, args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	memoryFile := filepath.Join(repo, ".itervox", "memory.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(memoryFile), 0o755))
	require.NoError(t, os.WriteFile(memoryFile, []byte("{\"entries\": []}\n"), 0o644))
	git("add", ".")
	git("commit", "-q", "-m", "base")
	index := filepath.Join(repo, ".git", "index")
	read := func() (os.FileInfo, []byte) {
		t.Helper()
		fi, err := os.Stat(index)
		require.NoError(t, err)
		b, err := os.ReadFile(index)
		require.NoError(t, err)
		return fi, b
	}

	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(memoryFile, later, later))
	before, beforeBytes := read()
	diff, note := memoryFileDiff(t.Context(), memoryFile)
	assert.Empty(t, diff, "written back unchanged: no diff")
	assert.Empty(t, note)
	after, afterBytes := read()
	assert.True(t, os.SameFile(before, after), "the index was replaced")
	assert.True(t, bytes.Equal(beforeBytes, afterBytes), "the index bytes changed")

	require.NoError(t, os.WriteFile(memoryFile, []byte("{\"entries\": [{\"id\": \"m1\"}]}\n"), 0o644))
	diff, note = memoryFileDiff(t.Context(), memoryFile)
	assert.Contains(t, diff, "+{\"entries\": [{\"id\": \"m1\"}]}")
	assert.Empty(t, note)
	after, afterBytes = read()
	assert.True(t, os.SameFile(before, after), "the index was replaced")
	assert.True(t, bytes.Equal(beforeBytes, afterBytes), "the index bytes changed")
	assert.NoFileExists(t, index+".lock")
}
