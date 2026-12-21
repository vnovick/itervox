package orchestrator

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestPlanGateHoldsLabelledIssueUntilApproved: with
// agent.plan_required_labels, a labelled issue (any letter case) is held
// as plan_required and handed to the plan-required hook once, however many
// ticks hold it; an unlabelled issue runs as before; an approval recorded
// through SetPlanApproval admits the issue on a later tick.
func TestPlanGateHoldsLabelledIssueUntilApproved(t *testing.T) {
	root := t.TempDir()
	cfg := reviewCfg(root)
	cfg.Agent.MaxConcurrentAgents = 2
	cfg.Agent.PlanRequiredLabels = []string{"needs-plan"}
	gated := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "Gated", State: "Todo", Labels: []string{"Needs-Plan"}}
	free := domain.Issue{ID: "id-2", Identifier: "ENG-2", Title: "Free", State: "Todo", Labels: []string{"bug"}}
	mt := tracker.NewMemoryTracker([]domain.Issue{gated, free}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	rr := &reviewPromptRunner{release: make(chan struct{})}
	o := New(cfg, mt, rr, workspace.NewManager(cfg))
	o.SetReviewContinuationsFile(filepath.Join(t.TempDir(), "review_continuations.json"))
	var mu sync.Mutex
	var asked []string
	o.SetPlanRequiredHook(func(issue domain.Issue) {
		mu.Lock()
		asked = append(asked, issue.Identifier)
		mu.Unlock()
	})
	stop := startLoop(t, o)
	defer stop()

	running := func(id string) bool { _, ok := o.Snapshot().Running[id]; return ok }
	require.Eventually(t, func() bool { return running(free.ID) }, 5*time.Second, 5*time.Millisecond, "the unlabelled issue runs")
	require.Eventually(t, func() bool { return o.Snapshot().PlanDraftsRequested[gated.Identifier] }, 5*time.Second, 5*time.Millisecond)
	assert.Never(t, func() bool { return running(gated.ID) }, 200*time.Millisecond, 10*time.Millisecond,
		"held while its plan is not approved (about ten ticks)")
	assert.Equal(t, IneligiblePlanRequired, IneligibleReason(gated, o.Snapshot(), cfg))
	// The first draft's own "take the approval back" leaves the request.
	require.True(t, o.SetPlanApproval(context.Background(), false, gated.Identifier))
	assert.Never(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(asked) > 1 }, 100*time.Millisecond, 10*time.Millisecond)
	mu.Lock()
	assert.Equal(t, []string{"ENG-1"}, asked, "the hook is asked once, not every tick")
	mu.Unlock()

	require.True(t, o.SetPlanApproval(context.Background(), true, gated.Identifier))
	require.Eventually(t, func() bool { return running(gated.ID) }, 5*time.Second, 5*time.Millisecond, "approved: it runs")
	assert.False(t, o.Snapshot().PlanDraftsRequested[gated.Identifier], "the approval clears the request")
	close(rr.release)
}

// TestPlanGateSeedAndRevoke: approvals seeded before Run admit their
// issues; taking one back closes the gate again; no labels, no gate.
func TestPlanGateSeedAndRevoke(t *testing.T) {
	cfg := reviewCfg(t.TempDir())
	cfg.Agent.PlanRequiredLabels = []string{"needs-plan"}
	issue := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "Todo", Labels: []string{"needs-plan"}}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &reviewPromptRunner{release: make(chan struct{})}, workspace.NewManager(cfg))
	assert.False(t, o.SetPlanApproval(context.Background(), true, "ENG-1"), "before Run the seed covers it")
	o.SeedPlanApprovals([]string{"ENG-1", "", "ENG-9"})
	stop := startLoop(t, o)
	defer stop()
	o.SeedPlanApprovals([]string{"ENG-5"}) // ignored once started

	require.Eventually(t, func() bool { return len(o.Snapshot().PlanApprovals) > 0 }, 5*time.Second, 5*time.Millisecond)
	snap := o.Snapshot()
	assert.Equal(t, map[string]bool{"ENG-1": true, "ENG-9": true}, snap.PlanApprovals)
	assert.Empty(t, IneligibleReason(issue, snap, cfg))

	require.True(t, o.SetPlanApproval(context.Background(), false, "ENG-1"))
	require.Eventually(t, func() bool { return !o.Snapshot().PlanApprovals["ENG-1"] }, 5*time.Second, 5*time.Millisecond)
	assert.Empty(t, o.Snapshot().PlanDraftsRequested, "no hook here; a revoke leaves nothing behind")
	assert.Equal(t, IneligiblePlanRequired, IneligibleReason(issue, o.Snapshot(), cfg))

	off := *cfg
	off.Agent.PlanRequiredLabels = nil
	assert.Empty(t, IneligibleReason(issue, o.Snapshot(), &off), "no labels, no gate")
	unlabelled := issue
	unlabelled.Labels = []string{"needs-plan-later"}
	assert.Empty(t, IneligibleReason(unlabelled, o.Snapshot(), cfg), "labels match whole")
}
