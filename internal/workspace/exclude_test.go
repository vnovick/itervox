package workspace_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestExcludePathsInALinkedWorktree (packs §5.2): in a linked worktree the
// lines go to the repository's common info/exclude (where git reads them
// for every worktree), so files a run delivers there are never committable;
// adding the same lines again changes nothing.
func TestExcludePathsInALinkedWorktree(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	require.NoError(t, os.MkdirAll(main, 0o755))
	git := func(dir string, args ...string) string {
		out, err := gitexec.Command(t.Context(), dir, args...).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git(main, "init", "-q")
	git(main, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	linked := filepath.Join(root, "linked")
	git(main, "worktree", "add", "-q", linked)

	lines := []string{"/.agents/skills/secfix.sarif/", "/.claude/skills/secfix.sarif/"}
	require.NoError(t, workspace.ExcludePaths(t.Context(), linked, lines))
	require.NoError(t, workspace.ExcludePaths(t.Context(), linked, lines))
	for _, rel := range []string{".agents/skills/secfix.sarif/SKILL.md", ".claude/skills/secfix.sarif/SKILL.md"} {
		p := filepath.Join(linked, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
	}
	assert.Empty(t, git(linked, "status", "--porcelain", "--untracked-files=all"))

	data, err := os.ReadFile(filepath.Join(main, ".git", "info", "exclude"))
	require.NoError(t, err)
	for _, l := range lines {
		assert.Equal(t, 1, strings.Count(string(data), l+"\n"), "written once, to the common exclude file: %s", l)
	}
}
