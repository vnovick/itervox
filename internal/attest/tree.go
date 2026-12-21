package attest

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/vnovick/itervox/internal/gitexec"
)

// gitEnviron is the environment a check runs with: the daemon's, scrubbed
// of every variable that would point git at another repository.
func gitEnviron() []string { return gitexec.Environ() }

// TreeHash returns the git tree id of the working tree in dir as it is now:
// every tracked file and every untracked file git does not ignore, with
// excludes (repository paths) left out. It never touches the user's index:
// git runs with GIT_INDEX_FILE pointing at a private copy in a temporary
// directory, which is removed afterwards. The blobs `git add` writes land in
// the repository's object store, where unreferenced ones are pruned by gc
// like any other loose object.
//
// The copy is only a speed-up (git reuses its stat data instead of
// re-hashing every file); when it cannot be used, the hash is computed from
// an empty index and is the same.
func TreeHash(ctx context.Context, dir string, excludes []string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("attest: tree hash needs a directory")
	}
	tmp, err := os.MkdirTemp("", "itervox-attest-index-")
	if err != nil {
		return "", fmt.Errorf("attest: temp index: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	index := filepath.Join(tmp, "index")

	if real := userIndexPath(ctx, dir); real != "" {
		if copyFile(real, index) != nil {
			_ = os.Remove(index)
		}
	}
	tree, err := writeTree(ctx, dir, index, excludes)
	if err != nil && fileExists(index) {
		// A copied index git cannot use (a split index, say): start empty.
		_ = os.Remove(index)
		tree, err = writeTree(ctx, dir, index, excludes)
	}
	return tree, err
}

// indexGit runs git in dir against the private index file index.
func indexGit(ctx context.Context, dir, index string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		cmd := gitexec.Command(ctx, dir, args...)
		// gitexec scrubbed any inherited GIT_INDEX_FILE; this one is ours.
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("attest: git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
}

// writeTree stages the whole working tree into index and writes its tree.
//
// A submodule entry in the index (the copy of the agent's) would make
// `git add -A` start git inside the submodule to see whether its work tree
// changed, and that git finds its repository, and runs its settings
// (fsmonitor, filters), from files the agent can write: gitexec's pin does
// not reach it. So the submodule entries go first; add -A adds each
// submodule back as a new entry, recording its HEAD without starting git
// in it. The excludes are removed with -f, which skips rm's check of the
// work tree (that check also starts git in a submodule).
func writeTree(ctx context.Context, dir, index string, excludes []string) (string, error) {
	git := indexGit(ctx, dir, index)
	if err := dropSubmoduleEntries(ctx, dir, index); err != nil {
		return "", err
	}
	if _, err := git("add", "-A", "--", ":/"); err != nil {
		return "", err
	}
	if err := removeExcludes(git, excludes); err != nil {
		return "", err
	}
	return git("write-tree")
}

// removeExcludes removes excludes from the index git runs against. -f
// skips rm's check of the work tree, which starts git in a submodule.
func removeExcludes(git func(args ...string) (string, error), excludes []string) error {
	if len(excludes) == 0 {
		return nil
	}
	args := []string{"rm", "-r", "-q", "--cached", "-f", "--ignore-unmatch", "--"}
	for _, ex := range excludes {
		args = append(args, ":/"+strings.TrimPrefix(ex, "/"))
	}
	_, err := git(args...)
	return err
}

// gitlinkMode is the mode of a submodule entry in an index.
const gitlinkMode = "160000"

// dropSubmoduleEntries removes every submodule entry from index. Listing
// and removing read and write the index only: no git starts in a
// submodule.
func dropSubmoduleEntries(ctx context.Context, dir, index string) error {
	list := gitexec.Command(ctx, dir, "ls-files", "--stage", "-z")
	list.Env = append(list.Env, "GIT_INDEX_FILE="+index)
	out, err := list.Output()
	if err != nil {
		return fmt.Errorf("attest: git ls-files: %w", err)
	}
	var paths []string
	for _, rec := range strings.Split(string(out), "\x00") {
		// <mode> <object> <stage>\t<path>
		meta, path, ok := strings.Cut(rec, "\t")
		if ok && strings.HasPrefix(meta, gitlinkMode+" ") {
			paths = append(paths, path)
		}
	}
	// As arguments, a batch at a time: the index may list any number.
	for len(paths) > 0 {
		n := min(len(paths), submoduleBatch)
		rm := gitexec.Command(ctx, dir, append([]string{"update-index", "--force-remove", "--"}, paths[:n]...)...)
		rm.Env = append(rm.Env, "GIT_INDEX_FILE="+index)
		if out, err := rm.CombinedOutput(); err != nil {
			return fmt.Errorf("attest: git update-index: %w: %s", err, strings.TrimSpace(string(out)))
		}
		paths = paths[n:]
	}
	return nil
}

// submoduleBatch is how many submodule paths one update-index names.
const submoduleBatch = 256

// CommitTreeHash returns the git tree id of commit rev in dir with excludes
// left out, comparable with TreeHash: for a clean working tree checked out
// at rev the two are equal. The daemon's own push (push: daemon) compares
// it with a run's seal, so it pushes only a commit whose tree the signed
// checks ran on. Like TreeHash it uses a private index and never touches
// the user's.
func CommitTreeHash(ctx context.Context, dir, rev string, excludes []string) (string, error) {
	if dir == "" || rev == "" {
		return "", fmt.Errorf("attest: commit tree hash needs a directory and a revision")
	}
	tmp, err := os.MkdirTemp("", "itervox-attest-index-")
	if err != nil {
		return "", fmt.Errorf("attest: temp index: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	index := filepath.Join(tmp, "index")
	git := indexGit(ctx, dir, index)
	if _, err := git("read-tree", rev+"^{tree}"); err != nil {
		return "", err
	}
	if err := removeExcludes(git, excludes); err != nil {
		return "", err
	}
	return git("write-tree")
}

// userIndexPath is the absolute path of dir's own index file ("" when
// there is none yet, or dir is not a git work tree).
func userIndexPath(ctx context.Context, dir string) string {
	out, err := gitexec.Command(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "index").Output()
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(out))
	if !fileExists(p) {
		return ""
	}
	return p
}

// Head is the full HEAD commit of dir, or "" (no commit yet, not a git
// work tree).
func Head(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	out, err := gitexec.Command(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// copyFile copies src to dst (read-only on src). src is the agent's index,
// in a git directory the agent can write: the open never blocks (a FIFO
// there cannot hang the daemon) and copies a regular file only.
func copyFile(src, dst string) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if fi, err := in.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("attest: %s is not a regular file", filepath.Base(src))
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
