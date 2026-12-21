package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/vnovick/itervox/internal/gitexec"
)

// CheckoutProvider is the workspace of `itervox run` (#252): an existing git
// checkout — in CI, the job's own — instead of directories or worktrees
// under workspace.root. The issue branch is created in the checkout itself,
// or, with Worktree set, in a git worktree under
// <checkout>/.itervox/run/worktrees/ (kept out of `git status` through the
// checkout's .git/info/exclude).
//
// A branch that already exists — locally, or only on origin, as when a run
// continues the branch a previous CI run pushed — is checked out as it is,
// never re-created from the base. Workspaces are never removed: the
// checkout belongs to the caller, and a worktree is left for inspection.
type CheckoutProvider struct {
	// Dir is the checkout's top-level directory.
	Dir string
	// Worktree puts the issue branch in a separate worktree instead of
	// switching the checkout's own branch.
	Worktree bool

	mu sync.Mutex
}

// RunDirRel is the checkout-relative directory of `itervox run`'s runtime
// files (the per-issue lock, worktrees); it is git-excluded locally.
const RunDirRel = ".itervox/run"

// EnsureWorkspace checks out branchName in the checkout (or its worktree)
// and returns its path. CreatedNow is true only for a worktree created now:
// the checkout itself was not created by itervox, so hooks.after_create
// does not run for it.
func (p *CheckoutProvider) EnsureWorkspace(ctx context.Context, identifier, branchName string) (Workspace, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if branchName == "" || IsDefaultBranch(branchName) {
		return Workspace{}, fmt.Errorf("workspace: refusing to work on branch %q", branchName)
	}
	if err := fetchBranch(ctx, p.Dir, branchName); err != nil {
		// Starting from a stale copy would lose what a previous run pushed
		// (and its push would later fail non-fast-forward): refuse, saying why.
		slog.Warn("workspace: cannot refresh the issue branch from origin", "dir", p.Dir, "branch", branchName, "error", err)
		return Workspace{}, err
	}
	if p.Worktree {
		return p.ensureWorktree(ctx, identifier, branchName)
	}
	if GetCurrentBranch(ctx, p.Dir) == branchName {
		return Workspace{Path: p.Dir, Identifier: identifier}, nil
	}
	var args []string
	switch {
	case refResolves(ctx, p.Dir, "refs/heads/"+branchName):
		args = []string{"checkout", branchName}
	case refResolves(ctx, p.Dir, "refs/remotes/origin/"+branchName):
		args = []string{"checkout", "--no-track", "-b", branchName, "refs/remotes/origin/" + branchName}
	default:
		args = []string{"checkout", "--no-track", "-b", branchName}
	}
	if out, err := gitexec.Command(ctx, p.Dir, args...).CombinedOutput(); err != nil {
		return Workspace{}, fmt.Errorf("workspace: %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return Workspace{Path: p.Dir, Identifier: identifier}, nil
}

func (p *CheckoutProvider) ensureWorktree(ctx context.Context, identifier, branchName string) (Workspace, error) {
	path := p.ResolvePath(identifier)
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		if err := guardAccepts(path); err != nil {
			return Workspace{}, err
		}
		return Workspace{Path: path, Identifier: identifier}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Workspace{}, fmt.Errorf("workspace: create %s: %w", filepath.Dir(path), err)
	}
	var err error
	switch {
	case refResolves(ctx, p.Dir, "refs/heads/"+branchName):
		err = runGitWorktreeAdd(ctx, p.Dir, path, branchName, "", false)
	case refResolves(ctx, p.Dir, "refs/remotes/origin/"+branchName):
		err = runGitWorktreeAdd(ctx, p.Dir, path, branchName, "refs/remotes/origin/"+branchName, true)
	default:
		err = runGitWorktreeAdd(ctx, p.Dir, path, branchName, "", true)
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: worktree add: %w", classifyWorktreeAddError(p.Dir, err))
	}
	if err := guardAccepts(path); err != nil {
		return Workspace{}, err
	}
	return Workspace{Path: path, Identifier: identifier, CreatedNow: true}, nil
}

// RemoveWorkspace never removes anything: the checkout is the caller's and
// a run's worktree is kept for inspection.
func (p *CheckoutProvider) RemoveWorkspace(context.Context, string, string) error { return nil }

// ResolvePath is the checkout, or the issue's worktree under it.
func (p *CheckoutProvider) ResolvePath(identifier string) string {
	if !p.Worktree {
		return p.Dir
	}
	return filepath.Join(p.Dir, filepath.FromSlash(RunDirRel), "worktrees", SanitizeKey(identifier))
}

// fetchBranch refreshes origin's copy of branch, so a branch a previous run
// pushed continues from there. A checkout with no origin, or an origin
// without the branch (a new one), is not an error; failing to ask origin
// or to fetch (auth, network) is, with git's own message.
func fetchBranch(ctx context.Context, dir, branch string) error {
	if err := gitexec.Command(ctx, dir, "config", "--get", "remote.origin.url").Run(); err != nil {
		if gitExitCode(err) == 1 {
			return nil // no origin: nothing pushed to continue from
		}
		return fmt.Errorf("workspace: read origin's url in %s: %w", dir, err)
	}
	out, err := gitexec.Command(ctx, dir, "ls-remote", "--exit-code", "origin", "refs/heads/"+branch).CombinedOutput()
	if err != nil {
		if gitExitCode(err) == 2 {
			return nil // origin has no such branch: it starts here
		}
		return fmt.Errorf("workspace: ask origin for %s: %w: %s", branch, err, strings.TrimSpace(string(out)))
	}
	out, err = gitexec.Command(ctx, dir, "fetch", "--quiet", "origin",
		"+refs/heads/"+branch+":refs/remotes/origin/"+branch).CombinedOutput()
	if err != nil {
		return fmt.Errorf("workspace: fetch origin's %s: %w: %s", branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// gitExitCode is git's exit status in err, -1 when git did not run to an
// exit (not found, cancelled).
func gitExitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// CheckoutRoot is the top-level directory of the git checkout containing
// dir. A failure keeps git's error and message (git missing, a checkout
// git refuses as another user's, a cancelled context), so it is never
// reported as "not a checkout" when it is one.
func CheckoutRoot(ctx context.Context, dir string) (string, error) {
	out, err := gitexec.Command(ctx, dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
			return "", fmt.Errorf("workspace: %s: git rev-parse --show-toplevel: %w: %s", dir, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("workspace: %s: git rev-parse --show-toplevel: %w", dir, err)
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", errors.New("workspace: git reported no checkout root")
	}
	return root, nil
}

// ExcludeRunDir adds RunDirRel to the checkout's local exclude file
// (.git/info/exclude), so the run's lock and worktrees never show up in
// `git status` or get committed. Idempotent.
func ExcludeRunDir(ctx context.Context, dir string) error {
	return ExcludePaths(ctx, dir, []string{"/" + RunDirRel + "/"})
}

// ExcludePaths adds each line (a gitignore pattern) that is not there yet
// to the local exclude file of the repository dir is in — the common
// .git/info/exclude for a linked worktree, as `git rev-parse --git-path`
// reports it — so files a run puts in a worktree are never committed.
// Idempotent; the file is appended to, never rewritten.
func ExcludePaths(ctx context.Context, dir string, lines []string) error {
	out, err := gitexec.Command(ctx, dir, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
			return fmt.Errorf("workspace: locate info/exclude in %s: %w: %s", dir, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return fmt.Errorf("workspace: locate info/exclude in %s: %w", dir, err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("workspace: read %s: %w", path, err)
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(existing), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var add strings.Builder
	for _, line := range lines {
		if line = strings.TrimSpace(line); line == "" || have[line] {
			continue
		}
		have[line] = true
		add.WriteString(line + "\n")
	}
	if add.Len() == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("workspace: create %s: %w", filepath.Dir(path), err)
	}
	f, err := excludeOpen(path)
	if err != nil {
		return fmt.Errorf("workspace: open %s: %w", path, err)
	}
	prefix := ""
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		prefix = "\n"
	}
	// The callers promise that what they exclude is never committed, so an
	// append that did not reach the file (a write or close error, which
	// some filesystems report only at close) is an error.
	_, werr := io.WriteString(f, prefix+add.String())
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("workspace: append to %s: %w", path, werr)
	}
	if cerr != nil {
		return fmt.Errorf("workspace: append to %s: close: %w", path, cerr)
	}
	return nil
}

// excludeOpen opens the exclude file for appending; a variable so a test
// can make its close fail.
var excludeOpen = func(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}
