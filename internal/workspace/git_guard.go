package workspace

import (
	"context"
	"fmt"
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
// remembering it once found.
func commonDirOf(root string) func() (string, error) {
	var mu sync.Mutex
	var dir string
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if dir != "" {
			return dir, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := gitexec.Command(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
		if err != nil {
			return "", fmt.Errorf("git rev-parse --git-common-dir in %s: %w", root, err)
		}
		dir = filepath.Clean(strings.TrimSpace(string(out)))
		return dir, nil
	}
}
