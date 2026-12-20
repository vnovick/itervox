package gitexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Agent worktrees. An agent may write anything in its worktree, including
// the .git file that says which git directory the worktree belongs to, and
// anything in that private git directory, including the commondir file
// that names the repository it shares (isolation: process lets it, so that
// it can commit). Git finds a repository, and with it the settings that
// run programs (core.fsmonitor, hooks, filter and diff drivers, credential
// helpers, remotes), through those two files. So a daemon git command that
// let git find the repository from an agent's worktree ran what the agent
// configured, as the daemon and outside any sandbox.
//
// For the worktrees of a repository the daemon registered (TrustWorktrees),
// Command names the repository itself instead: GIT_DIR (the worktree's
// private git directory in that repository), GIT_COMMON_DIR (the
// repository) and GIT_WORK_TREE, so git reads neither file. A worktree
// whose .git does not name its own private git directory in that
// repository, and a repository that turns on per-worktree settings
// (extensions.worktreeConfig: their file is in the private git directory,
// and git reads it whatever GIT_DIR says), fail closed.
//
// In the workspaces of a root that holds plain directories
// (AgentDirectories), the repository is the agent's own and there is no
// other to name: Command turns off core.fsmonitor there; the repository's
// other settings still apply.

// trusted is one registered worktrees container.
type trusted struct {
	// container holds the worktrees, one per subdirectory, as registered
	// and with its symlinks resolved.
	container, resolved string
	// common resolves the repository's common git directory; nil for a
	// root of plain directories (AgentDirectories).
	common func() (string, error)
}

var (
	registryMu sync.RWMutex
	registry   []trusted
)

// TrustWorktrees registers container as the directory holding the linked
// worktrees of one repository, one per subdirectory, and common as what
// resolves that repository's common git directory (called on a command's
// first use, and again only after it fails). Registering a container again
// replaces it.
func TrustWorktrees(container string, common func() (string, error)) {
	register(container, common)
}

// AgentDirectories registers root as the directory holding the plain
// directories agents work in, one per subdirectory: a git command run in
// one gets core.fsmonitor turned off.
func AgentDirectories(root string) {
	register(root, nil)
}

func register(dir string, common func() (string, error)) {
	if dir == "" {
		return
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	t := trusted{container: filepath.Clean(abs), resolved: filepath.Clean(abs), common: common}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		t.resolved = r
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for i, e := range registry {
		if e.container == t.container {
			registry[i] = t
			return
		}
	}
	registry = append(registry, t)
}

// workspaceOf is the registered container dir is in and the top of the
// workspace (the container's subdirectory) that holds it. ok is false for
// a dir in no container, and for a container itself.
func workspaceOf(dir string) (t trusted, top string, ok bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return trusted{}, "", false
	}
	abs = filepath.Clean(abs)
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, e := range registry {
		for _, c := range []string{e.container, e.resolved} {
			rel, err := filepath.Rel(c, abs)
			if err != nil || rel == "." || !filepath.IsLocal(rel) {
				continue
			}
			first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			return e, filepath.Join(c, first), true
		}
	}
	return trusted{}, "", false
}

// effectiveDir is the directory git works in: dir, then each -C before
// the subcommand, each relative to the one before, as git applies them.
func effectiveDir(dir string, args []string) string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			if p := args[i+1]; filepath.IsAbs(p) {
				dir = p
			} else {
				dir = filepath.Join(dir, p)
			}
			i++
		case a == "-c" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return dir
		}
	}
	return dir
}

// guard applies the registry to cmd, which runs git with args in dir: the
// repository's location for a trusted worktree, or core.fsmonitor turned
// off in an agent's plain directory. A trusted worktree that fails the
// checks sets cmd.Err, so the command never runs.
func guard(cmd *exec.Cmd, dir string, args []string) {
	t, top, ok := workspaceOf(effectiveDir(dir, args))
	if !ok {
		return
	}
	if t.common == nil {
		cmd.Args = append([]string{cmd.Args[0], "-c", "core.fsmonitor=false"}, cmd.Args[1:]...)
		return
	}
	env, err := worktreeEnv(t, top)
	if err != nil {
		cmd.Err = err
		return
	}
	cmd.Env = append(cmd.Env, env...)
}

// EnvironFor is the environment for a program other than git that runs
// git itself in dir (gh finds its repository that way): Environ, plus what
// Command adds for a git command in dir. In a trusted worktree that is the
// repository's location, or an error when the worktree fails the checks,
// and the program must then not run; in an agent's plain directory it is
// core.fsmonitor turned off, as GIT_CONFIG_COUNT settings, since the
// program's own git arguments are not ours to change.
func EnvironFor(dir string) ([]string, error) {
	env := Environ()
	t, top, ok := workspaceOf(dir)
	if !ok {
		return env, nil
	}
	if t.common == nil {
		return append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_VALUE_0=false"), nil
	}
	pin, err := worktreeEnv(t, top)
	if err != nil {
		return nil, err
	}
	return append(env, pin...), nil
}

// worktreeEnv is the environment that names the repository of the
// trusted worktree top: its private git directory, the repository's
// common git directory and the work tree.
func worktreeEnv(t trusted, top string) ([]string, error) {
	common, err := t.common()
	if err != nil {
		return nil, fmt.Errorf("gitexec: the repository of the worktrees in %s: %w", t.container, err)
	}
	gitDir, err := worktreeGitDir(top, common)
	if err != nil {
		return nil, err
	}
	if err := worktreeConfigOff(common); err != nil {
		return nil, err
	}
	return []string{"GIT_DIR=" + gitDir, "GIT_COMMON_DIR=" + common, "GIT_WORK_TREE=" + top}, nil
}

// errNotItsWorktree is the refusal of a daemon git command in a worktree
// whose .git does not lead to its own private git directory.
var errNotItsWorktree = errors.New("its .git does not name its own git directory in the repository; git is not run there (the agent may have changed it)")

// worktreeGitDir is the private git directory of the worktree top in the
// repository whose common git directory is common: the directory top's
// .git file names, when that is common/worktrees/<name> (a directory, not
// a symlink) and its gitdir file names top's .git back. Anything else (no
// .git, a directory or a symlink there, another place, another
// worktree's git directory) is an error.
func worktreeGitDir(top, common string) (string, error) {
	fail := func(why error) (string, error) {
		return "", fmt.Errorf("gitexec: %s is not a worktree of %s: %w", top, common, why)
	}
	dotGit := filepath.Join(top, ".git")
	data, err := readSmallFile(dotGit)
	if err != nil {
		return fail(err)
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return fail(errNotItsWorktree)
	}
	named := strings.TrimSpace(value)
	if !filepath.IsAbs(named) {
		named = filepath.Join(top, named)
	}
	worktrees := filepath.Join(common, "worktrees")
	gitDir := filepath.Join(worktrees, filepath.Base(filepath.Clean(named)))
	if !samePath(filepath.Dir(filepath.Clean(named)), worktrees) {
		return fail(errNotItsWorktree)
	}
	if fi, err := os.Lstat(gitDir); err != nil || !fi.IsDir() {
		return fail(errNotItsWorktree)
	}
	back, err := readSmallFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return fail(errNotItsWorktree)
	}
	backPath := strings.TrimSpace(string(back))
	if !filepath.IsAbs(backPath) { // worktree.useRelativePaths
		backPath = filepath.Join(gitDir, backPath)
	}
	if !samePath(backPath, dotGit) {
		return fail(errNotItsWorktree)
	}
	return gitDir, nil
}

// samePath reports whether a and b name the same path once their symlinks
// are resolved (both must exist), or are the same clean path.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// maxSmallFile bounds the .git and gitdir files read: a path and a newline.
const maxSmallFile = 4 << 10

// readSmallFile reads path when it is a regular file, not a symlink, at
// most maxSmallFile bytes. The open never blocks (a FIFO swapped in after
// the check cannot hang the daemon) and the opened file must be the one
// checked.
func readSmallFile(path string) ([]byte, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return nil, fmt.Errorf("%s changed while it was read", filepath.Base(path))
	}
	return io.ReadAll(io.LimitReader(f, maxSmallFile))
}

// worktreeConfigCache remembers, per repository config file, whether it
// turns on per-worktree settings, keyed by the file's size and time.
var worktreeConfigCache sync.Map // string → worktreeConfigState

type worktreeConfigState struct {
	size int64
	mod  time.Time
	err  error
}

// errWorktreeConfig is the refusal of a repository that turns on
// per-worktree settings.
var errWorktreeConfig = errors.New("the repository sets extensions.worktreeConfig, so git reads each worktree's settings from its private git directory, which the agent can write; git is not run in its worktrees (turn the extension off, or use workspace.clone_url)")

// worktreeConfigOff is nil when the repository whose common git directory
// is common does not turn on per-worktree settings
// (extensions.worktreeConfig), as git itself reads the repository's
// config file.
func worktreeConfigOff(common string) error {
	path := filepath.Join(common, "config")
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("gitexec: the repository %s: %w", common, err)
	}
	if v, ok := worktreeConfigCache.Load(path); ok {
		if s := v.(worktreeConfigState); s.size == fi.Size() && s.mod.Equal(fi.ModTime()) {
			return s.err
		}
	}
	// --file reads that one file, without its includes, as the repository
	// format check does.
	out, err := Command(context.Background(), common, "config", "--file", path, "--type=bool", "--get", "extensions.worktreeConfig").Output()
	var state error
	var exit *exec.ExitError
	switch {
	case err == nil && strings.TrimSpace(string(out)) == "false":
	case errors.As(err, &exit) && exit.ExitCode() == 1: // not set
	case err == nil:
		state = fmt.Errorf("gitexec: %s: %w", common, errWorktreeConfig)
	default:
		state = fmt.Errorf("gitexec: read extensions.worktreeConfig in %s: %w", path, err)
	}
	worktreeConfigCache.Store(path, worktreeConfigState{size: fi.Size(), mod: fi.ModTime(), err: state})
	return state
}

// LinkedWorktree is the private git directory of the linked worktree ws
// and its repository's common git directory, checked as a trusted
// worktree's are: ws/.git names commonDir/worktrees/<name>, a directory
// whose gitdir file names ws/.git back; in a registered container,
// commonDir is that container's repository, else the directory the
// private git directory sits in. A ws whose .git is a directory or absent
// (a plain directory, a full clone) is no linked worktree: empty names
// and no error. The process sandbox asks it which git directories a run
// may write, so an agent that rewrote its .git cannot widen that.
func LinkedWorktree(ws string) (gitDir, commonDir string, err error) {
	li, lerr := os.Lstat(filepath.Join(ws, ".git"))
	if lerr != nil || li.IsDir() {
		return "", "", nil
	}
	if t, top, ok := workspaceOf(ws); ok && t.common != nil && samePath(top, ws) {
		common, err := t.common()
		if err != nil {
			return "", "", fmt.Errorf("gitexec: the repository of the worktrees in %s: %w", t.container, err)
		}
		return checkedLinked(ws, common)
	}
	data, err := readSmallFile(filepath.Join(ws, ".git"))
	if err != nil {
		return "", "", fmt.Errorf("gitexec: %s/.git: %w", ws, err)
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", "", fmt.Errorf("gitexec: %s/.git: %w", ws, errNotItsWorktree)
	}
	named := strings.TrimSpace(value)
	if !filepath.IsAbs(named) {
		named = filepath.Join(ws, named)
	}
	worktrees := filepath.Dir(filepath.Clean(named))
	if filepath.Base(worktrees) != "worktrees" {
		return "", "", fmt.Errorf("gitexec: %s/.git: %w", ws, errNotItsWorktree)
	}
	return checkedLinked(ws, filepath.Dir(worktrees))
}

// checkedLinked is LinkedWorktree's answer for ws in the repository whose
// common git directory is common: no names on an error.
func checkedLinked(ws, common string) (gitDir, commonDir string, err error) {
	gd, err := worktreeGitDir(ws, common)
	if err != nil {
		return "", "", err
	}
	return gd, common, nil
}
