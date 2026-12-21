package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/issueplan"
)

// TestPlanChecksSourceReadsOnlyApprovedPlans: the checks a run requires
// come from the plan store, and only an approved plan has them: a draft, a
// split, no plan, an unreadable plan and an identifier the store refuses
// have none.
func TestPlanChecksSourceReadsOnlyApprovedPlans(t *testing.T) {
	dir := t.TempDir()
	store := issueplan.NewStore(dir)
	save := func(id, status string, checks ...string) {
		t.Helper()
		_, err := store.Update(id, func(p *issueplan.Plan, _ bool) error {
			p.Status, p.Checks = status, checks
			return nil
		})
		require.NoError(t, err)
	}
	save("ENG-1", issueplan.StatusApproved, "go test ./... passes", "the cache hit rate is logged")
	save("ENG-2", issueplan.StatusDraft, "a draft's check")
	save("ENG-3", issueplan.StatusSplit, "a split's check")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ENG-5.json"), []byte("{not json"), 0o644))

	checks := planChecksSource(store)
	assert.Equal(t, []string{"go test ./... passes", "the cache hit rate is logged"}, checks("ENG-1"))
	for _, id := range []string{"ENG-2", "ENG-3", "ENG-4", "ENG-5", "../ENG-1"} {
		assert.Nil(t, checks(id), id)
	}
}
