//go:build unix

package gitexec

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
		out, err := Command(ctx, filepath.Join(f.wt1, "sub"), "status").CombinedOutput()
		require.Error(t, err, "a directory inside the worktree too: %s", out)
		assert.False(t, f.ran())
	})

	t.Run("commondir names a repository the agent made", func(t *testing.T) {
		cd := filepath.Join(f.bare, "worktrees", "ENG-1", "commondir")
		was, err := os.ReadFile(cd)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cd, []byte(repo+"\n"), 0o644))
		defer func() { require.NoError(t, os.WriteFile(cd, was, 0o644)) }()
		out, err := Command(ctx, f.wt1, "status", "--porcelain").CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.False(t, f.ran(), "the repository is named, not found through commondir")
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
	f := newWorktreeFixture(t)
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
	f := newWorktreeFixture(t)
	slow := filepath.Join(filepath.Dir(f.hook), "slow.sh")
	require.NoError(t, os.WriteFile(slow, []byte("#!/bin/sh\nsleep 6 >/dev/null &\nexit 1\n"), 0o755))
	ws := filepath.Join(t.TempDir(), "repo")
	gitIn(t, filepath.Dir(ws), "clone", "-q", f.src, ws)
	gitIn(t, filepath.Dir(ws), "config", "--file", filepath.Join(ws, ".git", "config"), "core.fsmonitor", slow)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	_, _ = Command(ctx, ws, "status", "--porcelain").Output()
	assert.Less(t, time.Since(start), 4*time.Second, "the read outlived its context until the background process exited")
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
