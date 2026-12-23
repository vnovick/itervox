package store_test

import (
	"context"
	"errors"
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

// TestStoreLinkIssueHoldsTheIssueItBlocks (#388): a create whose blocks
// write failed does not hold the issue in the store's copy; LinkIssue,
// once it lands, does.
func TestStoreLinkIssueHoldsTheIssueItBlocks(t *testing.T) {
	up := &failBlocks{countingTracker: newCounting(issue("1", "Todo"))}
	tr, _, err := store.Wrap(up, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	ctx := t.Context()
	_, err = tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)

	in := tracker.NewIssue{Title: "Step 1", State: "Todo", BlocksID: "1"}
	created, err := tr.CreateIssue(ctx, "1", in)
	var fe *tracker.FollowUpError
	require.ErrorAs(t, err, &fe)
	parentOf := func() domain.Issue {
		cands, err := tr.FetchCandidateIssues(ctx)
		require.NoError(t, err)
		for _, c := range cands {
			if c.ID == "1" {
				return c
			}
		}
		return domain.Issue{}
	}
	assert.Empty(t, parentOf().BlockedBy, "a failed blocks write holds nothing")

	linker, ok := tr.(tracker.IssueLinker)
	require.True(t, ok, "the store forwards LinkIssue")
	require.NoError(t, linker.LinkIssue(ctx, created.ID, "1", in, fe.Failed))
	require.Len(t, parentOf().BlockedBy, 1)
	assert.Equal(t, created.ID, *parentOf().BlockedBy[0].ID)
}

// failBlocks creates issues without their blocks write and says so.
type failBlocks struct{ *countingTracker }

func (f *failBlocks) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	blocks := in.BlocksID
	in.BlocksID = ""
	iss, err := f.countingTracker.CreateIssue(ctx, source, in)
	if err != nil || blocks == "" {
		return iss, err
	}
	return iss, &tracker.FollowUpError{Identifier: iss.Identifier, Failed: []string{tracker.FollowUpBlocks}, Err: errors.New("down")}
}
