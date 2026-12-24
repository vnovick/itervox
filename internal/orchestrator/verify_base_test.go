package orchestrator

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/tracker"
)

// baseRedRepo is a repository whose main has check.sh = baseCheck, with a
// feat branch checked out on it. It returns the directory, main's commit and
// the base the worker records before the agent runs (runStartBase); then the
// "agent" replaces check.sh with headCheck (when set) and commits a change
// (when commit).
func baseRedRepo(t *testing.T, baseCheck, headCheck string, commit bool) (dir, base, recorded string, git func(args ...string) string) {
	t.Helper()
	dir, git = splitGitRepo(t)
	writeRepoFile(t, dir, "check.sh", baseCheck)
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feat")
	recorded = runStartBase(context.Background(), dir, []string{"origin/main", "main"})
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

// TestVerifyCheckRerunOnTheMergeBase (#390, acceptance 5): a verify check
// that fails the same way on the merge base recorded before the run is
// base_red; one that passes there, fails differently, or cannot be compared
// is the run's own.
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
			require.Equal(t, base, recorded)
			o := New(automationBaseCfg(), tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
			checks := []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}
			run := verifyRun{issue: domain.Issue{Identifier: "ENG-1"}, runID: "r", profile: "p"}
			v := o.runVerifyChecks(context.Background(), dir, run, checks)
			require.False(t, v.ok(), "the check fails on the run's head")
			red, ok := o.verifyFailsOnBase(context.Background(), dir, run, checks, v, recorded)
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
// recorded before the run; a ref the agent moves afterwards changes nothing,
// a recorded base that is no longer an ancestor of the head is not used, no
// recorded base means no rerun, and under isolation with workspace hooks
// (which would run outside the sandbox) there is no rerun.
func TestVerifyBaseIsNotTheAgentsToChoose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks are sh command lines")
	}
	checks := []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}
	run := verifyRun{issue: domain.Issue{Identifier: "ENG-1"}, runID: "r", profile: "p"}
	newO := func(cfg *config.Config) *Orchestrator {
		return New(cfg, tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
	}

	t.Run("a moved base ref", func(t *testing.T) {
		// Green on the base; the agent breaks the check, then points main
		// at its own commit so a base read now would look red too.
		dir, base, recorded, git := baseRedRepo(t, "exit 0\n", "exit 3\n", true)
		git("branch", "-f", "main", "HEAD")
		o := newO(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, run, checks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, run, checks, v, recorded)
		assert.False(t, ok, "the recorded base %s is used, not the moved ref", shortHash(base))
		assert.NotEqual(t, recorded, runStartBase(context.Background(), dir, []string{"main"}), "a read now would pick the agent's commit")
	})
	t.Run("a recorded base that is no longer an ancestor", func(t *testing.T) {
		dir, _, recorded, git := baseRedRepo(t, "exit 3\n", "", true)
		git("checkout", "-q", "--orphan", "rewritten")
		git("commit", "-q", "-m", "history rewritten")
		o := newO(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, run, checks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, run, checks, v, recorded)
		assert.False(t, ok)
	})
	t.Run("no recorded base", func(t *testing.T) {
		dir, _, _, _ := baseRedRepo(t, "exit 3\n", "", true)
		o := newO(automationBaseCfg())
		v := o.runVerifyChecks(context.Background(), dir, run, checks)
		_, ok := o.verifyFailsOnBase(context.Background(), dir, run, checks, v, "")
		assert.False(t, ok)
	})
	t.Run("a HEAD that cannot be read is logged", func(t *testing.T) {
		o := newO(automationBaseCfg())
		o.logBuf = logbuffer.New()
		v := verifyVerdict{Failed: []string{"x"}, Records: []attest.Record{{Kind: attest.KindCheck, Name: "test", ExitCode: 3}}}
		_, ok := o.verifyFailsOnBase(context.Background(), t.TempDir(), run, checks, v, "abc123")
		assert.False(t, ok)
		assert.Contains(t, strings.Join(o.logBuf.Get("ENG-1"), "\n"), "the worktree's HEAD cannot be read")
	})
	t.Run("isolation with workspace hooks", func(t *testing.T) {
		dir, _, recorded, _ := baseRedRepo(t, "exit 3\n", "", true)
		cfg := automationBaseCfg()
		cfg.Hooks.AfterCreate = "touch hook-ran"
		o := newO(cfg)
		o.logBuf = logbuffer.New()
		v := o.runVerifyChecks(context.Background(), dir, run, checks)
		isoCtx := agent.WithIsolation(context.Background(), &agent.Isolation{})
		_, ok := o.verifyFailsOnBase(isoCtx, dir, run, checks, v, recorded)
		assert.False(t, ok, "the hooks cannot be confined: no rerun")
		logs := strings.Join(o.logBuf.Get("ENG-1"), "\n")
		assert.Contains(t, logs, "the workspace hooks cannot run inside the run's isolation")
		assert.NotContains(t, logs, "running hooks.after_create", "no hook ran")
		_, ok = o.verifyFailsOnBase(context.Background(), dir, run, checks, v, recorded)
		assert.True(t, ok, "without isolation the hooks run as they do for any workspace")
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
