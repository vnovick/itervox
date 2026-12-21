//go:build unix

package workspace

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCommonDirOnGitBefore231: git before 2.31 does not know
// --path-format and echoes it back, with exit 0. The common directory is
// asked for without it, checked to be one existing directory, and an
// answer that is not is named, never used as a path.
func TestCommonDirOnGitBefore231(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	bin := t.TempDir()
	fake := filepath.Join(bin, "git")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// An old rev-parse: an option it does not know is printed back.
	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --path-format*) echo \"$a\";; --git-common-dir) echo .git;; esac; done\n"), 0o755))
	dir, err := resolveCommonDir(root)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, ".git"), dir, "relative to the directory git ran in")

	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\necho --path-format=absolute\necho .git\n"), 0o755))
	_, err = resolveCommonDir(root)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one path")

	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\necho /nowhere/at/all\n"), 0o755))
	_, err = resolveCommonDir(root)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a directory")
}

// TestBranchCheckedOutAtNeverBlocksOnAFIFO: BranchCheckedOutAt runs on the
// event loop and reads files the agent can write. A FIFO in place of the
// worktree's .git, or of the HEAD its .git names, is no answer and no
// wait: it reports false at once. A real linked worktree still answers.
func TestBranchCheckedOutAtNeverBlocksOnAFIFO(t *testing.T) {
	quick := func(path, branch string) (bool, bool) {
		done := make(chan bool, 1)
		go func() { done <- BranchCheckedOutAt(path, branch) }()
		select {
		case got := <-done:
			return got, true
		case <-time.After(5 * time.Second):
			return false, false
		}
	}
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(ws, ".git"), 0o644))
	got, finished := quick(ws, "itervox/eng-1")
	require.True(t, finished, "a FIFO as .git blocked the reader")
	assert.False(t, got)

	gitDir := filepath.Join(base, "gitdir")
	require.NoError(t, os.MkdirAll(gitDir, 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(gitDir, "HEAD"), 0o644))
	ws2 := filepath.Join(base, "ws2")
	require.NoError(t, os.MkdirAll(ws2, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws2, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644))
	got, finished = quick(ws2, "itervox/eng-1")
	require.True(t, finished, "a FIFO as HEAD blocked the reader")
	assert.False(t, got)

	require.NoError(t, os.Remove(filepath.Join(gitDir, "HEAD")))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/itervox/eng-1\n"), 0o644))
	got, finished = quick(ws2, "itervox/eng-1")
	require.True(t, finished)
	assert.True(t, got, "control: a real HEAD still answers")
}
