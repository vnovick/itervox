package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/vnovick/itervox/internal/gitexec"
)

// ReviewCheckout is the workspace of `itervox review`: a detached worktree
// of the checkout at the pull request's head commit, under
// <checkout>/.itervox/run/worktrees/ like `itervox run`'s (so Itervox's own
// git there is pinned to the checkout's repository, GuardRunWorktrees). It
// never switches the checkout's own branch, never creates a branch and
// never fetches: the head commit must already be in the checkout's
// repository. Each reviewer starts from a fresh worktree: one left by an
// earlier review of the same commit, or by the chain's previous reviewer
// (whose verdict the event loop read before it dispatched the next), is
// removed first, so nothing it wrote is read again or reaches the next
// reviewer.
type ReviewCheckout struct {
	// Dir is the checkout's top-level directory.
	Dir string
	// Head is the commit under review (a full SHA).
	Head string

	mu sync.Mutex
}

// EnsureWorkspace returns the review's worktree, creating it at Head.
func (p *ReviewCheckout) EnsureWorkspace(ctx context.Context, identifier, _ string) (Workspace, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := p.ResolvePath(identifier)
	if _, err := os.Lstat(path); err == nil {
		if out, err := gitexec.Command(ctx, p.Dir, "worktree", "remove", "--force", path).CombinedOutput(); err != nil {
			return Workspace{}, fmt.Errorf("workspace: remove the earlier review worktree %s: %w: %s", path, err, strings.TrimSpace(string(out)))
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Workspace{}, fmt.Errorf("workspace: create %s: %w", filepath.Dir(path), err)
	}
	cmd := gitexec.Command(ctx, p.Dir, "worktree", "add", "--detach", path, p.Head+"^{commit}")
	cmd.Env = append(cmd.Env, "LANG=C", "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err != nil {
		return Workspace{}, fmt.Errorf("workspace: worktree add --detach %s: %w: %s", p.Head, err, strings.TrimSpace(string(out)))
	}
	if err := guardAccepts(path); err != nil {
		return Workspace{}, err
	}
	return Workspace{Path: path, Identifier: identifier, CreatedNow: true}, nil
}

// RemoveWorkspace leaves the worktree for inspection, as `itervox run`
// does; the next review of the same commit replaces it.
func (p *ReviewCheckout) RemoveWorkspace(context.Context, string, string) error { return nil }

// ResolvePath is the review's worktree: named for the identifier and the
// head commit, so reviews of different commits never share one.
func (p *ReviewCheckout) ResolvePath(identifier string) string {
	head := p.Head
	if len(head) > 12 {
		head = head[:12]
	}
	return filepath.Join(p.Dir, filepath.FromSlash(RunDirRel), "worktrees", DirName("review-"+identifier+"-"+head))
}
