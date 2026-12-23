package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/store"
)

// TestStoreCreateIssueHoldsTheIssueItBlocks (#388): a create with BlocksID
// adds the new issue to that issue's blockers in the store's copy at once,
// so the next tick holds it without waiting for a pull of it.
func TestStoreCreateIssueHoldsTheIssueItBlocks(t *testing.T) {
	up := newCounting(issue("1", "Todo"))
	tr, _, err := store.Wrap(up, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	ctx := t.Context()
	_, err = tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	calls := up.listCalls()

	created, err := tr.CreateIssue(ctx, "1", tracker.NewIssue{Title: "Step 1", State: "Todo", BlocksID: "1"})
	require.NoError(t, err)
	_, err = tr.CreateIssue(ctx, "1", tracker.NewIssue{Title: "Plain", State: "Todo"})
	require.NoError(t, err)

	cands, err := tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	var parent domain.Issue
	for _, c := range cands {
		if c.ID == "1" {
			parent = c
		}
	}
	require.Len(t, parent.BlockedBy, 1, "only the create with BlocksID blocks it")
	require.NotNil(t, parent.BlockedBy[0].ID)
	assert.Equal(t, created.ID, *parent.BlockedBy[0].ID)
	assert.Equal(t, created.Identifier, *parent.BlockedBy[0].Identifier)
	assert.Equal(t, "Todo", *parent.BlockedBy[0].State)
	assert.Equal(t, calls, up.listCalls(), "from the store's copy, no list call")
}
