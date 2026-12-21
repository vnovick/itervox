//go:build unix

package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestDiffAgainstBaseNeverRunsTheAgentsSettings: the worktree diff the
// Changes tab and related work read runs git in an agent's worktree. An
// agent that pointed its worktree's .git, or the commondir file of its
// private git directory, at a repository it made (one whose
// core.fsmonitor and clean filter run a program) gets nothing run: the
// rewritten .git is refused, the rewritten commondir ignored. Both kinds
// of worktree mode: a bare clone (workspace.clone_url) and the repository
// at the workspace root.
func TestDiffAgainstBaseNeverRunsTheAgentsSettings(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) (*workspace.Manager, string){
		"bare clone": bareWorktreeManager, "repository at the root": worktreeManager,
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _ := mk(t)
			ctx := context.Background()
			ws, err := mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
			require.NoError(t, err)
			_, err = workspace.DiffAgainstBase(ctx, ws.Path, []string{"main"})
			require.NoError(t, err, "an untouched worktree diffs")
			// A tracked file, so a later change to it is hashed through the
			// agent's filter: core.fsmonitor alone is always off here.
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, "tracked.txt"), []byte("a\n"), 0o644))
			for _, args := range [][]string{{"add", "tracked.txt"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "work"}} {
				out, err := gitexec.Command(ctx, ws.Path, args...).CombinedOutput()
				require.NoError(t, err, "git %v: %s", args, out)
			}
			out, err := gitexec.Command(ctx, ws.Path, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir").Output()
			require.NoError(t, err)
			dirs := strings.Fields(string(out))
			require.Len(t, dirs, 2)
			privateDir, common := dirs[0], dirs[1]

			// What the agent can write: a repository of its own in its
			// worktree, with settings that run a program, and a
			// .gitattributes that applies its filter.
			outside := t.TempDir()
			marker, hook := filepath.Join(outside, "ran.txt"), filepath.Join(outside, "hook.sh")
			require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho ran >> "+marker+"\ncat\n"), 0o755))
			repo := filepath.Join(ws.Path, ".agent-git")
			run := func(args ...string) {
				out, err := gitexec.Command(ctx, outside, args...).CombinedOutput()
				require.NoError(t, err, "git %v: %s", args, out)
			}
			run("clone", "-q", "--bare", common, repo)
			cfg := filepath.Join(repo, "config")
			run("config", "--file", cfg, "core.bare", "false")
			run("config", "--file", cfg, "core.fsmonitor", hook)
			run("config", "--file", cfg, "filter.agent.clean", hook)
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, ".gitattributes"), []byte("* filter=agent\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, "touched.txt"), []byte("x\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, "tracked.txt"), []byte("changed by the agent\n"), 0o644))
			ran := func() bool {
				_, err := os.Stat(marker)
				_ = os.Remove(marker)
				return err == nil
			}

			dotGit := filepath.Join(ws.Path, ".git")
			orig, err := os.ReadFile(dotGit)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(dotGit, []byte("gitdir: "+repo+"\n"), 0o644))
			_, err = workspace.DiffAgainstBase(ctx, ws.Path, []string{"main"})
			assert.Error(t, err, "a worktree whose .git names another repository is refused")
			assert.False(t, ran(), "the agent's settings did not run")
			require.NoError(t, os.WriteFile(dotGit, orig, 0o644))

			commondir := filepath.Join(privateDir, "commondir")
			was, err := os.ReadFile(commondir)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(commondir, []byte(repo+"\n"), 0o644))
			run("--git-dir="+privateDir, "--work-tree="+ws.Path, "diff", "--stat", "main", "--")
			require.True(t, ran(), "control: git that follows commondir runs the agent's filter")
			sum, err := workspace.DiffAgainstBase(ctx, ws.Path, []string{"main"})
			require.NoError(t, err, "commondir is ignored: the repository is named")
			assert.NotEmpty(t, sum.Files)
			assert.False(t, ran(), "the agent's settings did not run")
			require.NoError(t, os.WriteFile(commondir, was, 0o644))
		})
	}
}

// TestGhInAnAgentWorktreeNamesItsRepository: Itervox runs gh in an agent's
// worktree to find and open its pull request, and gh runs git there itself
// (git status included). An agent that pointed its private git
// directory's commondir at a repository it made (one whose core.fsmonitor
// runs a program) gets nothing run: gh's git is told the worktree's
// repository. A rewritten .git keeps gh from running at all. This holds
// for the daemon's worktrees and for itervox run's (GuardRunWorktrees); a
// worktree of an unregistered checkout is the control, where the same
// rewrite runs the program.
func TestGhInAnAgentWorktreeNamesItsRepository(t *testing.T) {
	ctx := context.Background()
	bin, logs := t.TempDir(), t.TempDir()
	calls := filepath.Join(logs, "gh-calls.txt")
	fakeGh := "#!/bin/sh\nprintf 'GIT_DIR=%s\\n' \"$GIT_DIR\" >> " + calls + "\ngit status --porcelain >/dev/null 2>&1\necho https://github.com/o/r/pull/7\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGh), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ghRuns := func() int {
		raw, err := os.ReadFile(calls)
		if err != nil {
			return 0
		}
		return strings.Count(string(raw), "\n")
	}

	daemonWorktree := func(t *testing.T) string {
		mgr, _ := worktreeManager(t)
		ws, err := mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
		require.NoError(t, err)
		return ws.Path
	}
	runWorktree := func(guard bool) func(t *testing.T) string {
		return func(t *testing.T) string {
			_, clone := checkoutRig(t)
			if guard {
				workspace.GuardRunWorktrees(clone)
			}
			ws, err := (&workspace.CheckoutProvider{Dir: clone, Worktree: true}).EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
			require.NoError(t, err)
			return ws.Path
		}
	}
	for _, tc := range []struct {
		name   string
		make   func(*testing.T) string
		pinned bool
	}{
		{"daemon worktree", daemonWorktree, true},
		{"itervox run worktree", runWorktree(true), true},
		{"control: unregistered checkout", runWorktree(false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := tc.make(t)
			out, err := gitexec.Command(ctx, ws, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir").Output()
			require.NoError(t, err)
			dirs := strings.Fields(string(out))
			require.Len(t, dirs, 2)
			privateDir, common := dirs[0], dirs[1]

			outside := t.TempDir()
			marker, hook := filepath.Join(outside, "ran.txt"), filepath.Join(outside, "hook.sh")
			require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho ran >> "+marker+"\nexit 1\n"), 0o755))
			repo := filepath.Join(ws, ".agent-git")
			for _, args := range [][]string{
				{"clone", "-q", "--bare", common, repo},
				{"config", "--file", filepath.Join(repo, "config"), "core.bare", "false"},
				{"config", "--file", filepath.Join(repo, "config"), "core.fsmonitor", hook},
			} {
				out, err := gitexec.Command(ctx, outside, args...).CombinedOutput()
				require.NoError(t, err, "git %v: %s", args, out)
			}
			ran := func() bool { _, err := os.Stat(marker); return err == nil }

			commondir := filepath.Join(privateDir, "commondir")
			was, err := os.ReadFile(commondir)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(commondir, []byte(repo+"\n"), 0o644))
			url, err := workspace.CreatePR(ctx, ws, "itervox/eng-1", "main", "t", "b")
			require.NoError(t, err)
			assert.Equal(t, "https://github.com/o/r/pull/7", url)
			if !tc.pinned {
				assert.True(t, ran(), "control: gh's git followed the rewritten commondir")
				return
			}
			assert.Equal(t, "https://github.com/o/r/pull/7", workspace.FindOpenPRURLForBranch(ctx, ws, "itervox/eng-1"))
			assert.False(t, ran(), "gh's git is told the repository, not sent through commondir")
			raw, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Contains(t, string(raw), "GIT_DIR="+privateDir+"\n")
			require.NoError(t, os.WriteFile(commondir, was, 0o644))

			dotGit := filepath.Join(ws, ".git")
			orig, err := os.ReadFile(dotGit)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(dotGit, []byte("gitdir: "+repo+"\n"), 0o644))
			before := ghRuns()
			_, err = workspace.CreatePR(ctx, ws, "itervox/eng-1", "main", "t", "b")
			require.Error(t, err, "a worktree whose .git names another repository is refused")
			assert.Contains(t, err.Error(), "is not a worktree of")
			assert.Empty(t, workspace.FindOpenPRURLForBranch(ctx, ws, "itervox/eng-1"))
			assert.Equal(t, before, ghRuns(), "gh never ran")
			assert.False(t, ran())
			require.NoError(t, os.WriteFile(dotGit, orig, 0o644))
		})
	}
}

// TestReloadFromDirectoryModeKeepsWorktreesPinned: the daemon builds a
// workspace manager for each config generation in one process, and each
// registers its root with gitexec. After a reload from directory mode to
// worktree mode on the same root (what the load error for isolation:
// process in directory mode asks for), the first generation's root must
// not hide the worktrees container: the agent's rewritten commondir is
// still ignored, so its clean filter never runs as the daemon. The control
// follows the rewritten commondir, as unpinned git does, and runs it.
func TestReloadFromDirectoryModeKeepsWorktreesPinned(t *testing.T) {
	for name, cloneURL := range map[string]func(*testing.T) string{
		"repository at the root": func(*testing.T) string { return "" },
		"bare clone":             setupUpstreamRepo,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root, url := t.TempDir(), cloneURL(t)
			if url == "" {
				initGitRepo(t, root)
			}
			gen := func(worktree bool) *workspace.Manager {
				cfg := &config.Config{}
				cfg.Workspace.Root, cfg.Workspace.Worktree = root, worktree
				cfg.Workspace.CloneURL, cfg.Workspace.BaseBranch = url, "main"
				return workspace.NewManager(cfg)
			}
			_ = gen(false) // the generation before the reload
			mgr := gen(true)
			ws, err := mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
			require.NoError(t, err)
			git := func(dir string, args ...string) {
				t.Helper()
				args = append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)
				out, err := gitexec.Command(ctx, dir, args...).CombinedOutput()
				require.NoError(t, err, "git %v: %s", args, out)
			}
			// The agent commits a file, as agents do.
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, "tracked.txt"), []byte("a\n"), 0o644))
			git(ws.Path, "add", "tracked.txt")
			git(ws.Path, "commit", "-q", "-m", "work")

			out, err := gitexec.Command(ctx, ws.Path, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir").Output()
			require.NoError(t, err)
			dirs := strings.Fields(string(out))
			require.Len(t, dirs, 2)
			privateDir, common := dirs[0], dirs[1]
			// Then points its private git directory's commondir at a
			// repository it made, whose clean filter runs a program, and
			// changes the file under that filter.
			outside := t.TempDir()
			marker, hook := filepath.Join(outside, "ran.txt"), filepath.Join(outside, "hook.sh")
			require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho ran >> "+marker+"\ncat\n"), 0o755))
			repo := filepath.Join(ws.Path, ".agent-git")
			git(outside, "clone", "-q", "--bare", common, repo)
			git(outside, "config", "--file", filepath.Join(repo, "config"), "core.bare", "false")
			git(outside, "config", "--file", filepath.Join(repo, "config"), "filter.agent.clean", hook)
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, ".gitattributes"), []byte("* filter=agent\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(ws.Path, "tracked.txt"), []byte("changed by the agent\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(privateDir, "commondir"), []byte(repo+"\n"), 0o644))
			ran := func() bool {
				_, err := os.Stat(marker)
				_ = os.Remove(marker)
				return err == nil
			}

			// Control: git that follows the rewritten commondir runs it.
			git(outside, "--git-dir="+privateDir, "--work-tree="+ws.Path, "diff", "--stat", "main", "--")
			require.True(t, ran(), "the agent's filter ran: the test would catch the escape")

			sum, err := workspace.DiffAgainstBase(ctx, ws.Path, []string{"main"})
			require.NoError(t, err, "commondir is ignored: the repository is named")
			assert.NotEmpty(t, sum.Files)
			assert.False(t, ran(), "the agent's clean filter did not run as the daemon")
		})
	}
}

// TestEnsureWorkspaceRefusesAWorktreeGitIsNotRunIn: no agent starts in a
// worktree the daemon cannot run git in (the checks after a run all read
// it). A repository that turns on per-worktree settings (as `git
// sparse-checkout set` does) refuses a new worktree and a reused one, and
// so does a reused worktree whose .git an earlier run rewrote, each with
// the reason. Nothing is removed.
func TestEnsureWorkspaceRefusesAWorktreeGitIsNotRunIn(t *testing.T) {
	ctx := context.Background()
	mgr, root := worktreeManager(t)
	ws, err := mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.NoError(t, err, "control: an untouched worktree")

	dotGit := filepath.Join(ws.Path, ".git")
	orig, err := os.ReadFile(dotGit)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(dotGit, []byte("gitdir: "+t.TempDir()+"\n"), 0o644))
	_, err = mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.Error(t, err, "a reused worktree whose .git was rewritten")
	assert.True(t, gitexec.Refused(err), "%v", err)
	assert.Contains(t, err.Error(), "no agent starts there")
	assert.DirExists(t, ws.Path, "the worktree is kept")
	require.NoError(t, os.WriteFile(dotGit, orig, 0o644))

	out, err := gitexec.Command(ctx, root, "config", "extensions.worktreeConfig", "true").CombinedOutput()
	require.NoError(t, err, "%s", out)
	_, err = mgr.EnsureWorkspace(ctx, "ENG-1", "itervox/eng-1")
	require.Error(t, err, "a reused worktree of a repository with per-worktree settings")
	assert.True(t, gitexec.Refused(err), "%v", err)
	_, err = mgr.EnsureWorkspace(ctx, "ENG-2", "itervox/eng-2")
	require.Error(t, err, "a new worktree of that repository")
	assert.True(t, gitexec.Refused(err), "%v", err)
	assert.Contains(t, err.Error(), "extensions.worktreeConfig")
}
