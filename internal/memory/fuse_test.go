package memory

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFuseRanksIsReciprocalRankFusion: an item ranked r (from 1) in a
// ranking adds 1/(60 + r); one in both rankings adds both; one in none
// scores 0.
func TestFuseRanksIsReciprocalRankFusion(t *testing.T) {
	got := FuseRanks(4, []int{2, 0}, []int{0, 3})
	assert.InDelta(t, 1.0/62+1.0/61, got[0], 1e-12, "second in one, first in the other")
	assert.Zero(t, got[1], "in neither ranking")
	assert.InDelta(t, 1.0/61, got[2], 1e-12)
	assert.InDelta(t, 1.0/62, got[3], 1e-12)
	assert.Equal(t, []float64{0, 0}, FuseRanks(2))
}

// TestEmbedWithinBoundsAndClassifies: one bounded request; a failure comes
// back with its fallback reason (a server down is "error", one slower than
// the bound is "timeout") and counts nothing itself.
func TestEmbedWithinBoundsAndClassifies(t *testing.T) {
	ok := &gateEmbedder{}
	vecs, reason, err := EmbedWithin(t.Context(), ok, []string{"a", "b"}, time.Second)
	require.NoError(t, err)
	assert.Empty(t, reason)
	assert.Len(t, vecs, 2)

	down := &gateEmbedder{}
	down.fail.Store(true)
	_, reason, err = EmbedWithin(t.Context(), down, []string{"a"}, time.Second)
	require.Error(t, err)
	assert.Equal(t, "error", reason)

	slow := &gateEmbedder{release: make(chan struct{})}
	started := time.Now()
	_, reason, err = EmbedWithin(context.Background(), slow, []string{"a"}, 20*time.Millisecond)
	require.Error(t, err)
	assert.Equal(t, "timeout", reason)
	assert.Less(t, time.Since(started), 5*time.Second, "bounded by the timeout")
}
