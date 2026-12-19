package orchestrator

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/related"
)

// TestRelatedDuplicatesReachTheRunBothWays (manager.md §3.2, signal 1): a
// tracker-declared duplicate (domain.Issue.DuplicatedBy, read from
// Linear's relations) is in the run's block as "duplicate of this", even
// finished and sharing no word; the duplicate's own run lists the issue it
// duplicates as "this is a duplicate of it", derived in the index from the
// other side; the related route serves the same.
func TestRelatedDuplicatesReachTheRunBothWays(t *testing.T) {
	f := newRelatedFixture(t, false)
	at := time.Now().Add(-time.Hour)
	issues := append(relatedIssues(), domain.Issue{ID: "id30", Identifier: "ENG-30", Title: "Spreadsheet download of sales",
		State: "Cancelled", URL: strp("https://linear.app/x/ENG-30"), UpdatedAt: &at})
	issues[0].DuplicatedBy = []domain.DuplicateRef{{ID: "id30", Identifier: "ENG-30", State: "Cancelled", URL: "https://linear.app/x/ENG-30"}}
	f.o.SetRelatedSources(RelatedSources{Issues: func(context.Context) ([]domain.Issue, error) { return slices.Clone(issues), nil }})
	f.build(t)

	f.issue = issues[0] // ENG-1
	p, entry := f.render(t)
	assert.Contains(t, p, "\n- ENG-30 · Spreadsheet download of sales · Cancelled · https://linear.app/x/ENG-30 · duplicate of this\n")
	require.NotEmpty(t, entry.RelatedIDs)
	assert.Equal(t, "ENG-2", entry.RelatedIDs[0], "the blocker, then the duplicate: both declared")
	assert.Contains(t, entry.RelatedIDs, "ENG-30")

	f.issue = issues[len(issues)-1] // ENG-30
	p, entry = f.render(t)
	assert.Contains(t, p, "\n- ENG-1 · Export orders as CSV · In Progress · "+related.ReasonThisIsDuplicate)
	assert.Equal(t, "ENG-1", entry.RelatedIDs[0])

	res := f.o.RelatedWork(t.Context(), "ENG-30")
	require.True(t, res.Ready)
	require.NotEmpty(t, res.Items)
	assert.Equal(t, "ENG-1", res.Items[0].Identifier)
	assert.Equal(t, related.KindDeclared, res.Items[0].Kind)
	assert.Equal(t, related.ReasonThisIsDuplicate, res.Items[0].Reason)
	res = f.o.RelatedWork(t.Context(), "ENG-1")
	reasons := map[string]string{}
	for _, it := range res.Items {
		reasons[it.Identifier] = it.Reason
	}
	assert.Equal(t, related.ReasonDuplicateOfThis, reasons["ENG-30"], "the route reads the index's copy of ENG-1")
}
