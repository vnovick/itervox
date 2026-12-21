package gitexec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Sandboxed agents and repositories. A sandboxed agent writes its
// workspace. When the workspace holds a git repository, or the files git
// finds one through, the agent can set what git runs there (core.fsmonitor,
// filter and diff drivers, hooks), and that runs outside the sandbox
// whenever Itervox's own git uses the repository. Protecting single files
// cannot keep that out: git reads files whose absence matters (a commondir
// file put in a .git directory moves the repository's settings elsewhere),
// a sandbox can only protect files that exist, and a protected .git/config
// does not stop the agent from renaming .git and making a new one. So the
// process sandbox does not start in such a workspace (agent.PrepareIsolation)
// unless agent.isolation_allow_directory_mode accepts the risk.

// RepositoryInReach is why a process that may write dir could change what
// a repository Itervox's own git uses runs, or "" when it cannot:
//   - dir holds a .git (a checkout, or a file naming a git directory),
//     unless dir is the top of a registered worktree, where every daemon
//     git command names the repository itself (PinnedWorktree);
//   - dir is a git directory or inside one;
//   - dir holds the repository of a registered worktrees container.
//
// err is a path that could not be read, or a registered container whose
// repository dir may hold that could not be resolved: the caller cannot
// tell, and refuses.
func RepositoryInReach(dir string) (why string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("gitexec: %s: %w", dir, err)
	}
	abs = filepath.Clean(abs)
	switch _, err := os.Lstat(filepath.Join(abs, ".git")); {
	case err == nil:
		if !PinnedWorktree(abs) {
			return "it is a git checkout", nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("gitexec: %s/.git: %w", abs, err)
	}
	real := resolvedPath(abs)
	for d := real; ; d = filepath.Dir(d) {
		if isGitDir(d) {
			return "it is inside the git directory " + d, nil
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return heldRepository(abs, real)
}

// PinnedWorktree reports whether dir is the top of a worktree in a
// registered worktrees container (TrustWorktrees): every daemon git command
// there names the repository itself (Command, EnvironFor), never what the
// worktree's .git says.
func PinnedWorktree(dir string) bool {
	t, top, ok := workspaceOf(dir)
	return ok && t.common != nil && samePath(top, dir)
}

// isGitDir is git's own test for a git directory: a HEAD, an objects
// directory and a refs directory in it. It opens nothing.
func isGitDir(d string) bool {
	head, err := os.Lstat(filepath.Join(d, "HEAD"))
	if err != nil || (!head.Mode().IsRegular() && head.Mode()&fs.ModeSymlink == 0) {
		return false
	}
	for _, sub := range []string{"objects", "refs"} {
		if fi, err := os.Stat(filepath.Join(d, sub)); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// heldRepository is RepositoryInReach's answer for the registered worktrees
// containers: the repository of one whose parent directory is dir or below
// it, when that repository is in dir. Only those are resolved, so a
// container elsewhere (another project's, or a test's that is gone) costs
// nothing and cannot fail the check.
func heldRepository(abs, real string) (string, error) {
	registryMu.RLock()
	entries := slices.Clone(registry)
	registryMu.RUnlock()
	for _, e := range entries {
		if e.common == nil {
			continue
		}
		if !holds(abs, filepath.Dir(e.container)) && !holds(real, filepath.Dir(e.resolved)) {
			continue
		}
		common, err := e.common()
		if err != nil {
			return "", fmt.Errorf("gitexec: the repository of the worktrees in %s: %w", e.container, err)
		}
		if holds(abs, common) || holds(real, resolvedPath(common)) {
			return "it holds " + common + ", the repository of Itervox's worktrees", nil
		}
	}
	return "", nil
}

// holds reports whether p is dir or inside it.
func holds(dir, p string) bool {
	rel, err := filepath.Rel(dir, filepath.Clean(p))
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
