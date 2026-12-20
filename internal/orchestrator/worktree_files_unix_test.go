//go:build unix

package orchestrator

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// confinedFixture is ENG-1's worktree with a handoff directory and, beside
// the workspaces, an outside directory holding a file the agent must never
// get the daemon to read: what a symlink in the worktree would point at.
func confinedFixture(t *testing.T) (o *Orchestrator, wt, handoffDir, outside, secret string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cfg := automationBaseCfg()
	cfg.Workspace.Root = filepath.Join(base, "workspaces")
	o = New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, workspace.NewManager(cfg))
	wt = filepath.Join(cfg.Workspace.Root, "ENG-1")
	handoffDir = filepath.Join(wt, ".itervox", "handoff")
	outside = filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(handoffDir, 0o755))
	require.NoError(t, os.MkdirAll(outside, 0o755))
	secret = filepath.Join(outside, "credentials")
	require.NoError(t, os.WriteFile(secret, []byte("OUTSIDE-SECRET\n## What worked\nOUTSIDE-SECRET\n"), 0o600))
	return o, wt, handoffDir, outside, secret
}

// TestHandoffReadsNeverLeaveTheWorktree: a handoff that is a symlink, or a
// handoff directory that is one, is never read into a worker's or a
// reviewer's prompt, a lesson recipe, the decision logs or the plan checks.
// A sandboxed agent cannot read outside its worktree; the daemon must not
// read there for it.
func TestHandoffReadsNeverLeaveTheWorktree(t *testing.T) {
	o, wt, hd, outside, secret := confinedFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-01-01T00-00-00.000Z_worker.md"), []byte("## What worked\nreal body\n"), 0o644))
	// Named to sort last, so each reader would take it as the newest.
	require.NoError(t, os.Symlink(secret, filepath.Join(hd, "2026-01-02T00-00-00.000Z_worker.md")))
	require.NoError(t, os.Symlink(secret, filepath.Join(hd, "2026-01-02T00-00-00.000Z_worker.decisions.tsv")))
	planJSON := filepath.Join(outside, "plan.json")
	require.NoError(t, os.WriteFile(planJSON, []byte(`{"checks": ["OUTSIDE-SECRET"]}`), 0o644))
	require.NoError(t, os.Symlink(planJSON, filepath.Join(wt, filepath.FromSlash(PlanChecksRelPath))))

	block := buildHandoffContextBlock(wt, 0)
	assert.Contains(t, block, "real body")
	assert.NotContains(t, block, "OUTSIDE-SECRET")
	latest := buildLatestHandoffBlock(wt)
	assert.Contains(t, latest, "real body", "the newest regular handoff")
	assert.NotContains(t, latest, "OUTSIDE-SECRET")
	worked, _ := recipeFromHandoff(wt, time.Time{})
	assert.Equal(t, "real body", worked)
	assert.Empty(t, o.Decisions("ENG-1"), "a decision log that is a symlink is no log")
	checks, err := readPlanChecks(wt)
	assert.Error(t, err, "plan checks that are a symlink are not read")
	assert.Empty(t, checks)

	// The handoff directory itself pointed outside the worktree.
	require.NoError(t, os.RemoveAll(hd))
	require.NoError(t, os.Symlink(outside, hd))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "2026-01-03T00-00-00.000Z_worker.md"), []byte("OUTSIDE-SECRET\n"), 0o644))
	assert.Empty(t, buildHandoffContextBlock(wt, 0))
	assert.Empty(t, buildLatestHandoffBlock(wt))
	worked, _ = recipeFromHandoff(wt, time.Time{})
	assert.Empty(t, worked)
	assert.Empty(t, o.Decisions("ENG-1"))
}

// TestHandoffPromptBlocksNeverBlockOnAFIFO: a FIFO named like the newest
// handoff is skipped at once by both prompt blocks; opening it for reading
// would wait for a writer forever and hang the issue's worker.
func TestHandoffPromptBlocksNeverBlockOnAFIFO(t *testing.T) {
	_, wt, hd, _, _ := confinedFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-01-01T00-00-00.000Z_worker.md"), []byte("real body\n"), 0o644))
	fifo := filepath.Join(hd, "2026-01-02T00-00-00.000Z_worker.md")
	require.NoError(t, syscall.Mkfifo(fifo, 0o644))
	withinDeadline(t, 5*time.Second, "the worker's handoff block", func() { openFIFOWriter(fifo) }, func() {
		assert.Contains(t, buildHandoffContextBlock(wt, 0), "real body")
	})
	withinDeadline(t, 5*time.Second, "the reviewer's handoff block", func() { openFIFOWriter(fifo) }, func() {
		assert.Contains(t, buildLatestHandoffBlock(wt), "real body")
	})
}

// TestHandoffPromptBlocksAreBoundedAndRedacted: each handoff in a prompt is
// cut to the budget with a note naming the whole file, and a secret in it
// is redacted, also one that crosses the cut.
func TestHandoffPromptBlocksAreBoundedAndRedacted(t *testing.T) {
	_, wt, hd, _, _ := confinedFixture(t)
	const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"
	body := make([]byte, 0, DefaultHandoffBudgetBytes+2048)
	for len(body) < DefaultHandoffBudgetBytes-10 {
		body = append(body, "filler line\n"...)
	}
	body = append(body, token...) // across the cut
	body = append(body, "\nmore\n"...)
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-01-01T00-00-00.000Z_worker.md"), body, 0o644))

	for name, block := range map[string]string{"worker": buildHandoffContextBlock(wt, 0), "reviewer": buildLatestHandoffBlock(wt)} {
		assert.NotContains(t, block, token, name)
		assert.NotContains(t, block, token[:20], "%s: no part of the token before the cut either", name)
		assert.Contains(t, block, "the whole file is `.itervox/handoff/2026-01-01T00-00-00.000Z_worker.md`", name)
		assert.Less(t, len(block), DefaultHandoffBudgetBytes+1024, name)
	}
}

// TestSynthesizedHandoffNeverWritesThroughASymlink: the agent knows its own
// handoff path ({{ run.handoff_path }}). A symlink it leaves there, to a
// file that does not exist yet, must not make the daemon create that file
// with the agent's session summary: the synthesized handoff replaces the
// symlink. A handoff directory that points outside the worktree is an
// error, and nothing is written there.
func TestSynthesizedHandoffNeverWritesThroughASymlink(t *testing.T) {
	_, wt, hd, outside, _ := confinedFixture(t)
	rel := handoffPathFor("2026-01-01T00-00-00.000Z", "worker")
	target := filepath.Join(outside, "authorized_keys")
	require.NoError(t, os.Symlink(target, filepath.Join(wt, rel)))

	synthesized, err := ensureHandoffOnSuccess(wt, rel, "ssh-ed25519 AAAA attacker")
	require.NoError(t, err)
	assert.True(t, synthesized)
	assert.NoFileExists(t, target, "nothing is written through the symlink")
	fi, err := os.Lstat(filepath.Join(wt, rel))
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular(), "the synthesized handoff replaced the symlink")

	require.NoError(t, os.RemoveAll(hd))
	require.NoError(t, os.Symlink(outside, hd))
	_, err = ensureHandoffOnSuccess(wt, rel, "summary")
	assert.Error(t, err)
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "only the fixture's own file is outside: %v", entries)
}

// TestHandoffWritesNeverLeaveTheWorktree: with the handoff directory
// pointing outside the worktree, the operator-review and plan handoffs, the
// plan checks and the partial rename all refuse, and nothing outside
// changes.
func TestHandoffWritesNeverLeaveTheWorktree(t *testing.T) {
	_, wt, hd, outside, _ := confinedFixture(t)
	require.NoError(t, os.RemoveAll(hd))
	require.NoError(t, os.Symlink(outside, hd))
	victim := filepath.Join(outside, "2026-01-01T00-00-00.000Z_worker.md")
	require.NoError(t, os.WriteFile(victim, []byte("theirs\n"), 0o644))

	_, ok := writeContinuationFile(wt, time.Now(), OperatorReviewRole, "review body", "ENG-1")
	assert.False(t, ok)
	_, ok = writeContinuationFile(wt, time.Now(), PlanHandoffRole, "plan body", "ENG-1")
	assert.False(t, ok)
	assert.Error(t, writePlanChecks(wt, []string{"go test ./..."}))
	assert.Error(t, markHandoffPartial(wt, ".itervox/handoff/2026-01-01T00-00-00.000Z_worker.md"))

	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"credentials", "2026-01-01T00-00-00.000Z_worker.md"}, names, "nothing was written or renamed outside")
	got, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "theirs\n", string(got))
}
