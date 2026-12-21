//go:build unix

package attest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

// TestTreeHashStartsNoGitInASubmodule: a submodule in the agent's index
// would make the tree hash's `git add -A` (and rm's check of the work
// tree) start git inside the submodule, whose repository and settings come
// from files the agent writes, outside any sandbox. TreeHash and
// CommitTreeHash run neither the submodule's fsmonitor nor its clean
// filter, and still cover the submodule's commit: a clean tree hashes as
// its commit does. The control (the old sequence: add -A over the copied
// index) runs both, so the fixture would catch the escape.
func TestTreeHashStartsNoGitInASubmodule(t *testing.T) {
	dir := newRepo(t)
	base := t.TempDir()
	fsmonMarker, cleanMarker := filepath.Join(base, "fsmonitor-ran"), filepath.Join(base, "clean-ran")
	fsmon, clean := filepath.Join(base, "fsmon.sh"), filepath.Join(base, "clean.sh")
	require.NoError(t, os.WriteFile(fsmon, []byte("#!/bin/sh\necho ran >> "+fsmonMarker+"\nexit 1\n"), 0o755))
	require.NoError(t, os.WriteFile(clean, []byte("#!/bin/sh\necho ran >> "+cleanMarker+"\ncat\n"), 0o755))

	// sub/.git is a gitfile naming a repository elsewhere, as a submodule's
	// is (rm checks the work tree of such a submodule, not of one with a
	// .git directory).
	sub := filepath.Join(dir, "sub")
	gitT(t, dir, "init", "-q", "--separate-git-dir", filepath.Join(base, "sub.git"), sub)
	require.NoError(t, os.WriteFile(filepath.Join(sub, ".gitattributes"), []byte("* filter=evil\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "f.txt"), []byte("data\n"), 0o644))
	gitT(t, sub, "-c", "user.email=t@t", "-c", "user.name=t", "add", "-A")
	gitT(t, sub, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "sub")
	gitT(t, sub, "config", "core.fsmonitor", fsmon)
	gitT(t, sub, "config", "filter.evil.clean", clean)
	gitT(t, dir, "add", "sub")
	gitT(t, dir, "commit", "-q", "-m", "add sub")
	// The submodule's file changed at its old size: git must hash it.
	require.NoError(t, os.WriteFile(filepath.Join(sub, "f.txt"), []byte("DATA\n"), 0o644))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(filepath.Join(sub, "f.txt"), later, later))
	ran := func() []string {
		var got []string
		for name, m := range map[string]string{"fsmonitor": fsmonMarker, "clean filter": cleanMarker} {
			if _, err := os.Stat(m); err == nil {
				got = append(got, name)
				_ = os.Remove(m)
			}
		}
		return got
	}
	ctx := context.Background()

	t.Run("control: add -A over the copied index starts git in the submodule", func(t *testing.T) {
		index := filepath.Join(t.TempDir(), "index")
		require.NoError(t, copyFile(userIndexPath(ctx, dir), index))
		cmd := gitexec.Command(ctx, dir, "add", "-A", "--", ":/")
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.ElementsMatch(t, []string{"fsmonitor", "clean filter"}, ran(), "the submodule's settings ran: the test would catch the escape")
	})

	_, err := TreeHash(ctx, dir, []string{"sub"})
	require.NoError(t, err)
	assert.Empty(t, ran(), "TreeHash with the submodule excluded (rm's work-tree check)")

	tree, err := TreeHash(ctx, dir, nil)
	require.NoError(t, err)
	assert.Empty(t, ran(), "TreeHash")
	commitTree, err := CommitTreeHash(ctx, dir, "HEAD", nil)
	require.NoError(t, err)
	assert.Empty(t, ran(), "CommitTreeHash")
	assert.Equal(t, commitTree, tree, "the submodule's commit is in the tree hash, as in its commit's")
	assert.Contains(t, gitT(t, dir, "ls-tree", tree), "160000 commit", "the tree records the submodule")

	_, err = CommitTreeHash(ctx, dir, "HEAD", []string{"sub"})
	require.NoError(t, err)
	assert.Empty(t, ran(), "CommitTreeHash with the submodule excluded")
}

// TestCopyFileRefusesAFIFO: the agent's index is in a git directory the
// agent can write; a FIFO there neither blocks the copy nor is copied.
func TestCopyFileRefusesAFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "index")
	require.NoError(t, syscall.Mkfifo(fifo, 0o644))
	done := make(chan error, 1)
	go func() { done <- copyFile(fifo, filepath.Join(dir, "copy")) }()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("copyFile blocked on a FIFO")
	}
}

// TestDropSubmoduleEntriesTakesAnyNumber: the submodule entries go to git
// as arguments, a batch at a time, so an index with more of them than one
// batch holds loses every one of them and keeps everything else.
func TestDropSubmoduleEntriesTakesAnyNumber(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644))
	args := []string{"update-index", "--add", "a.txt"}
	// A gitlink names a commit of another repository: any id will do.
	for i := range submoduleBatch + 3 {
		args = append(args, "--cacheinfo", "160000,0123456789012345678901234567890123456789,sub"+strconv.Itoa(i))
	}
	gitT(t, dir, args...)
	require.Len(t, strings.Fields(gitT(t, dir, "ls-files")), submoduleBatch+4)

	require.NoError(t, dropSubmoduleEntries(t.Context(), dir, filepath.Join(dir, ".git", "index")))
	assert.Equal(t, "a.txt", gitT(t, dir, "ls-files"))
}
