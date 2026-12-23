package orchestrator

import (
	"context"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// baseRedRepo is a repository whose main has check.sh exiting baseExit, and
// a feat branch checked out on top of it; headCheck (when set) replaces
// check.sh on feat, and commit adds a commit on feat.
func baseRedRepo(t *testing.T, baseCheck, headCheck string, commit bool) (string, string) {
	t.Helper()
	dir, git := splitGitRepo(t)
	writeRepoFile(t, dir, "check.sh", baseCheck)
	git("add", "check.sh")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feat")
	if headCheck != "" {
		writeRepoFile(t, dir, "check.sh", headCheck)
	}
	if commit {
		writeRepoFile(t, dir, "feature.txt", "work\n")
		git("add", "-A")
		git("commit", "-q", "-m", "feature")
	}
	return dir, base
}

// TestVerifyCheckRerunOnTheMergeBase (#390, acceptance 5): a verify check
// that fails the same way on the merge base is base_red; one that passes
// there, fails differently, or cannot be compared is the run's own.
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
			dir, base := baseRedRepo(t, tc.baseCheck, tc.headCheck, tc.commit)
			cfg := automationBaseCfg()
			o := New(cfg, tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
			checks := []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}
			run := verifyRun{issue: domain.Issue{Identifier: "ENG-1"}, runID: "r", profile: "p"}
			v := o.runVerifyChecks(context.Background(), dir, run, checks)
			require.False(t, v.ok(), "the check fails on the run's head")
			red, ok := o.verifyFailsOnBase(context.Background(), dir, run, checks, v, []string{"origin/main", "main"})
			assert.Equal(t, tc.want, ok)
			if tc.want {
				assert.Equal(t, base, red.Base)
				assert.Equal(t, "test", red.Name)
				assert.Contains(t, baseRedHoldContext(v, red), "Blocked on its base")
			}
		})
	}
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
