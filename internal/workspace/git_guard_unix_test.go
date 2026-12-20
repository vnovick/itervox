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
			ran := func() bool { _, err := os.Stat(marker); return err == nil }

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
			sum, err := workspace.DiffAgainstBase(ctx, ws.Path, []string{"main"})
			require.NoError(t, err, "commondir is ignored: the repository is named")
			assert.NotEmpty(t, sum.Files)
			assert.False(t, ran(), "the agent's settings did not run")
			require.NoError(t, os.WriteFile(commondir, was, 0o644))
		})
	}
}
