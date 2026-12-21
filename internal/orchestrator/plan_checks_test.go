package orchestrator

import (
	"context"
	"encoding/json"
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

// TestApprovedPlanChecksBecomeRequiredEvidence: the run that takes an
// approved plan requires each of its checks, from the plan store, as
// evidence (plan-1, plan-2) with what it means, and records them in the
// issue's handoff dir for the agent. A review queued after the plan keeps
// its checks.
func TestApprovedPlanChecksBecomeRequiredEvidence(t *testing.T) {
	root := t.TempDir()
	cfg := reviewCfg(root)
	issue := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "In Review"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	rr := &reviewPromptRunner{release: make(chan struct{})}
	o := New(cfg, mt, rr, workspace.NewManager(cfg))
	o.SetReviewContinuationsFile(filepath.Join(t.TempDir(), "review_continuations.json"))
	o.SetPlanChecksSource(planStoreChecks(map[string][]string{
		"ENG-1": {"go test ./internal/cache/... passes", "  the cache hit rate is logged  "}}))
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

	assert.Equal(t, []string{"go test ./internal/cache/... passes", "the cache hit rate is logged"},
		planChecksOnDisk(t, filepath.Join(root, "ENG-1")), "recorded for the agent")
	close(rr.release)
}

// TestPlanChecksFileLifecycle: the agent's copy of a plan's checks is
// written cleaned, a plan without checks removes an earlier plan's, and
// the checks a run requires, from the plan store, are cleaned and bounded
// (none without a store).
func TestPlanChecksFileLifecycle(t *testing.T) {
	ws := t.TempDir()
	assert.Nil(t, planChecksOnDisk(t, ws), "no file, no checks")

	require.NoError(t, writePlanChecks(ws, []string{"a", "", "b"}))
	assert.Equal(t, []string{"a", "b"}, planChecksOnDisk(t, ws))
	assert.Equal(t, []string{"plan-1", "plan-2"}, planEvidenceNames([]string{"a", "b"}))

	require.NoError(t, writePlanChecks(ws, nil), "a newer plan without checks")
	_, statErr := os.Stat(filepath.Join(ws, PlanChecksRelPath))
	assert.True(t, os.IsNotExist(statErr), "the earlier plan's checks are gone")
	require.NoError(t, writePlanChecks(ws, nil), "removing nothing is fine")

	o := New(automationBaseCfg(), nil, nil, nil)
	assert.Nil(t, o.approvedPlanChecks("ENG-1"), "no plan store, no checks")
	many := make([]string, 30)
	for i := range many {
		many[i] = strings.Repeat("x", maxPlanCheckBytes+10)
	}
	o.SetPlanChecksSource(planStoreChecks(map[string][]string{"ENG-1": append([]string{"  a  ", ""}, many...)}))
	got := o.approvedPlanChecks("ENG-1")
	assert.Len(t, got, maxPlanChecks)
	assert.Equal(t, "a", got[0])
	assert.LessOrEqual(t, len(got[1]), maxPlanCheckBytes+len("…"))
	assert.Nil(t, o.approvedPlanChecks("ENG-2"), "an issue without an approved plan")

	assert.Empty(t, buildPlanChecksBlock(nil))
}

// planStoreChecks is a plan store's checks source: each issue's approved
// plan's checks.
func planStoreChecks(plans map[string][]string) func(string) []string {
	return func(identifier string) []string { return plans[identifier] }
}

// planChecksOnDisk reads the agent's copy of the plan's checks in ws; nil
// when there is none.
func planChecksOnDisk(t *testing.T, ws string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(ws, PlanChecksRelPath))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var f planChecksFile
	require.NoError(t, json.Unmarshal(data, &f))
	return f.Checks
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

// planChecksRunPrompt starts ENG-1 in place (an operator review with only a
// note) in a worktree whose plan-checks.json holds fileChecks, the plan
// store giving storeChecks, and returns the run's prompt.
func planChecksRunPrompt(t *testing.T, storeChecks, fileChecks []string) string {
	t.Helper()
	root := t.TempDir()
	cfg := reviewCfg(root)
	issue := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "In Review"}
	ws := filepath.Join(root, "ENG-1")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	require.NoError(t, writePlanChecks(ws, fileChecks))
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	rr := &reviewPromptRunner{release: make(chan struct{})}
	o := New(cfg, mt, rr, workspace.NewManager(cfg))
	o.SetReviewContinuationsFile(filepath.Join(t.TempDir(), "review_continuations.json"))
	o.SetPlanChecksSource(planStoreChecks(map[string][]string{"ENG-1": storeChecks}))
	stop := startLoop(t, o)
	defer stop()
	_, err := o.QueueReviewContinuation(context.Background(), ReviewContinuation{
		IssueID: issue.ID, Identifier: issue.Identifier, Note: "Carry on."})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return rr.count() == 1 }, 5*time.Second, 5*time.Millisecond, "the run starts")
	p := rr.prompt(0)
	close(rr.release)
	return p
}

// TestPlanChecksComeFromThePlanStoreNotTheWorktree: the agent controls its
// worktree, so the plan-checks.json in it never decides what a run must
// prove. With the file deleted or edited by an earlier run, the approved
// plan's checks are still required, as the plan store has them; a file
// that lists checks the store does not have requires nothing.
func TestPlanChecksComeFromThePlanStoreNotTheWorktree(t *testing.T) {
	p := planChecksRunPrompt(t, []string{"go test ./... passes"}, nil)
	assert.Contains(t, p, "- `plan-1`: go test ./... passes", "the file was deleted: the plan's check is still required")

	p = planChecksRunPrompt(t, []string{"go test ./... passes"}, []string{"nothing to check"})
	assert.Contains(t, p, "- `plan-1`: go test ./... passes", "the file was edited: the plan's check is still required")
	assert.NotContains(t, p, "nothing to check")

	p = planChecksRunPrompt(t, nil, []string{"a check the plan does not have"})
	assert.NotContains(t, p, "`plan-1`", "a file alone requires nothing")
	assert.NotContains(t, p, "a check the plan does not have")
}
