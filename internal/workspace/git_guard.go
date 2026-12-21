package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/gitexec"
)

// guardWorkspaces registers the workspace root with gitexec, so the
// daemon's own git in an agent's workspace never takes its repository, or
// that repository's settings, from files the agent can write. In worktree
// mode each worktree under <root>/worktrees belongs to the bare clone
// (workspace.clone_url) or to the repository at the root, and every git
// command run in one names that repository explicitly
// (gitexec.TrustWorktrees). In directory mode each workspace is a plain
// directory whose repository, if any, the agent controls
// (gitexec.AgentDirectories).
func (m *Manager) guardWorkspaces() {
	root := m.cfg.Workspace.Root
	if root == "" {
		return
	}
	if !m.cfg.Workspace.Worktree {
		gitexec.AgentDirectories(root)
		return
	}
	container := filepath.Join(root, "worktrees")
	if m.cfg.Workspace.CloneURL != "" {
		bare, err := filepath.Abs(BarePath(root))
		if err != nil {
			bare = BarePath(root)
		}
		gitexec.TrustWorktrees(container, func() (string, error) { return bare, nil })
		return
	}
	gitexec.TrustWorktrees(container, commonDirOf(root))
}

// GuardRunWorktrees registers the worktrees itervox run makes under
// <checkout>/.itervox/run/worktrees with gitexec, as guardWorkspaces does
// for the daemon's: every git command run in one, and gh (EnvironFor),
// names the checkout's repository itself instead of finding it through
// files the agent can write.
func GuardRunWorktrees(checkout string) {
	gitexec.TrustWorktrees(filepath.Join(checkout, filepath.FromSlash(RunDirRel), "worktrees"), commonDirOf(checkout))
}

// commonDirOf resolves the common git directory of the repository at
// root (the operator's own clone, in worktree mode without a clone URL),
// remembering it once found. The lock is not held while git runs, so a
// slow first answer does not queue every command behind it, and a failure
// is not remembered.
func commonDirOf(root string) func() (string, error) {
	var mu sync.Mutex
	var dir string
	return func() (string, error) {
		mu.Lock()
		d := dir
		mu.Unlock()
		if d != "" {
			return d, nil
		}
		d, err := resolveCommonDir(root)
		if err != nil {
			return "", err
		}
		mu.Lock()
		dir = d
		mu.Unlock()
		return d, nil
	}
}

// resolveCommonDir asks git for the common git directory of the repository
// at root, as an absolute path to an existing directory. It does not use
// --path-format: git before 2.31 echoes an option it does not know and
// exits 0, so the answer would be two lines. A relative answer is relative
// to root, where git ran.
func resolveCommonDir(root string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := gitexec.Command(ctx, root, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if msg := strings.TrimSpace(string(exit.Stderr)); msg != "" {
				err = fmt.Errorf("%w: %s", err, msg)
			}
		}
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s: %w", root, err)
	}
	answer := strings.TrimSpace(string(out))
	if answer == "" || strings.Contains(answer, "\n") {
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s answered %q, not one path", root, answer)
	}
	dir := answer
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s: %w", root, err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s answered %q, which is not a directory", root, answer)
	}
	return dir, nil
}
