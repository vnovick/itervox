package gitexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// A submodule is found the same way, from files the agent can write: its
// .git names its repository, and git starts git in it, without the pin
// (git clears the location variables for that child), to see whether its
// work tree changed. So a command in a trusted worktree also carries
// worktreeSettings, which keep git out of submodule work trees.
// diff-files, diff-index and a whole-tree `git add` ignore them (they
// check every submodule whatever diff.ignoreSubmodules says): daemon code
// runs none of them over an agent's index with its submodules in it
// (attest removes them from its copy of the index first).
//
// In the workspaces of a root that holds plain directories
// (AgentDirectories), the repository is the agent's own and there is no
// other to name: Command turns off core.fsmonitor there; the repository's
// other settings still apply.

// worktreeSettings are the -c settings of every daemon git command in a
// trusted worktree. status and diff report a changed submodule commit (read
// from the submodule's HEAD) but start no git in the submodule to see
// whether its work tree is dirty (diff.ignoreSubmodules=dirty); nothing
// recurses into a submodule or opens one for a summary; and a git started
// in one anyway runs no fsmonitor, since -c settings reach it.
var worktreeSettings = []string{
	"core.fsmonitor=false",
	"diff.ignoreSubmodules=dirty",
	"diff.submodule=short",
	"status.submoduleSummary=false",
	"submodule.recurse=false",
	"fetch.recurseSubmodules=false",
	"push.recurseSubmodules=no",
}

// directorySettings are the -c settings of a daemon git command in an
// agent's plain directory.
var directorySettings = []string{"core.fsmonitor=false"}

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
	abs = filepath.Clean(abs)
	t := trusted{container: abs, resolved: resolvedPath(abs), common: common}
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

// resolvedPath is abs with its symlinks resolved as far as it exists, and
// the rest joined on: a container registered before it is made (its
// worktrees come later) still matches its worktrees' resolved paths.
func resolvedPath(abs string) string {
	rest := ""
	for p := abs; ; {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return abs
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// workspaceOf is the registered container dir is in and the top of the
// workspace (the container's subdirectory) that holds it. ok is false for
// a dir in no container, and for a container itself. The most specific
// container wins: entries are never removed (a config reload registers its
// own again, in the same process), so a root of plain directories an
// earlier generation registered must not hide the worktrees container a
// later one registered under it.
func workspaceOf(dir string) (t trusted, top string, ok bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return trusted{}, "", false
	}
	abs = filepath.Clean(abs)
	registryMu.RLock()
	defer registryMu.RUnlock()
	best := -1
	for _, e := range registry {
		for _, c := range []string{e.container, e.resolved} {
			rel, err := filepath.Rel(c, abs)
			if err != nil || rel == "." || !filepath.IsLocal(rel) {
				continue
			}
			// Every match is an ancestor of abs, so the longer is the deeper.
			if len(c) <= best {
				continue
			}
			first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			best, t, top, ok = len(c), e, filepath.Join(c, first), true
		}
	}
	return t, top, ok
}

// gitValueOptions are git's global options that may take their value as
// the next argument: effectiveDir steps over it, or it would read the value
// as the subcommand and miss a -C after it. (--exec-path and --list-cmds
// take theirs only after "=".)
var gitValueOptions = map[string]bool{
	"-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--super-prefix": true, "--config-env": true, "--attr-source": true,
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
		case gitValueOptions[a] && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return dir
		}
	}
	return dir
}

// RefusedError is the error of a command the guard did not run: dir is in
// a trusted worktree that fails its checks (its .git does not name its
// own git directory in the repository, or the repository turns on
// per-worktree settings). The repository is there, so a caller must not
// read a refusal as "not a git work tree": the agent may have changed it.
type RefusedError struct{ Err error }

func (e *RefusedError) Error() string { return e.Err.Error() }
func (e *RefusedError) Unwrap() error { return e.Err }

// Reason is why git was refused, without paths: for a message people
// other than the operator may read (a tracker comment).
func (e *RefusedError) Reason() string {
	switch {
	case errors.Is(e.Err, errWorktreeConfig):
		return errWorktreeConfig.Error()
	case errors.Is(e.Err, errNotItsWorktree):
		return "the worktree's .git does not name its own git directory in the repository (the agent may have changed it)"
	default:
		return "the worktree or its repository could not be checked"
	}
}

// Refused reports whether err is, or wraps, the guard's refusal to run git
// in an agent's worktree.
func Refused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}

// guard applies the registry to cmd, which runs git with args in dir: the
// repository's location for a trusted worktree, or core.fsmonitor turned
// off in an agent's plain directory. A trusted worktree that fails the
// checks sets cmd.Err, so the command never runs.
func guard(ctx context.Context, cmd *exec.Cmd, dir string, args []string) {
	t, top, ok := workspaceOf(effectiveDir(dir, args))
	if !ok {
		return
	}
	if t.common == nil {
		cmd.Args = withSettings(cmd.Args, directorySettings)
		return
	}
	env, err := worktreeEnv(ctx, t, top)
	if err != nil {
		cmd.Err = &RefusedError{Err: err}
		return
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Args = withSettings(cmd.Args, worktreeSettings)
}

// withSettings puts settings, as -c options, right after git's name in
// args, ahead of the caller's own options.
func withSettings(args, settings []string) []string {
	out := make([]string, 0, len(args)+2*len(settings))
	out = append(out, args[0])
	for _, s := range settings {
		out = append(out, "-c", s)
	}
	return append(out, args[1:]...)
}

// settingsEnv is settings as GIT_CONFIG_COUNT variables, for a program
// whose git arguments are not ours to change.
func settingsEnv(settings []string) []string {
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(settings))}
	for i, s := range settings {
		key, value, _ := strings.Cut(s, "=")
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, value))
	}
	return env
}

// EnvironFor is the environment for a program other than git that runs
// git itself in dir (gh finds its repository that way): Environ, plus what
// Command adds for a git command in dir. In a trusted worktree that is the
// repository's location and worktreeSettings, or an error when the
// worktree fails the checks, and the program must then not run; in an
// agent's plain directory it is core.fsmonitor turned off. The settings
// are GIT_CONFIG_COUNT variables, since the program's own git arguments
// are not ours to change.
func EnvironFor(dir string) ([]string, error) {
	env := Environ()
	t, top, ok := workspaceOf(dir)
	if !ok {
		return env, nil
	}
	if t.common == nil {
		return append(env, settingsEnv(directorySettings)...), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), guardTimeout)
	defer cancel()
	pin, err := worktreeEnv(ctx, t, top)
	if err != nil {
		return nil, &RefusedError{Err: err}
	}
	return append(append(env, pin...), settingsEnv(worktreeSettings)...), nil
}

// worktreeEnv is the environment that names the repository of the
// trusted worktree top: its private git directory, the repository's
// common git directory and the work tree.
func worktreeEnv(ctx context.Context, t trusted, top string) ([]string, error) {
	common, err := t.common()
	if err != nil {
		return nil, fmt.Errorf("gitexec: the repository of the worktrees in %s: %w", t.container, err)
	}
	gitDir, err := worktreeGitDir(top, common)
	if err != nil {
		return nil, err
	}
	if err := worktreeConfigOff(ctx, common); err != nil {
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
	// Gone or the wrong kind of file is what the agent can do; any other
	// error (permissions, I/O) is reported as it is, not blamed on it.
	fi, err := os.Lstat(gitDir)
	switch {
	case errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.IsDir()):
		return fail(errNotItsWorktree)
	case err != nil:
		return fail(err)
	}
	back, err := readSmallFile(filepath.Join(gitDir, "gitdir"))
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular):
		return fail(errNotItsWorktree)
	case err != nil:
		return fail(err)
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

// errNotRegular is readSmallFile's refusal of a path that is not a regular
// file (or stopped being one while it was opened).
var errNotRegular = errors.New("not a regular file")

// maxSmallFile bounds the .git and gitdir files read: a path and a newline.
const maxSmallFile = 4 << 10

// ReadSmallFile reads path the way the guard reads a worktree's .git and
// gitdir files: a regular file only (not a symlink, a FIFO or a device),
// opened without blocking, at most a few KiB. For a file an agent can
// write that is read where blocking would stall the daemon (the event
// loop).
func ReadSmallFile(path string) ([]byte, error) { return readSmallFile(path) }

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
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), errNotRegular)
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
		return nil, fmt.Errorf("%s changed while it was read: %w", filepath.Base(path), errNotRegular)
	}
	return io.ReadAll(io.LimitReader(f, maxSmallFile))
}

// guardTimeout bounds the git the guard itself runs (the repository's
// extensions.worktreeConfig) when the caller has no deadline of its own:
// building a command never hangs on a stuck git.
const guardTimeout = 30 * time.Second

// worktreeConfigCache remembers, per repository config file, whether it
// turns on per-worktree settings, keyed by the file's size and time. Only
// git's answer is kept, never a failure to get one: a transient failure
// (no git for a moment, a fork that failed) must not refuse every later
// command until the file changes.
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
// config file. The check runs under ctx, at most guardTimeout.
func worktreeConfigOff(ctx context.Context, common string) error {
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
	ctx, cancel := context.WithTimeout(ctx, guardTimeout)
	defer cancel()
	// --file reads that one file, without its includes, as the repository
	// format check does.
	out, err := Command(ctx, common, "config", "--file", path, "--type=bool", "--get", "extensions.worktreeConfig").Output()
	var state error
	var exit *exec.ExitError
	switch {
	case err == nil && strings.TrimSpace(string(out)) == "false":
	case errors.As(err, &exit) && exit.ExitCode() == 1: // not set
	case err == nil:
		state = fmt.Errorf("gitexec: %s: %w", common, errWorktreeConfig)
	default:
		// No answer: refuse this command, remember nothing.
		return fmt.Errorf("gitexec: read extensions.worktreeConfig in %s: %w", path, withStderr(err))
	}
	worktreeConfigCache.Store(path, worktreeConfigState{size: fi.Size(), mod: fi.ModTime(), err: state})
	return state
}

// withStderr adds git's own message to the error of a command run with
// Output (which keeps stderr on the ExitError): "exit status 128" alone
// does not say what went wrong.
func withStderr(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if msg := strings.TrimSpace(string(exit.Stderr)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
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
