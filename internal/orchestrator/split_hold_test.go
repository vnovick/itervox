package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// TestSplitHoldSeedAndRelease (#388): a split parent seeded (or set) as
// held is ineligible as split_hold_pending, for an automation too; the
// release admits it; the seed is ignored once Run started; and the state
// is copied into a snapshot, not shared.
func TestSplitHoldSeedAndRelease(t *testing.T) {
	cfg := reviewCfg(t.TempDir())
	parent := domain.Issue{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "Todo"}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &reviewPromptRunner{release: make(chan struct{})}, workspace.NewManager(cfg))
	assert.False(t, o.SetSplitHold(context.Background(), "ENG-1", true), "before Run the seed covers it")
	o.SeedSplitHolds([]string{"ENG-1", ""})
	stop := startLoop(t, o)
	defer stop()
	o.SeedSplitHolds([]string{"ENG-5"}) // ignored once started

	require.Eventually(t, func() bool { return o.Snapshot().SplitHolds["ENG-1"] }, 5*time.Second, 5*time.Millisecond)
	snap := o.Snapshot()
	assert.Equal(t, map[string]bool{"ENG-1": true}, snap.SplitHolds)
	assert.Equal(t, IneligibleSplitHoldPending, IneligibleReason(parent, snap, cfg))
	assert.Equal(t, IneligibleSplitHoldPending, IneligibleReasonForAutomation(parent, snap, cfg))
	snap.SplitHolds["ENG-7"] = true
	assert.False(t, o.Snapshot().SplitHolds["ENG-7"], "a snapshot's map is its own")

	require.True(t, o.SetSplitHold(context.Background(), "ENG-1", false))
	require.Eventually(t, func() bool { return !o.Snapshot().SplitHolds["ENG-1"] }, 5*time.Second, 5*time.Millisecond)
	assert.NotEqual(t, IneligibleSplitHoldPending, IneligibleReason(parent, o.Snapshot(), cfg))

	require.True(t, o.SetSplitHold(context.Background(), "ENG-2", true))
	require.Eventually(t, func() bool { return o.Snapshot().SplitHolds["ENG-2"] }, 5*time.Second, 5*time.Millisecond)
}
