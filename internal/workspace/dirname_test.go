package workspace_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// #400: a workspace folder name holds only [A-Za-z0-9._-] and is the
// identifier's alone.
func TestDirName(t *testing.T) {
	cases := []struct{ id, want string }{
		{"#12", "_12"},
		{"12", "12"},
		{"_12", "___12.5F"},
		{"#_12", "____12.235F"},
		{"##12", "____12.2323"},
		{"#", "_"},
		{"ENG-12", "ENG-12"},
		{"MY_PROJ-3", "MY_PROJ-3"},
		{"a.b-c", "a.b-c"},
		{"owner/repo#12", "__owner_repo_12.2F23"},
		{"fix login", "__fix_login.20"},
		{"a?b", "__a_b.3F"},
		{"50%", "__50_.25"},
		{"x&y", "__x_y.26"},
		{"é", "___.U0000E9"},
		{"a\xffb", "__a_b.XFF"},
		{"", "__."},
		{".", "__.."},
		{"..", "__..."},
	}
	for _, tc := range cases {
		got := workspace.DirName(tc.id)
		assert.Equal(t, tc.want, got, "DirName(%q)", tc.id)
		back, ok := workspace.IdentifierFromDirName(got)
		assert.True(t, ok, "IdentifierFromDirName(%q)", got)
		assert.Equal(t, tc.id, back, "IdentifierFromDirName(%q)", got)
	}
}

func TestDirNameNeverCollides(t *testing.T) {
	ids := []string{"#12", "12", "_12", "__12", "#_12", "_#12", "##12", "#12#", "#12_",
		"owner/repo#12", "owner_repo_12", "owner_repo#12", "owner/repo_12", "_owner_repo_12.2F23",
		"ENG-12", "eng-12", "ENG_12", "ENG 12", "ENG?12", "ENG%12", "ENG#12", "", ".", "..", "_", "#",
		"__.", "_.", "#.", "é", "é", "a\xffb", "aÿb"}
	seen := map[string]string{}
	for _, id := range ids {
		name := workspace.DirName(id)
		if other, dup := seen[name]; dup {
			t.Errorf("DirName(%q) = DirName(%q) = %q", id, other, name)
		}
		seen[name] = id
		assertSafeName(t, id, name)
	}
}

func assertSafeName(t *testing.T, id, name string) {
	t.Helper()
	assert.NotContains(t, []string{"", ".", ".."}, name, "DirName(%q)", id)
	for _, c := range []byte(name) {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			t.Fatalf("DirName(%q) = %q holds %q", id, name, c)
		}
	}
}

// A name no identifier has is refused, a folder an earlier version named
// after the identifier as is among them.
func TestIdentifierFromDirNameRefuses(t *testing.T) {
	for _, name := range []string{"#12", "", ".", "..", "__", "__x", "__a_.5f", "__a_.41", "__a.", "__a_.", "__a_.2323",
		"__a_.U000041", "__a_.X41", "__a_.UFFFFFF", "a b", "owner/repo#12"} {
		_, ok := workspace.IdentifierFromDirName(name)
		assert.False(t, ok, "IdentifierFromDirName(%q)", name)
	}
}

func FuzzDirName(f *testing.F) {
	for _, s := range []string{"#12", "12", "_12", "owner/repo#12", "a\xffb", "é", "", ".", "__a_.20"} {
		f.Add(s, s+"_")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		na, nb := workspace.DirName(a), workspace.DirName(b)
		if a != b && na == nb {
			t.Fatalf("DirName(%q) = DirName(%q) = %q", a, b, na)
		}
		assertSafeName(t, a, na)
		if back, ok := workspace.IdentifierFromDirName(na); !ok || back != a {
			t.Fatalf("IdentifierFromDirName(DirName(%q)) = %q, %v", a, back, ok)
		}
		if id, ok := workspace.IdentifierFromDirName(a); ok && workspace.DirName(id) != a {
			t.Fatalf("IdentifierFromDirName(%q) = %q, whose DirName is %q", a, id, workspace.DirName(id))
		}
	})
}

// A GitHub issue's worktree is worktrees/_12 (Vite cannot serve under a
// `#` folder); "_12" is another issue with its own worktree; branches are
// named as before.
func TestEnsureWorktree_GitHubIdentifierFolder(t *testing.T) {
	mgr, root := worktreeManager(t)
	ctx := context.Background()
	gh, err := mgr.EnsureWorkspace(ctx, "#12", workspace.ResolveWorktreeBranch(nil, "#12"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "worktrees", "_12"), gh.Path)
	assert.Equal(t, "itervox/12", workspace.GetCurrentBranch(ctx, gh.Path))
	assert.Equal(t, gh.Path, mgr.ResolvePath("#12"))

	other, err := mgr.EnsureWorkspace(ctx, "_12", "itervox/underscore-12")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "worktrees", "___12.5F"), other.Path)
	assert.True(t, other.CreatedNow, "not #12's worktree")

	require.NoError(t, mgr.RemoveWorkspace(ctx, "#12", "itervox/12"))
	assert.NoDirExists(t, gh.Path)
	assert.DirExists(t, other.Path)
}

// addLegacyWorktree makes the worktree an earlier version made for id:
// <root>/worktrees/<id>.
func addLegacyWorktree(t *testing.T, root, id, branch string) string {
	t.Helper()
	path := filepath.Join(root, "worktrees", id)
	out, err := gitexec.Command(context.Background(), root, "-C", root, "worktree", "add", path, "-b", branch).CombinedOutput()
	require.NoError(t, err, string(out))
	return path
}

// An issue's worktree an earlier version made under its own name is still
// its worktree: reused, resolved and removed where it is, never moved.
func TestEnsureWorktree_ReusesEarlierFolderName(t *testing.T) {
	mgr, root := worktreeManager(t)
	ctx := context.Background()
	legacy := addLegacyWorktree(t, root, "#12", "itervox/12")
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "work.txt"), []byte("unsaved"), 0o644))

	ws, err := mgr.EnsureWorkspace(ctx, "#12", "itervox/12")
	require.NoError(t, err)
	assert.Equal(t, legacy, ws.Path)
	assert.False(t, ws.CreatedNow)
	assert.FileExists(t, filepath.Join(legacy, "work.txt"))
	assert.NoDirExists(t, filepath.Join(root, "worktrees", "_12"))
	assert.Equal(t, legacy, mgr.ResolvePath("#12"))

	require.NoError(t, mgr.RemoveWorkspace(ctx, "#12", ""))
	assert.NoDirExists(t, legacy)
	ws, err = mgr.EnsureWorkspace(ctx, "#12", "itervox/12")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "worktrees", "_12"), ws.Path, "a new one gets the new name")
}

// A legacy-named folder is taken only when it is a worktree and the new
// one does not exist, and a folder another issue's new name may be is
// never taken.
func TestEnsureWorktree_EarlierFolderNameLimits(t *testing.T) {
	ctx := context.Background()
	t.Run("not a worktree", func(t *testing.T) {
		mgr, root := worktreeManager(t)
		plain := filepath.Join(root, "worktrees", "#12")
		require.NoError(t, os.MkdirAll(plain, 0o755))
		assert.Equal(t, filepath.Join(root, "worktrees", "_12"), mgr.ResolvePath("#12"))
		ws, err := mgr.EnsureWorkspace(ctx, "#12", "itervox/12")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(root, "worktrees", "_12"), ws.Path)
		assert.DirExists(t, plain, "left alone")
	})
	t.Run("new name wins", func(t *testing.T) {
		mgr, root := worktreeManager(t)
		legacy := addLegacyWorktree(t, root, "#12", "itervox/old-12")
		current := addLegacyWorktree(t, root, "_12", "itervox/12") // #12's new name
		assert.Equal(t, current, mgr.ResolvePath("#12"))
		ws, err := mgr.EnsureWorkspace(ctx, "#12", "itervox/12")
		require.NoError(t, err)
		assert.Equal(t, current, ws.Path)
		assert.DirExists(t, legacy, "never removed")
	})
	t.Run("ambiguous name", func(t *testing.T) {
		mgr, root := worktreeManager(t)
		// worktrees/_12 is #12's worktree now; issue "_12" (whose earlier
		// folder had that name) must not take it.
		held := addLegacyWorktree(t, root, "_12", "itervox/12")
		assert.Equal(t, filepath.Join(root, "worktrees", "___12.5F"), mgr.ResolvePath("_12"))
		assert.Equal(t, held, mgr.ResolvePath("#12"))
	})
	t.Run("nested earlier name", func(t *testing.T) {
		mgr, root := worktreeManager(t)
		legacy := addLegacyWorktree(t, root, "owner/repo#12", "itervox/owner-repo-12")
		assert.Equal(t, legacy, mgr.ResolvePath("owner/repo#12"))
		// A path that is not plain is never looked up.
		assert.Equal(t, filepath.Join(root, "worktrees", workspace.DirName("owner/../owner/repo#12")),
			mgr.ResolvePath("owner/../owner/repo#12"))
	})
}

// itervox run's worktree and the plain layout's directory get the same name.
func TestDirNameInEveryLayout(t *testing.T) {
	p := &workspace.CheckoutProvider{Dir: "/co", Worktree: true}
	assert.Equal(t, filepath.Join("/co", ".itervox", "run", "worktrees", "_12"), p.ResolvePath("#12"))
	assert.Equal(t, filepath.Join("/co", ".itervox", "run", "worktrees", "___12.5F"), p.ResolvePath("_12"))
	assert.Equal(t, filepath.Join("/r", "_12"), workspace.WorkspacePath("/r", "#12"))
	assert.Equal(t, filepath.Join("/r", "___12.5F"), workspace.WorkspacePath("/r", "_12"))
	assert.Equal(t, filepath.Join("/r", "12"), workspace.WorkspacePath("/r", "12"))
	assert.False(t, strings.Contains(workspace.WorkspacePath("/r", "a b?c"), " "))
}

// before_remove runs in the worktree being removed, an earlier version's
// folder included.
func TestRemoveWorkspace_HookRunsInEarlierFolder(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	legacy := addLegacyWorktree(t, root, "#12", "itervox/12")
	out := filepath.Join(t.TempDir(), "pwd")
	cfg := &config.Config{}
	cfg.Workspace.Root = root
	cfg.Workspace.Worktree = true
	cfg.Hooks.BeforeRemove = "pwd > '" + out + "'"
	mgr := workspace.NewManager(cfg)
	require.NoError(t, mgr.RemoveWorkspace(context.Background(), "#12", ""))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	if runtime.GOOS == "windows" {
		// The hook's shell (Git Bash) prints a POSIX path: /tmp/…/worktrees/#12.
		assert.True(t, strings.HasSuffix(strings.TrimSpace(string(got)), "/worktrees/#12"), "hook ran in %q", got)
	} else {
		real, err := filepath.EvalSymlinks(filepath.Dir(legacy))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(real, "#12"), strings.TrimSpace(string(got)))
	}
	assert.NoDirExists(t, legacy)
}

// A legacy worktree that cannot be looked at is an error naming it, never
// taken as missing (which would make a second worktree beside it).
func TestWorktreeDir_UnreadableEarlierFolderIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	mgr, root := worktreeManager(t)
	ctx := context.Background()
	legacy := addLegacyWorktree(t, root, "#12", "itervox/12")
	require.NoError(t, os.Chmod(legacy, 0))
	t.Cleanup(func() { _ = os.Chmod(legacy, 0o755) })

	_, err := mgr.WorkspaceDir("#12")
	require.ErrorContains(t, err, legacy)
	assert.Equal(t, legacy, mgr.ResolvePath("#12"), "the folder in the way, not the new name")
	_, err = mgr.EnsureWorkspace(ctx, "#12", "itervox/12")
	require.ErrorContains(t, err, legacy)
	require.Error(t, mgr.RemoveWorkspace(ctx, "#12", ""))
	assert.NoDirExists(t, filepath.Join(root, "worktrees", "_12"), "no second worktree")
	require.NoError(t, os.Chmod(legacy, 0o755))
	assert.DirExists(t, legacy)
}

func TestWorktreeDir_UnreadableWorktreesFolderIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	mgr, root := worktreeManager(t)
	dir := filepath.Join(root, "worktrees")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	_, err := mgr.WorkspaceDir("ENG-1")
	require.ErrorContains(t, err, "cannot look at")
	_, err = mgr.EnsureWorkspace(context.Background(), "ENG-1", "itervox/eng-1")
	require.ErrorContains(t, err, "cannot look at", "the stat failure itself, not a later git one")
}

// Plain-directory mode: a directory an earlier version made under
// SanitizeKey is still the issue's when no other identifier's DirName is
// that name; one that may be another issue's is left alone.
func TestPlainDir_EarlierDirectoryName(t *testing.T) {
	ctx := context.Background()
	t.Run("unambiguous", func(t *testing.T) {
		mgr, root := testManager(t)
		legacy := filepath.Join(root, workspace.SanitizeKey("__a b"))
		require.NoError(t, os.MkdirAll(legacy, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(legacy, "work.txt"), []byte("x"), 0o644))
		ws, err := mgr.EnsureWorkspace(ctx, "__a b", "")
		require.NoError(t, err)
		assert.Equal(t, legacy, ws.Path)
		assert.False(t, ws.CreatedNow)
		assert.Equal(t, legacy, mgr.ResolvePath("__a b"))
		require.NoError(t, mgr.RemoveWorkspace(ctx, "__a b", ""))
		assert.NoDirExists(t, legacy)
	})
	t.Run("may be another issue's", func(t *testing.T) {
		mgr, root := testManager(t)
		taken := filepath.Join(root, "_12") // "_12"'s old name, and "#12"'s name
		require.NoError(t, os.MkdirAll(taken, 0o755))
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })
		ws, err := mgr.EnsureWorkspace(ctx, "_12", "")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(root, "___12.5F"), ws.Path)
		assert.True(t, ws.CreatedNow)
		assert.DirExists(t, taken)
		assert.Contains(t, logs.String(), "not reusing a directory")
		assert.Equal(t, taken, mgr.ResolvePath("#12"))
	})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode-0 directory")
		}
		mgr, root := testManager(t)
		require.NoError(t, os.Chmod(root, 0))
		t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
		_, err := mgr.WorkspaceDir("__a b")
		require.Error(t, err)
		_, err = mgr.WorkspaceDir("ENG-1")
		require.ErrorContains(t, err, "cannot look at")
	})
}

// Agent logs are kept per issue under the same collision-free name.
func TestIssueLogDir(t *testing.T) {
	assert.Equal(t, filepath.Join("/logs", "_12"), workspace.IssueLogDir("/logs", "#12"))
	assert.Equal(t, filepath.Join("/logs", "___12.5F"), workspace.IssueLogDir("/logs", "_12"))
	assert.Equal(t, filepath.Join("/logs", "ENG-1"), workspace.IssueLogDir("/logs", "ENG-1"))
}

// The earlier folder of a nested name sits in a folder of its own; when
// that one cannot be looked at, it is an error too.
func TestWorktreeDir_UnreadableNestedEarlierFolderIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	mgr, root := worktreeManager(t)
	addLegacyWorktree(t, root, "owner/repo#12", "itervox/owner-repo-12")
	owner := filepath.Join(root, "worktrees", "owner")
	require.NoError(t, os.Chmod(owner, 0))
	t.Cleanup(func() { _ = os.Chmod(owner, 0o755) })
	_, err := mgr.WorkspaceDir("owner/repo#12")
	require.ErrorContains(t, err, "an earlier worktree of owner/repo#12")
}
