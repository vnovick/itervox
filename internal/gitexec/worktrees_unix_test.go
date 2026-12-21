//go:build unix

package gitexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitIn runs git for a fixture, never through the guard: the test sets
// the repositories up as the daemon and an agent would.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := Command(context.Background(), dir, args...)
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// worktreeFixture is a bare clone with two linked worktrees under
// root/worktrees, as the workspace manager makes them, and a script that
// records each time a git setting runs it.
type worktreeFixture struct {
	src, bare, container, wt1, wt2, marker, hook string
}

func newWorktreeFixture(t *testing.T) worktreeFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return newWorktreeFixtureIn(t, base)
}

// newWorktreeFixtureIn is newWorktreeFixture in base, an existing
// directory with its symlinks resolved.
func newWorktreeFixtureIn(t *testing.T, base string) worktreeFixture {
	t.Helper()
	f := worktreeFixture{src: filepath.Join(base, "src"), bare: filepath.Join(base, "root", ".bare"),
		container: filepath.Join(base, "root", "worktrees"), marker: filepath.Join(base, "ran.txt"),
		hook: filepath.Join(base, "hook.sh")}
	require.NoError(t, os.MkdirAll(f.src, 0o755))
	gitIn(t, f.src, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(f.src, "a.txt"), []byte("a\n"), 0o644))
	gitIn(t, f.src, "add", ".")
	gitIn(t, f.src, "commit", "-q", "-m", "init")
	gitIn(t, base, "clone", "-q", "--bare", f.src, f.bare)
	f.wt1, f.wt2 = filepath.Join(f.container, "ENG-1"), filepath.Join(f.container, "ENG-2")
	gitIn(t, f.bare, "worktree", "add", "-q", "-b", "eng-1", f.wt1, "main")
	gitIn(t, f.bare, "worktree", "add", "-q", "-b", "eng-2", f.wt2, "main")
	require.NoError(t, os.WriteFile(f.hook, []byte("#!/bin/sh\necho ran >> "+f.marker+"\nexit 1\n"), 0o755))
	return f
}

// ran reports whether the hook script ran.
func (f worktreeFixture) ran() bool {
	_, err := os.Stat(f.marker)
	return err == nil
}

// agentRepo is a repository the agent made in its worktree, whose settings
// run the hook on any command that reads the index.
// Set up from outside the worktree: inside a registered one, git would
// name the worktree's own repository.
func (f worktreeFixture) agentRepo(t *testing.T, ws string) string {
	t.Helper()
	repo, base := filepath.Join(ws, ".agent-git"), filepath.Dir(f.marker)
	gitIn(t, base, "clone", "-q", "--bare", f.src, repo)
	gitIn(t, base, "config", "--file", filepath.Join(repo, "config"), "core.bare", "false")
	gitIn(t, base, "config", "--file", filepath.Join(repo, "config"), "core.fsmonitor", f.hook)
	return repo
}

// TestTrustedWorktreeNeverRunsTheAgentsSettings: in a registered worktree,
// a daemon git command names the worktree's repository itself. An agent
// that rewrote its .git, or the commondir file in its private git
// directory, to lead to a repository it made (one whose core.fsmonitor
// runs a program) gets nothing run: the rewritten .git is refused, the
// rewritten commondir is ignored. So is a .git that names another
// worktree's git directory, a .git that is a directory or a symlink, and a
// repository that turns on per-worktree settings. A worktree in no
// registered container is the control: the same rewrite runs the program.
func TestTrustedWorktreeNeverRunsTheAgentsSettings(t *testing.T) {
	f := newWorktreeFixture(t)
	control := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	ctx := t.Context()

	got := gitIn(t, f.wt1, "rev-parse", "--git-dir", "--git-common-dir", "--show-toplevel")
	assert.Equal(t, strings.Join([]string{filepath.Join(f.bare, "worktrees", "ENG-1"), f.bare, f.wt1}, "\n"), got,
		"an untouched worktree works, on its own repository")

	repo := f.agentRepo(t, f.wt1)
	orig, err := os.ReadFile(filepath.Join(f.wt1, ".git"))
	require.NoError(t, err)
	restore := func() { require.NoError(t, os.WriteFile(filepath.Join(f.wt1, ".git"), orig, 0o644)) }

	t.Run("control: the rewrite works on an unregistered worktree", func(t *testing.T) {
		crepo := control.agentRepo(t, control.wt1)
		require.NoError(t, os.WriteFile(filepath.Join(control.wt1, ".git"), []byte("gitdir: "+crepo+"\n"), 0o644))
		_ = Command(ctx, control.wt1, "status", "--porcelain").Run()
		assert.True(t, control.ran(), "the agent's setting ran: the test would catch the escape")
	})

	t.Run(".git names a repository the agent made", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(f.wt1, ".git"), []byte("gitdir: "+repo+"\n"), 0o644))
		defer restore()
		for _, cmd := range [][]string{{"status", "--porcelain"}, {"-C", f.wt1, "status"}, {"-c", "x.y=1", "diff", "HEAD"}} {
			dir := f.wt1
			if cmd[0] == "-C" {
				dir = filepath.Dir(f.container) // the root, then -C into the worktree
			}
			out, err := Command(ctx, dir, cmd...).CombinedOutput()
			require.Error(t, err, "git %v ran: %s", cmd, out)
			assert.Contains(t, err.Error(), "is not a worktree of")
		}
		sub := filepath.Join(f.wt1, "sub")
		require.NoError(t, os.MkdirAll(sub, 0o755))
		out, err := Command(ctx, sub, "status").CombinedOutput()
		require.Error(t, err, "a directory inside the worktree too: %s", out)
		assert.Contains(t, err.Error(), "is not a worktree of", "refused by the guard, not by a missing directory")
		assert.False(t, f.ran())
	})

	t.Run("commondir names a repository the agent made", func(t *testing.T) {
		// The agent's repository also has a clean filter, and a tracked
		// file changed at its old size, so git must hash it through the
		// filter: core.fsmonitor alone is always off in a trusted worktree.
		base := filepath.Dir(f.marker)
		cleanMarker, clean := filepath.Join(base, "clean-ran.txt"), filepath.Join(base, "clean.sh")
		require.NoError(t, os.WriteFile(clean, []byte("#!/bin/sh\necho ran >> "+cleanMarker+"\ncat\n"), 0o755))
		gitIn(t, base, "config", "--file", filepath.Join(repo, "config"), "filter.agent.clean", clean)
		attrs, tracked := filepath.Join(f.wt1, ".gitattributes"), filepath.Join(f.wt1, "a.txt")
		require.NoError(t, os.WriteFile(attrs, []byte("* filter=agent\n"), 0o644))
		require.NoError(t, os.WriteFile(tracked, []byte("A\n"), 0o644))
		later := time.Now().Add(time.Minute)
		require.NoError(t, os.Chtimes(tracked, later, later))
		defer func() {
			require.NoError(t, os.Remove(attrs))
			require.NoError(t, os.WriteFile(tracked, []byte("a\n"), 0o644))
		}()
		privateDir := filepath.Join(f.bare, "worktrees", "ENG-1")
		cd := filepath.Join(privateDir, "commondir")
		was, err := os.ReadFile(cd)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cd, []byte(repo+"\n"), 0o644))
		defer func() { require.NoError(t, os.WriteFile(cd, was, 0o644)) }()
		cleanRan := func() bool {
			_, err := os.Stat(cleanMarker)
			_ = os.Remove(cleanMarker)
			return err == nil
		}

		gitIn(t, base, "--git-dir="+privateDir, "--work-tree="+f.wt1, "status", "--porcelain")
		require.True(t, cleanRan(), "control: git that follows commondir runs the agent's filter")
		require.NoError(t, os.Remove(f.marker), "and its fsmonitor")

		out, err := Command(ctx, f.wt1, "status", "--porcelain").CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.False(t, cleanRan(), "the repository is named, not found through commondir")
		assert.False(t, f.ran())
	})

	t.Run(".git names another worktree's git directory", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(f.wt1, ".git"),
			[]byte("gitdir: "+filepath.Join(f.bare, "worktrees", "ENG-2")+"\n"), 0o644))
		defer restore()
		err := Command(ctx, f.wt1, "status").Run()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not name its own git directory")
	})

	t.Run(".git is a symlink or a directory", func(t *testing.T) {
		dotGit := filepath.Join(f.wt1, ".git")
		require.NoError(t, os.Remove(dotGit))
		require.NoError(t, os.Symlink(filepath.Join(f.wt2, ".git"), dotGit))
		assert.Error(t, Command(ctx, f.wt1, "status").Run())
		require.NoError(t, os.Remove(dotGit))
		require.NoError(t, os.Rename(repo, dotGit))
		assert.Error(t, Command(ctx, f.wt1, "status").Run())
		assert.False(t, f.ran())
		require.NoError(t, os.Rename(dotGit, repo))
		restore()
	})

	t.Run("per-worktree settings turned on", func(t *testing.T) {
		gitIn(t, f.bare, "config", "extensions.worktreeConfig", "true")
		defer gitIn(t, f.bare, "config", "--unset", "extensions.worktreeConfig")
		require.NoError(t, os.WriteFile(filepath.Join(f.bare, "worktrees", "ENG-1", "config.worktree"),
			[]byte("[core]\n\tfsmonitor = "+f.hook+"\n"), 0o644))
		err := Command(ctx, f.wt1, "status").Run()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "extensions.worktreeConfig")
		assert.False(t, f.ran())
	})

	require.NoError(t, Command(ctx, f.wt2, "status").Run(), "the other worktree is untouched")
	require.NoError(t, Command(ctx, f.bare, "worktree", "list").Run(), "the bare clone itself is not a worktree")
	assert.False(t, f.ran())
}

// TestLinkedWorktreeIsCheckedForTheSandbox: the sandbox grants a run's
// worktree its private git directory and the repository's shared objects
// only for a .git that names its own git directory back; a .git that
// names any other directory gets no grant.
func TestLinkedWorktreeIsCheckedForTheSandbox(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered: %v", registered), func(t *testing.T) {
			linkedWorktreeChecks(t, registered)
		})
	}
}

// linkedWorktreeChecks is TestLinkedWorktreeIsCheckedForTheSandbox in an
// unregistered container (the .git file's own answer, checked) or a
// registered one, as every daemon and itervox run worktree is (the
// registered repository's answer, checked).
func linkedWorktreeChecks(t *testing.T, registered bool) {
	f := newWorktreeFixture(t)
	if registered {
		TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	}
	gitDir, common, err := LinkedWorktree(f.wt1)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(f.bare, "worktrees", "ENG-1"), gitDir)
	assert.Equal(t, f.bare, common)

	home := t.TempDir()
	for name, target := range map[string]string{
		"a home directory":            home,
		"another worktree's git dir":  filepath.Join(f.bare, "worktrees", "ENG-2"),
		"a repository the agent made": f.agentRepo(t, f.wt1),
	} {
		require.NoError(t, os.WriteFile(filepath.Join(f.wt1, ".git"), []byte("gitdir: "+target+"\n"), 0o644), name)
		gd, cd, err := LinkedWorktree(f.wt1)
		assert.Error(t, err, name)
		assert.Empty(t, gd+cd, name)
	}

	plain := t.TempDir()
	gd, cd, err := LinkedWorktree(plain)
	assert.NoError(t, err, "a plain directory is no linked worktree")
	assert.Empty(t, gd+cd)
}

// TestAgentDirectoriesTurnOffFsmonitor: in a workspace of a directory-mode
// root the repository is the agent's own; a daemon git command there runs
// with core.fsmonitor off, so the program it names does not run. Outside
// the root it does.
func TestAgentDirectoriesTurnOffFsmonitor(t *testing.T) {
	f := newWorktreeFixture(t)
	root := t.TempDir()
	AgentDirectories(root)
	inRoot, outside := filepath.Join(root, "ENG-1"), filepath.Join(t.TempDir(), "ENG-1")
	for _, ws := range []string{inRoot, outside} {
		gitIn(t, filepath.Dir(ws), "clone", "-q", f.src, ws)
		gitIn(t, filepath.Dir(ws), "config", "--file", filepath.Join(ws, ".git", "config"), "core.fsmonitor", f.hook)
	}
	require.NoError(t, Command(t.Context(), inRoot, "status", "--porcelain").Run())
	assert.False(t, f.ran(), "fsmonitor is off in an agent's directory")
	_ = Command(t.Context(), outside, "status", "--porcelain").Run()
	assert.True(t, f.ran(), "control: outside the root it runs")
}

// TestCommandEndsSoonAfterItsContext: a process git started that keeps
// git's output open (here a background sleep left by core.fsmonitor)
// holds the caller at most waitDelay past the context, not until the
// process exits.
func TestCommandEndsSoonAfterItsContext(t *testing.T) {
	prev := waitDelay
	waitDelay = 300 * time.Millisecond
	t.Cleanup(func() { waitDelay = prev })
	// git runs an alias that sleeps holding git's stdout: git outlives the
	// context, and once git is killed the sleep still holds the pipe.
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := Command(ctx, dir, "-c", "alias.hold=!sleep 6", "hold").Output()
	elapsed := time.Since(start)
	require.Error(t, err, "git was stopped, not left to finish")
	assert.GreaterOrEqual(t, elapsed, 900*time.Millisecond, "it ran until its context ended")
	assert.Less(t, elapsed, 4*time.Second, "the read outlived its context until the background process exited")
}

// TestEffectiveDir: -C options before the subcommand move the directory,
// each relative to the one before; -c values and options after the
// subcommand do not.
func TestEffectiveDir(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"status"}, "/a"},
		{[]string{"-C", "/b", "status"}, "/b"},
		{[]string{"-C", "b", "-C", "c", "status"}, "/a/b/c"},
		{[]string{"-c", "x.y=1", "-C", "/b", "diff"}, "/b"},
		{[]string{"--no-pager", "log", "-C", "/z"}, "/a"},
		// A global option's value is not the subcommand: the -C after it applies.
		{[]string{"--namespace", "ns", "-C", "b", "status"}, "/a/b"},
		{[]string{"--config-env", "core.pager=PAGER", "-C", "b", "status"}, "/a/b"},
		{[]string{"--attr-source", "HEAD", "-C", "b", "status"}, "/a/b"},
		{[]string{"--git-dir", "/g", "--work-tree", "/w", "-C", "b", "status"}, "/a/b"},
		{[]string{"--git-dir=/g", "-C", "b", "status"}, "/a/b"},
		{[]string{"--exec-path", "-C", "b", "status"}, "/a/b"},
	} {
		assert.Equal(t, c.want, effectiveDir("/a", c.args), "%v", c.args)
	}
}

// TestEnvironForPinsAProgramThatRunsGitItself: a program that runs git
// itself in an agent's worktree (gh finds its repository that way) gets
// the pinning Command applies. With EnvironFor's environment a rewritten
// commondir is not read, and a rewritten .git gets an error instead of an
// environment, so the program never runs. Outside a registered container
// it gets the scrubbed environment only, and in an agent's plain
// directory core.fsmonitor off. The control shows that the scrubbed
// environment alone lets the rewrite run the agent's program.
func TestEnvironForPinsAProgramThatRunsGitItself(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	repo := f.agentRepo(t, f.wt1)
	program := func(env []string) error { // stands in for gh
		cmd := exec.Command("sh", "-c", "git status --porcelain")
		cmd.Dir = f.wt1
		cmd.Env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		return cmd.Run()
	}

	cd := filepath.Join(f.bare, "worktrees", "ENG-1", "commondir")
	was, err := os.ReadFile(cd)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cd, []byte(repo+"\n"), 0o644))
	_ = program(Environ())
	require.True(t, f.ran(), "control: the scrubbed environment alone follows the rewritten commondir")
	require.NoError(t, os.Remove(f.marker))

	env, err := EnvironFor(f.wt1)
	require.NoError(t, err)
	assert.Subset(t, env, []string{"GIT_DIR=" + filepath.Join(f.bare, "worktrees", "ENG-1"), "GIT_COMMON_DIR=" + f.bare, "GIT_WORK_TREE=" + f.wt1})
	require.NoError(t, program(env))
	assert.False(t, f.ran(), "the repository is named, not found through commondir")
	env, err = EnvironFor(filepath.Join(f.wt1, "sub"))
	require.NoError(t, err, "a directory inside the worktree too")
	assert.Contains(t, env, "GIT_WORK_TREE="+f.wt1)
	require.NoError(t, os.WriteFile(cd, was, 0o644))

	gitFile := filepath.Join(f.wt1, ".git")
	orig, err := os.ReadFile(gitFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(gitFile, []byte("gitdir: "+repo+"\n"), 0o644))
	env, err = EnvironFor(f.wt1)
	require.Error(t, err, "a rewritten .git gets no environment")
	assert.Nil(t, env)
	assert.Contains(t, err.Error(), "is not a worktree of")
	require.NoError(t, os.WriteFile(gitFile, orig, 0o644))

	t.Setenv("GIT_DIR", "/elsewhere")
	env, err = EnvironFor(t.TempDir())
	require.NoError(t, err)
	for _, kv := range env {
		assert.False(t, strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_CONFIG_COUNT="), "outside a container: scrubbed only, got %s", kv)
	}

	root := t.TempDir()
	AgentDirectories(root)
	env, err = EnvironFor(filepath.Join(root, "ENG-1"))
	require.NoError(t, err)
	assert.Subset(t, env, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_VALUE_0=false"})
}

// hostileSubmodule makes, as an agent in ws could, a submodule "sub"
// committed in ws's index whose own repository runs a program from its
// core.fsmonitor and from a clean filter on every file, with a file whose
// content changed at its old size (so git must hash it, through the
// filter). It returns the clean filter's marker. Set up from outside the
// container: inside a registered worktree git names its repository.
func (f worktreeFixture) hostileSubmodule(t *testing.T, ws string) (cleanMarker string) {
	t.Helper()
	base := filepath.Dir(f.marker)
	cleanMarker = filepath.Join(base, "clean-ran.txt")
	clean := filepath.Join(base, "clean.sh")
	require.NoError(t, os.WriteFile(clean, []byte("#!/bin/sh\necho ran >> "+cleanMarker+"\ncat\n"), 0o755))
	sub := filepath.Join(ws, "sub")
	gitIn(t, base, "init", "-q", sub)
	require.NoError(t, os.WriteFile(filepath.Join(sub, ".gitattributes"), []byte("* filter=evil\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "f.txt"), []byte("data\n"), 0o644))
	subGit := []string{"--git-dir=" + filepath.Join(sub, ".git"), "--work-tree=" + sub}
	gitIn(t, base, append(subGit, "add", "-A")...)
	gitIn(t, base, append(subGit, "commit", "-q", "-m", "sub")...)
	gitIn(t, base, "config", "--file", filepath.Join(sub, ".git", "config"), "core.fsmonitor", f.hook)
	gitIn(t, base, "config", "--file", filepath.Join(sub, ".git", "config"), "filter.evil.clean", clean)
	gitDir := strings.TrimSpace(strings.TrimPrefix(readFileT(t, filepath.Join(ws, ".git")), "gitdir:"))
	wsGit := []string{"--git-dir=" + gitDir, "--work-tree=" + ws}
	gitIn(t, base, append(wsGit, "add", "sub")...)
	gitIn(t, base, append(wsGit, "commit", "-q", "-m", "add sub")...)
	require.NoError(t, os.WriteFile(filepath.Join(sub, "f.txt"), []byte("DATA\n"), 0o644))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(filepath.Join(sub, "f.txt"), later, later))
	return cleanMarker
}

func readFileT(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// TestTrustedWorktreeStartsNoGitInASubmodule: git finds a submodule's
// repository from the submodule's own .git, which the agent writes, and
// starts git there without the pin to see whether its work tree changed.
// So daemon git in a trusted worktree must start none: status, the
// Changes tab's diff and a program run with EnvironFor (gh) run neither
// the submodule's fsmonitor nor its clean filter, and a committed
// submodule change is still reported. The control (the pin alone, as
// before) runs both, so the fixture would catch the escape.
func TestTrustedWorktreeStartsNoGitInASubmodule(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	cleanMarker := f.hostileSubmodule(t, f.wt1)
	ctx := t.Context()
	ran := func() []string {
		var got []string
		if f.ran() {
			got = append(got, "fsmonitor")
		}
		if _, err := os.Stat(cleanMarker); err == nil {
			got = append(got, "clean filter")
		}
		_ = os.Remove(f.marker)
		_ = os.Remove(cleanMarker)
		return got
	}

	t.Run("control: the pin alone starts git in the submodule", func(t *testing.T) {
		tr, top, ok := workspaceOf(f.wt1)
		require.True(t, ok)
		pin, err := worktreeEnv(t.Context(), tr, top)
		require.NoError(t, err)
		cmd := exec.Command("sh", "-c", "git status --porcelain")
		cmd.Dir, cmd.Env = f.wt1, append(Environ(), pin...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.Equal(t, []string{"fsmonitor", "clean filter"}, ran(), "the submodule's settings ran: the test would catch the escape")
	})

	out, err := Command(ctx, f.wt1, "status", "--porcelain").CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Empty(t, ran(), "status")

	out, err = ReadCommand(ctx, f.wt1, "diff", "--no-renames", "--no-ext-diff", "--numstat", "-z", "main", "--").CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Empty(t, ran(), "the Changes tab's diff against the merge base")

	out, err = Command(ctx, f.wt1, "diff", "--name-status", "main", "HEAD").CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Contains(t, string(out), "A\tsub", "a committed submodule change is still reported")
	assert.Empty(t, ran(), "diff between commits")

	env, err := EnvironFor(f.wt1)
	require.NoError(t, err)
	cmd := exec.Command("sh", "-c", "git status --porcelain")
	cmd.Dir, cmd.Env = f.wt1, env
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Empty(t, ran(), "a program run with EnvironFor (gh)")
}

// pinned reports whether a daemon git command in dir names the
// repository itself (GIT_DIR set by the guard).
func pinned(t *testing.T, dir string) bool {
	t.Helper()
	cmd := Command(t.Context(), dir, "status", "--porcelain")
	require.NoError(t, cmd.Err)
	return slices.ContainsFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_DIR=") })
}

// TestMostSpecificContainerWins: the registry is never pruned (a config
// reload registers its workspace root again in the same process), so a
// root of plain directories from an earlier generation and the worktrees
// container a later one registered under it are both there, in either
// order. A worktree's command is pinned all the same, a rewritten .git is
// still refused, and a plain directory in the root still gets only
// core.fsmonitor turned off.
func TestMostSpecificContainerWins(t *testing.T) {
	for _, dirModeFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("directory mode first: %v", dirModeFirst), func(t *testing.T) {
			f := newWorktreeFixture(t)
			root := filepath.Dir(f.container)
			trust := func() { TrustWorktrees(f.container, func() (string, error) { return f.bare, nil }) }
			if dirModeFirst {
				AgentDirectories(root) // the generation before the reload
				trust()
			} else {
				trust()
				AgentDirectories(root)
			}
			assert.True(t, pinned(t, f.wt1), "the worktree's command names its repository")

			repo := f.agentRepo(t, f.wt1)
			require.NoError(t, os.WriteFile(filepath.Join(f.wt1, ".git"), []byte("gitdir: "+repo+"\n"), 0o644))
			out, err := Command(t.Context(), f.wt1, "status", "--porcelain").CombinedOutput()
			require.Error(t, err, "a rewritten .git is refused: %s", out)
			assert.False(t, f.ran(), "the agent's setting did not run")

			plain := filepath.Join(root, "ENG-9")
			require.NoError(t, os.MkdirAll(plain, 0o755))
			cmd := Command(t.Context(), plain, "status")
			assert.Equal(t, []string{"git", "-c", "core.fsmonitor=false", "status"}, cmd.Args, "a plain directory in the root")
		})
	}
}

// TestContainerRegisteredBeforeItExists: a container registered by a path
// through a symlink, before the container is made, matches its worktrees
// by their resolved paths too.
func TestContainerRegisteredBeforeItExists(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(base, alias))
	bare := filepath.Join(base, "root", ".bare")
	TrustWorktrees(filepath.Join(alias, "root", "worktrees"), func() (string, error) { return bare, nil })

	f := newWorktreeFixtureIn(t, base) // makes root/worktrees now
	require.Equal(t, bare, f.bare)
	assert.True(t, pinned(t, f.wt1), "the worktree's resolved path")
	assert.True(t, pinned(t, filepath.Join(alias, "root", "worktrees", "ENG-1")), "the registered path")
}

// TestWorktreeConfigFailureIsNotRemembered: the guard keeps git's answer
// on extensions.worktreeConfig, never a failure to get one. A check that
// failed for a moment (no git on PATH) refuses that command, with git's
// reason, and the next command runs once git is back.
func TestWorktreeConfigFailureIsNotRemembered(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir()) // no git
	cmd := Command(t.Context(), f.wt1, "status", "--porcelain")
	require.Error(t, cmd.Err)
	assert.True(t, Refused(cmd.Err), "%v", cmd.Err)
	assert.Contains(t, cmd.Err.Error(), "read extensions.worktreeConfig")

	t.Setenv("PATH", path)
	out, err := Command(t.Context(), f.wt1, "status", "--porcelain").CombinedOutput()
	require.NoError(t, err, "the failure was not remembered: %s", out)
}

// TestWorktreeConfigRefusalSaysWhatGitSaid: when git cannot read the
// repository's config, the refusal carries git's own message, not only
// "exit status 128".
func TestWorktreeConfigRefusalSaysWhatGitSaid(t *testing.T) {
	f := newWorktreeFixture(t)
	TrustWorktrees(f.container, func() (string, error) { return f.bare, nil })
	cfg := filepath.Join(f.bare, "config")
	data, err := os.ReadFile(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cfg, append(data, []byte("[broken\n")...), 0o644))
	cmd := Command(t.Context(), f.wt1, "status")
	require.Error(t, cmd.Err)
	assert.True(t, Refused(cmd.Err))
	assert.Regexp(t, `exit status \d+: .+`, cmd.Err.Error(), "git's message is kept")
}
