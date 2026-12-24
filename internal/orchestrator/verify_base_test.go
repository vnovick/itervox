package orchestrator

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
// the base the worker records at the worktree's first dispatch
// (runStartBase); then the "agent" replaces check.sh with headCheck (when
// set) and commits a change (when commit).
func baseRedRepo(t *testing.T, baseCheck, headCheck string, commit bool) (dir, base string, recorded verifyBaseRecord, git func(args ...string) string) {
	t.Helper()
	dir, git = splitGitRepo(t)
	writeRepoFile(t, dir, "check.sh", baseCheck)
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feat")
	var err error
	recorded, err = runStartBase(context.Background(), dir, []string{"origin/main", "main"})
	require.NoError(t, err)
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
		read, err := runStartBase(context.Background(), dir, []string{"main"})
		require.NoError(t, err)
		require.Equal(t, broken, read.Base, "a read now would pick the agent's commit")
		_, fromRefs := o.verifyFailsOnBase(context.Background(), dir, baseRun, baseChecks, v, read)
		require.True(t, fromRefs, "so a base read now would wrongly call the base red")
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
		assert.Contains(t, baseLogs(o), "no merge base was recorded")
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

// TestVerifyBaseRecordedAtFirstDispatch (#390): the base is read when the
// worktree is created and reused by later runs (a retry, a resume, a
// restart through the persisted file), so a ref an earlier run moved does
// not change it; a reused worktree with no record, or another worktree,
// gets none; a failed read names the refs it tried.
func TestVerifyBaseRecordedAtFirstDispatch(t *testing.T) {
	refs := []string{"origin/main", "main"}
	dir, git := splitGitRepo(t)
	writeRepoFile(t, dir, "check.sh", "exit 0\n")
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feat")
	file := filepath.Join(t.TempDir(), "verify_bases.json")

	o := newBaseOrch(automationBaseCfg())
	o.SetVerifyBasesFile(file)
	first := o.verifyBaseForRun(context.Background(), "ENG-1", dir, true, true, refs, "")
	require.Equal(t, base, first.Base)

	// The first run's agent commits and moves main onto its own commit.
	writeRepoFile(t, dir, "x.txt", "x\n")
	git("add", "-A")
	git("commit", "-q", "-m", "agent")
	git("branch", "-f", "main", "HEAD")

	retry := o.verifyBaseForRun(context.Background(), "ENG-1", dir, false, true, refs, "")
	assert.Equal(t, base, retry.Base, "a retry reuses the first dispatch's base")
	o.flushPersistence()

	restarted := newBaseOrch(automationBaseCfg())
	restarted.SetVerifyBasesFile(file)
	assert.Equal(t, base, restarted.verifyBaseForRun(context.Background(), "ENG-1", dir, false, true, refs, "").Base,
		"so does a run after a restart")
	assert.Empty(t, restarted.verifyBaseForRun(context.Background(), "ENG-1", t.TempDir(), false, true, refs, "").Base,
		"another worktree has no record")
	assert.Empty(t, restarted.verifyBaseForRun(context.Background(), "ENG-2", dir, false, true, refs, "").Base)
	assert.Contains(t, strings.Join(restarted.logBuf.Get("ENG-2"), "\n"), "no merge base recorded at its first dispatch")

	lonely, _ := splitGitRepo(t)
	writeRepoFile(t, lonely, "a.txt", "a\n")
	gitIn := func(args ...string) { require.NoError(t, gitexec.Command(context.Background(), lonely, args...).Run()) }
	gitIn("add", "-A")
	gitIn("commit", "-q", "-m", "only")
	gitIn("branch", "-m", "trunk")
	assert.Empty(t, o.verifyBaseForRun(context.Background(), "ENG-3", lonely, true, true, refs, "").Base)
	assert.Contains(t, strings.Join(o.logBuf.Get("ENG-3"), "\n"), "no merge base with any of origin/main, main")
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
