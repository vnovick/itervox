//go:build unix

package orchestrator

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outsideApprove is an approving verdict, and a passing evidence file,
// placed outside the worktree, where a symlink in it would point.
const (
	outsideApprove  = `{"verdict": "approve", "reasons": ["OUTSIDE-SECRET"]}`
	outsideEvidence = `{"commit": "", "checks": [{"name": "tests", "command": "go test ./...", "output": "ok", "passed": true}]}`
)

// TestReviewerVerdictNeverBlocksTheLoopOrLeavesTheWorktree: the event loop
// reads a finished reviewer's verdict. A FIFO the agent put there returns
// at once as no verdict (opening it would wait for a writer forever and
// stop the whole daemon), and a verdict file, or a review folder, that is
// a symlink is no verdict: an approve placed outside the worktree never
// counts.
func TestReviewerVerdictNeverBlocksTheLoopOrLeavesTheWorktree(t *testing.T) {
	o, wt, _, outside, _ := confinedFixture(t)
	dir := filepath.Join(wt, ".itervox", "review", "ENG-1", "reviewer")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	verdict := filepath.Join(dir, ReviewVerdictFileName)
	require.NoError(t, syscall.Mkfifo(verdict, 0o644))
	withinDeadline(t, 5*time.Second, "the event loop's verdict read", func() { openFIFOWriter(verdict) }, func() {
		_, err := o.readFinishedVerdict("ENG-1", "reviewer", time.Now())
		assert.ErrorIs(t, err, fs.ErrNotExist, "a FIFO is no verdict")
	})
	require.NoError(t, os.Remove(verdict))

	approve := filepath.Join(outside, "verdict.json")
	require.NoError(t, os.WriteFile(approve, []byte(outsideApprove), 0o644))
	require.NoError(t, os.Symlink(approve, verdict))
	v, err := ReadReviewVerdict(wt, "ENG-1", "reviewer", time.Now())
	assert.Error(t, err, "a verdict that is a symlink is no verdict")
	assert.Empty(t, v.Verdict)

	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.Symlink(outside, dir))
	v, err = ReadReviewVerdict(wt, "ENG-1", "reviewer", time.Now())
	assert.Error(t, err, "a review folder that leads outside is no verdict")
	assert.Empty(t, v.Verdict)
}

// TestReviewerFilesNeverWriteOutsideTheWorktree: with the reviewer's folder
// pointing outside the worktree, flagging its verdict and clearing its
// baseline change nothing there.
func TestReviewerFilesNeverWriteOutsideTheWorktree(t *testing.T) {
	_, wt, _, outside, _ := confinedFixture(t)
	reviewRoot := filepath.Join(wt, ".itervox", "review", "ENG-1")
	require.NoError(t, os.MkdirAll(reviewRoot, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(reviewRoot, "reviewer")))
	baseline := filepath.Join(outside, "branch-before.json")
	require.NoError(t, os.WriteFile(baseline, []byte("theirs\n"), 0o644))

	assert.Error(t, flagReviewerVerdict(wt, "ENG-1", "reviewer", "it changed the code"))
	clearReviewerBaseline(wt, "ENG-1", "reviewer")

	assert.NoFileExists(t, filepath.Join(outside, ReviewVerdictFileName), "no verdict was written outside")
	got, err := os.ReadFile(baseline)
	require.NoError(t, err, "the outside file was not removed")
	assert.Equal(t, "theirs\n", string(got))
}

// TestEvidenceFileNeverBlocksOrLeavesTheWorktree: an evidence file that is
// a symlink, or a FIFO, is no evidence: a passing file placed outside the
// worktree never counts, and the FIFO returns at once.
func TestEvidenceFileNeverBlocksOrLeavesTheWorktree(t *testing.T) {
	_, wt, _, outside, _ := confinedFixture(t)
	rel := evidenceRelPathFor("worker")
	abs := filepath.Join(wt, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	passing := filepath.Join(outside, "evidence.json")
	require.NoError(t, os.WriteFile(passing, []byte(outsideEvidence), 0o644))
	require.NoError(t, os.Symlink(passing, abs))

	passed, reason := readEvidenceFile(context.Background(), wt, rel)
	assert.Empty(t, passed, "evidence that is a symlink does not count")
	assert.Contains(t, reason, "no evidence file")

	require.NoError(t, os.Remove(abs))
	require.NoError(t, syscall.Mkfifo(abs, 0o644))
	withinDeadline(t, 5*time.Second, "the evidence read", func() { openFIFOWriter(abs) }, func() {
		passed, reason := readEvidenceFile(context.Background(), wt, rel)
		assert.Empty(t, passed)
		assert.Contains(t, reason, "no evidence file")
	})
}
