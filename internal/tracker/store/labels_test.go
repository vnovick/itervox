package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/store"
)

// TestStoreEditIssueLabels (#368): the store forwards a label edit to the
// adapter (every wrapped shape answers tracker.LabelEditor) and its own
// copy carries the edit at once, with no list read.
func TestStoreEditIssueLabels(t *testing.T) {
	iss := issue("1", "Done")
	iss.Labels = []string{"itervox-compatible", "frontend"}
	up := newCounting(iss)
	tr, _, err := store.Wrap(up, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	ctx := t.Context()
	_, err = tr.FetchIssuesByStates(ctx, board)
	require.NoError(t, err)
	calls := up.listCalls()

	le, ok := tr.(tracker.LabelEditor)
	require.True(t, ok, "the store answers tracker.LabelEditor")
	require.NoError(t, le.EditIssueLabels(ctx, "1", []string{"itervox-built"}, []string{"itervox-compatible"}))
	assert.Equal(t, 1, up.LabelEdits(), "the adapter wrote it")

	all, err := tr.FetchIssuesByStates(ctx, board)
	require.NoError(t, err)
	var got domain.Issue
	for _, i := range all {
		if i.ID == "1" {
			got = i
		}
	}
	assert.Equal(t, []string{"frontend", "itervox-built"}, got.Labels, "the store's copy carries the edit")
	assert.Equal(t, calls, up.listCalls())
}

// TestStoreEditIssueLabelsFailureLeavesCopy: a failed adapter write
// returns its error and leaves the store's copy alone.
func TestStoreEditIssueLabelsFailureLeavesCopy(t *testing.T) {
	iss := issue("1", "Done")
	iss.Labels = []string{"itervox-compatible"}
	up := newCounting(iss)
	up.FailLabelEdits(&tracker.LabelNotFoundError{Adapter: "memory", Labels: []string{"itervox-built"}})
	tr, _, err := store.Wrap(up, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	ctx := t.Context()
	_, err = tr.FetchIssuesByStates(ctx, board)
	require.NoError(t, err)
	require.Error(t, tr.(tracker.LabelEditor).EditIssueLabels(ctx, "1", []string{"itervox-built"}, []string{"itervox-compatible"}))
	all, err := tr.FetchIssuesByStates(ctx, board)
	require.NoError(t, err)
	var got *domain.Issue
	for _, i := range all {
		if i.ID == "1" {
			got = &i
		}
	}
	require.NotNil(t, got, "the issue is still in the store's copy")
	assert.Equal(t, []string{"itervox-compatible"}, got.Labels)
}
