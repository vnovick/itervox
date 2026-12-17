package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestApprovedPlanChecksBecomeRequiredEvidence: an approved plan's checks
// are recorded in the issue's handoff dir by the run that takes the plan,
// and that run's prompt requires each one as evidence (plan-1, plan-2)
// with what it means. A review queued after the plan keeps its checks.
func TestApprovedPlanChecksBecomeRequiredEvidence(t *testing.T) {
	root := t.TempDir()
	cfg := reviewCfg(root)
	issue := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "In Review"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	rr := &reviewPromptRunner{release: make(chan struct{})}
	o := New(cfg, mt, rr, workspace.NewManager(cfg))
	o.SetReviewContinuationsFile(filepath.Join(t.TempDir(), "review_continuations.json"))
	stop := startLoop(t, o)
	defer stop()

	// Hold dispatch until both reviews are queued: the issue is ready at once,
	// so the loop may start it on the first and refuse the second as live.
	_, err := o.PauseDispatch(context.Background(), "queue both reviews first", time.Time{})
	require.NoError(t, err)
	_, err = o.QueueReviewContinuation(context.Background(), ReviewContinuation{
		IssueID: issue.ID, Identifier: issue.Identifier, Plan: "# Approved plan\n",
		PlanChecks: []string{"go test ./internal/cache/... passes", "  the cache hit rate is logged  "}})
	require.NoError(t, err)
	_, err = o.QueueReviewContinuation(context.Background(), ReviewContinuation{
		IssueID: issue.ID, Identifier: issue.Identifier, Note: "Keep the old retry count."})
	require.NoError(t, err)
	_, err = o.ResumeDispatch(context.Background())
	require.NoError(t, err)
	require.Eventually(t, func() bool { return rr.count() == 1 }, 5*time.Second, 5*time.Millisecond, "the run starts")

	p := rr.prompt(0)
	assert.Contains(t, p, "## Evidence (required)")
	assert.Contains(t, p, "`plan-1`, `plan-2`", "both checks are required names")
	assert.Contains(t, p, "- `plan-1`: go test ./internal/cache/... passes")
	assert.Contains(t, p, "- `plan-2`: the cache hit rate is logged")
	assert.NotContains(t, p, `"checks": [`+"\n    \"go test", "the checks file is not a prior handoff")

	got, err := readPlanChecks(filepath.Join(root, "ENG-1"))
	require.NoError(t, err)
	assert.Equal(t, []string{"go test ./internal/cache/... passes", "the cache hit rate is logged"}, got,
		"recorded for every later run of the issue")
	close(rr.release)
}

// TestPlanChecksFileLifecycle: a plan without checks removes an earlier
// plan's; a malformed or oversized file counts as none, with the reason;
// the list is bounded.
func TestPlanChecksFileLifecycle(t *testing.T) {
	ws := t.TempDir()
	got, err := readPlanChecks(ws)
	require.NoError(t, err)
	assert.Nil(t, got, "no file, no checks")

	require.NoError(t, writePlanChecks(ws, []string{"a", "", "b"}))
	got, err = readPlanChecks(ws)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)
	assert.Equal(t, []string{"plan-1", "plan-2"}, planEvidenceNames(got))

	require.NoError(t, writePlanChecks(ws, nil), "a newer plan without checks")
	_, statErr := os.Stat(filepath.Join(ws, PlanChecksRelPath))
	assert.True(t, os.IsNotExist(statErr), "the earlier plan's checks are gone")
	require.NoError(t, writePlanChecks(ws, nil), "removing nothing is fine")

	abs := filepath.Join(ws, PlanChecksRelPath)
	require.NoError(t, os.WriteFile(abs, []byte("{not json"), 0o644))
	got, err = readPlanChecks(ws)
	require.Error(t, err)
	assert.Nil(t, got)

	require.NoError(t, os.WriteFile(abs, []byte(strings.Repeat(" ", maxPlanChecksFileSize+1)), 0o644))
	_, err = readPlanChecks(ws)
	require.Error(t, err, "oversized")

	many := make([]string, 30)
	for i := range many {
		many[i] = strings.Repeat("x", maxPlanCheckBytes+10)
	}
	require.NoError(t, writePlanChecks(ws, many))
	got, err = readPlanChecks(ws)
	require.NoError(t, err)
	assert.Len(t, got, maxPlanChecks)
	assert.LessOrEqual(t, len(got[0]), maxPlanCheckBytes+len("…"))

	assert.Empty(t, buildPlanChecksBlock(nil))
}

// TestPlanChecksGateOnEvidenceNames: the gate holds the issue until the
// evidence file proves every plan-<n> check.
func TestPlanChecksGateOnEvidenceNames(t *testing.T) {
	ws := t.TempDir()
	rel := evidenceRelPathFor("agent")
	require.NoError(t, os.MkdirAll(filepath.Join(ws, EvidenceDirRelPath), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, rel), []byte(
		`{"commit":"","checks":[{"name":"plan-1","command":"go test ./...","output":"ok","passed":true}]}`), 0o644))
	v := checkEvidence(context.Background(), ws, rel, []string{"plan-1", "plan-2"}, "", nil)
	require.False(t, v.ok())
	assert.Equal(t, []string{"plan-2"}, v.FailedNames)

	require.NoError(t, os.WriteFile(filepath.Join(ws, rel), []byte(
		`{"commit":"","checks":[{"name":"plan-1","command":"go test ./...","output":"ok","passed":true},`+
			`{"name":"PLAN-2","command":"grep hit_rate log","output":"hit_rate=0.9","passed":true}]}`), 0o644))
	assert.True(t, checkEvidence(context.Background(), ws, rel, []string{"plan-1", "plan-2"}, "", nil).ok())
}
