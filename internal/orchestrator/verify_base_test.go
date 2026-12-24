package orchestrator

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/tracker"
)

// baseRedRepo is a repository whose main has check.sh = baseCheck, with a
// feat branch checked out on it. It returns the directory, main's commit and
// main's commit as a recorded base (localBase); then the "agent" replaces
// check.sh with headCheck (when set) and commits a change (when commit).
func baseRedRepo(t *testing.T, baseCheck, headCheck string, commit bool) (dir, base string, recorded verifyBaseRecord, git func(args ...string) string) {
	t.Helper()
	dir, git = splitGitRepo(t)
	writeRepoFile(t, dir, "check.sh", baseCheck)
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feat")
	recorded = localBase(t, dir, base)
	if headCheck != "" {
		writeRepoFile(t, dir, "check.sh", headCheck)
	}
	if commit {
		writeRepoFile(t, dir, "feature.txt", "work\n")
		git("add", "-A")
		git("commit", "-q", "-m", "feature")
	}
	return dir, base, recorded, git
}

var (
	baseChecks = []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}
	baseRun    = verifyRun{issue: domain.Issue{Identifier: "ENG-1"}, runID: "r", profile: "p"}
)

// localBase is commit of dir as a recorded base (its tree read with git).
func localBase(t *testing.T, dir, commit string) verifyBaseRecord {
	t.Helper()
	tree, err := gitLine(context.Background(), dir, "rev-parse", commit+"^{tree}")
	require.NoError(t, err)
	return verifyBaseRecord{Base: commit, Tree: tree, Path: dir, RecordedAt: time.Now()}
}

func newBaseOrch(cfg *config.Config) *Orchestrator {
	o := New(cfg, tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
	o.logBuf = logbuffer.New()
	return o
}

func baseLogs(o *Orchestrator) string { return strings.Join(o.logBuf.Get("ENG-1"), "\n") }

// TestVerifyCheckRerunOnTheMergeBase (#390, acceptance 5): a verify check
// that fails the same way on the recorded merge base is base_red; one that
// passes there, fails differently, or cannot be compared is the run's own.
func TestVerifyCheckRerunOnTheMergeBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks are sh command lines")
	}
	for _, tc := range []struct {
		name      string
		baseCheck string
		headCheck string
		commit    bool
		want      bool
	}{
		{"red on the base too", "exit 3\n", "", true, true},
		{"green on the base", "exit 0\n", "exit 3\n", true, false},
		{"another exit code on the base", "exit 2\n", "exit 3\n", true, false},
		{"no commit beyond the base", "exit 3\n", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, base, recorded, _ := baseRedRepo(t, tc.baseCheck, tc.headCheck, tc.commit)
			require.Equal(t, base, recorded.Base)
			o := newBaseOrch(automationBaseCfg())
			v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
			require.False(t, v.ok(), "the check fails on the run's head")
			red, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
			assert.Equal(t, tc.want, ok)
			if tc.want {
				assert.Equal(t, base, red.Base)
				assert.Equal(t, "test", red.Name)
				assert.Contains(t, baseRedHoldContext(v, red), "Blocked on its base")
			}
		})
	}
}

// TestVerifyBaseIsNotTheAgentsToChoose (#390): the base is the one
// recorded at the worktree's first dispatch. A ref the agent moves, a
// replacement object it writes, a recorded base no longer in the head's
// history, a missing record, a tree that does not match, and isolation with
// workspace hooks all leave the run held as its own failure, each logged.
func TestVerifyBaseIsNotTheAgentsToChoose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks are sh command lines")
	}
	t.Run("a moved base ref", func(t *testing.T) {
		// Green on the base. The agent breaks the check in one commit, adds
		// another, then points main at the broken commit (red, not HEAD).
		dir, _, recorded, git := baseRedRepo(t, "exit 0\n", "exit 3\n", true)
		broken := git("rev-parse", "HEAD")
		writeRepoFile(t, dir, "more.txt", "more\n")
		git("add", "-A")
		git("commit", "-q", "-m", "more")
		git("branch", "-f", "main", broken)
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		require.Equal(t, broken, git("rev-parse", "main"), "a read of main now would pick the agent's commit")
		_, fromRefs := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, localBase(t, dir, broken))
		require.True(t, fromRefs, "so a base taken from main now would wrongly call the base red")
		_, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.False(t, ok, "the recorded base is used: green there, the failure is the run's")
	})
	t.Run("a replacement object for the recorded base", func(t *testing.T) {
		// Red on the base. The agent replaces the base commit with a green
		// one, so a checkout honouring refs/replace would see it pass.
		dir, base, recorded, git := baseRedRepo(t, "exit 3\n", "", true)
		git("checkout", "-q", "--orphan", "fake")
		writeRepoFile(t, dir, "check.sh", "exit 0\n")
		git("add", "check.sh")
		git("commit", "-q", "-m", "green")
		green := git("rev-parse", "HEAD")
		git("checkout", "-q", "-f", "feat")
		git("replace", base, green)
		require.Equal(t, "exit 0", git("show", base+":check.sh"), "plain git now sees the replacement")
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		red, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.True(t, ok, "the real base is checked out and is red: %s", baseLogs(o))
		assert.Equal(t, base, red.Base)
	})
	t.Run("a recorded tree that does not match", func(t *testing.T) {
		dir, _, recorded, _ := baseRedRepo(t, "exit 3\n", "", true)
		recorded.Tree = strings.Repeat("0", 40)
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.False(t, ok)
		assert.Contains(t, baseLogs(o), "is not the recorded tree")
	})
	t.Run("a recorded base that is no longer an ancestor", func(t *testing.T) {
		dir, _, recorded, git := baseRedRepo(t, "exit 3\n", "", true)
		git("checkout", "-q", "--orphan", "rewritten")
		git("commit", "-q", "-m", "history rewritten")
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.False(t, ok)
		assert.Contains(t, baseLogs(o), "no longer an ancestor of its head")
	})
	t.Run("an ancestry test that fails is not an answer", func(t *testing.T) {
		dir, _, recorded, _ := baseRedRepo(t, "exit 3\n", "", true)
		recorded.Base = strings.Repeat("d", 40) // not in the repository
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.False(t, ok)
		assert.Contains(t, baseLogs(o), "cannot be told")
		assert.NotContains(t, baseLogs(o), "no longer an ancestor")
	})
	t.Run("no recorded base", func(t *testing.T) {
		dir, _, _, _ := baseRedRepo(t, "exit 3\n", "", true)
		o := newBaseOrch(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, verifyBaseRecord{})
		assert.False(t, ok)
		assert.Contains(t, baseLogs(o), "no base was read from the remote")
	})
	t.Run("a HEAD that cannot be read is logged", func(t *testing.T) {
		o := newBaseOrch(automationBaseCfg())
		v := verifyVerdict{Failed: []string{"x"}, Records: []attest.Record{{Kind: attest.KindCheck, Name: "test", ExitCode: 3}}}
		_, ok := o.verifyFailsOnBase(context.Background(), t.TempDir(), baseRun, baseChecks, v, verifyBaseRecord{Base: "abc", Tree: "def"})
		assert.False(t, ok)
		assert.Contains(t, baseLogs(o), "the worktree's HEAD cannot be read")
	})
	t.Run("isolation with workspace hooks", func(t *testing.T) {
		dir, _, recorded, _ := baseRedRepo(t, "exit 3\n", "", true)
		cfg := automationBaseCfg()
		cfg.Hooks.AfterCreate = "touch hook-ran"
		o := newBaseOrch(cfg)
		v := o.runVerifyChecks(context.Background(), dir, baseRun, baseChecks)
		isoCtx := agent.WithIsolation(context.Background(), &agent.Isolation{})
		_, ok := o.verifyFailsOnBase(isoCtx, dir, baseRun, baseChecks, v, recorded)
		assert.False(t, ok, "the hooks cannot be confined: no rerun")
		assert.Contains(t, baseLogs(o), "the workspace hooks cannot run inside the run's isolation")
		assert.NotContains(t, baseLogs(o), "running hooks.after_create", "no hook ran")
		_, ok = o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, recorded)
		assert.True(t, ok, "without isolation the hooks run as they do for any workspace")
	})
}

// remoteRepo is a repository dir (on branch feat) whose origin is a bare
// repository holding main = check.sh with baseCheck. It returns dir, the
// bare repository, main's commit and a git runner for dir.
func remoteRepo(t *testing.T, baseCheck string) (dir, bare, base string, git func(args ...string) string) {
	t.Helper()
	dir, git = splitGitRepo(t)
	bare = filepath.Join(t.TempDir(), "remote.git")
	require.NoError(t, gitexec.Command(context.Background(), filepath.Dir(bare), "init", "-q", "--bare", "-b", "main", bare).Run())
	writeRepoFile(t, dir, "check.sh", baseCheck)
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	git("remote", "add", "origin", bare)
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "feat")
	return dir, bare, base, git
}

// pushToBare commits file=content in a fresh clone of bare and pushes it
// to ref; it returns the commit.
func pushToBare(t *testing.T, bare, ref, file, content string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	require.NoError(t, gitexec.Command(context.Background(), filepath.Dir(clone), "clone", "-q", bare, clone).Run())
	run := func(args ...string) string {
		out, err := gitexec.Command(context.Background(), clone, args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	writeRepoFile(t, clone, file, content)
	run("add", "-A")
	run("commit", "-q", "-m", "pushed "+file)
	run("push", "-q", "-f", "origin", "HEAD:"+ref)
	return run("rev-parse", "HEAD")
}

// TestVerifyBaseFromTheRemote (#390): the base is the base branch's head
// as the operator's remote (workspace.clone_url) reports it exactly, kept
// per worktree. A moved local ref, a repointed origin, decoy refs and a
// repository planted in the temp dir do not change it; no clone_url, an
// unreadable remote, a remote base missing locally or not under the head,
// and a stacked worktree give no base, each logged with its cause.
func TestVerifyBaseFromTheRemote(t *testing.T) {
	ctx := context.Background()
	branches := []string{"main"}
	withURL := func(url string) *Orchestrator {
		cfg := automationBaseCfg()
		cfg.Workspace.CloneURL = url
		return newBaseOrch(cfg)
	}

	t.Run("the remote's head, kept even when the remote moves on", func(t *testing.T) {
		dir, bare, base, git := remoteRepo(t, "exit 0\n")
		file := filepath.Join(t.TempDir(), "verify_bases.json")
		o := withURL(bare)
		o.SetVerifyBasesFile(file)
		require.Equal(t, base, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		// The agent moves local main; someone pushes a new main.
		writeRepoFile(t, dir, "x.txt", "x\n")
		git("add", "-A")
		git("commit", "-q", "-m", "agent")
		git("branch", "-f", "main", "HEAD")
		moved := pushToBare(t, bare, "refs/heads/main", "later.txt", "later\n")
		require.NotEqual(t, base, moved)
		assert.Equal(t, base, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base, "the same daemon keeps its record")
		o.flushPersistence()
		restarted := withURL(bare)
		restarted.SetVerifyBasesFile(file)
		assert.Equal(t, base, restarted.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base,
			"a fresh daemon with the record file keeps it")
		blank := withURL(bare)
		assert.Empty(t, blank.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base,
			"with no record the remote's new head is read: not local, so no base, and never the moved local main")
		assert.Contains(t, baseLogs(blank), "is not in the local repository or cannot be read")
	})
	t.Run("without clone_url nothing is read", func(t *testing.T) {
		dir, _, _, _ := remoteRepo(t, "exit 0\n")
		o := withURL("")
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		assert.Contains(t, baseLogs(o), "workspace.clone_url is not set")
	})
	t.Run("a repointed origin does not move clone_url's base", func(t *testing.T) {
		dir, bare, base, git := remoteRepo(t, "exit 0\n")
		fake, fgit := splitGitRepo(t)
		writeRepoFile(t, fake, "check.sh", "exit 3\n")
		fgit("add", "-A")
		fgit("commit", "-q", "-m", "fake")
		git("remote", "set-url", "origin", fake)
		assert.Equal(t, base, withURL(bare).verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
	})
	t.Run("only the exact ref counts", func(t *testing.T) {
		dir, bare, base, git := remoteRepo(t, "exit 0\n")
		// Decoys a pattern also matches, sorted ahead of the real main and
		// present locally, under the head.
		decoy := git("rev-parse", "HEAD")
		git("push", "-q", "origin", decoy+":refs/heads/evil/refs/heads/main")
		git("push", "-q", "origin", decoy+":refs/tags/main")
		assert.Equal(t, base, withURL(bare).verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		// With no exact main, decoys are not taken.
		bare2 := filepath.Join(t.TempDir(), "decoys.git")
		require.NoError(t, gitexec.Command(ctx, filepath.Dir(bare2), "init", "-q", "--bare", "-b", "trunk", bare2).Run())
		git("push", "-q", bare2, decoy+":refs/heads/evil/refs/heads/main")
		git("push", "-q", bare2, decoy+":refs/tags/main")
		o := withURL(bare2)
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		assert.Contains(t, baseLogs(o), "cannot be read from the remote (tried refs/heads/main, HEAD)")
	})
	t.Run("a repository planted in the temp dir is not read", func(t *testing.T) {
		dir, bare, base, _ := remoteRepo(t, "exit 0\n")
		fake, fgit := splitGitRepo(t)
		writeRepoFile(t, fake, "f.txt", "fake\n")
		fgit("add", "-A")
		fgit("commit", "-q", "-m", "fake")
		planted, pgit := splitGitRepo(t)
		pgit("config", "url."+fake+".insteadOf", bare) // would send ls-remote to the fake
		t.Setenv("TMPDIR", planted)
		assert.Equal(t, base, withURL(bare).verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
	})
	t.Run("an unreadable remote gives no base and says why", func(t *testing.T) {
		dir, _, _, _ := remoteRepo(t, "exit 0\n")
		o := withURL(filepath.Join(t.TempDir(), "missing.git"))
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		logs := baseLogs(o)
		assert.Contains(t, logs, "cannot be read from the remote (tried refs/heads/main, HEAD)")
		assert.Contains(t, logs, "does not appear to be a git repository", "git's own reason")
	})
	t.Run("a worktree that is not a repository", func(t *testing.T) {
		_, bare, _, _ := remoteRepo(t, "exit 0\n")
		_, err := withURL(bare).remoteBase(ctx, t.TempDir(), branches)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a git repository", "the cause is kept")
	})
	t.Run("a remote base not in the local repository", func(t *testing.T) {
		dir, bare, _, _ := remoteRepo(t, "exit 0\n")
		pushToBare(t, bare, "refs/heads/main", "elsewhere.txt", "y\n")
		o := withURL(bare)
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		assert.Contains(t, baseLogs(o), "is not in the local repository")
	})
	t.Run("a remote base that is not under the head", func(t *testing.T) {
		dir, bare, _, git := remoteRepo(t, "exit 0\n")
		git("checkout", "-q", "main")
		writeRepoFile(t, dir, "z.txt", "z\n")
		git("add", "-A")
		git("commit", "-q", "-m", "main moves on")
		git("push", "-q", "origin", "main")
		git("checkout", "-q", "feat")
		o := withURL(bare)
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "", branches, "").Base)
		assert.Contains(t, baseLogs(o), "is not an ancestor of the worktree's head")
	})
	t.Run("a stacked worktree gives no base", func(t *testing.T) {
		dir, bare, _, _ := remoteRepo(t, "exit 0\n")
		o := withURL(bare)
		assert.Empty(t, o.verifyBaseForRun(ctx, "ENG-1", dir, true, "eng-0-blocker", branches, "").Base)
		assert.Contains(t, baseLogs(o), "stacked on eng-0-blocker")
	})
}

// TestVerifyBaseRerunNeedsOneFailedCheck: a verdict that failed on more
// than its check (a record not signed or stored, a changed tree) is not
// compared with the base, and neither is a check that could not start.
func TestVerifyBaseRerunNeedsOneFailedCheck(t *testing.T) {
	failed := attest.Record{Kind: attest.KindCheck, Name: "test", ExitCode: 1}
	_, ok := failedCheckRecord(verifyVerdict{Failed: []string{"a", "b"}, Records: []attest.Record{failed}})
	assert.False(t, ok)
	_, ok = failedCheckRecord(verifyVerdict{Failed: []string{"the working tree changed"}, Records: []attest.Record{{Kind: attest.KindCheck, Name: "test"}}})
	assert.False(t, ok, "no failed check record")
	rec, ok := failedCheckRecord(verifyVerdict{Failed: []string{"x"}, Records: []attest.Record{failed}})
	assert.True(t, ok)
	assert.Equal(t, "test", rec.Name)

	assert.True(t, sameFailure(failed, attest.Record{Kind: attest.KindCheck, ExitCode: 1}))
	assert.True(t, sameFailure(attest.Record{Kind: attest.KindCheck, TimedOut: true, ExitCode: -1}, attest.Record{Kind: attest.KindCheck, TimedOut: true, ExitCode: -1}))
	assert.False(t, sameFailure(failed, attest.Record{Kind: attest.KindCheck, ExitCode: 2}))
	assert.False(t, sameFailure(failed, attest.Record{Kind: attest.KindCheck, TimedOut: true}))
	assert.False(t, sameFailure(attest.Record{Kind: attest.KindCheck, ExitCode: -1, Error: "no such file"},
		attest.Record{Kind: attest.KindCheck, ExitCode: -1, Error: "no such file"}), "a check that cannot start proves nothing")
	assert.False(t, sameFailure(failed, attest.Record{Kind: attest.KindCheck}), "passes on the base")
}
