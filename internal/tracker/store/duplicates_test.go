package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker/store"
)

// TestStoreRoundTripsDuplicates (docs/design/manager.md §3.2): an issue's
// duplicates (domain.Issue.DuplicatedBy) are written to the store file and
// a restarted store serves them as the tracker listed them, with no
// tracker request; an issue without duplicates stays without.
func TestStoreRoundTripsDuplicates(t *testing.T) {
	dir := t.TempDir()
	orig := issue("1", "Todo")
	orig.DuplicatedBy = []domain.DuplicateRef{
		{ID: "5", Identifier: "ENG-5", State: "Duplicate", URL: "https://linear.app/x/ENG-5"},
		{Identifier: "ENG-6"},
	}
	first, _, err := store.Wrap(newCounting(orig, issue("2", "Done")), storeConfig(t, dir))
	require.NoError(t, err)
	_, err = first.FetchCandidateIssues(t.Context())
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "tracker_store.json"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"DuplicatedBy":[{"ID":"5","Identifier":"ENG-5","State":"Duplicate","URL":"https://linear.app/x/ENG-5"}`)

	up := newCounting() // a restarted daemon's adapter
	second, _, err := store.Wrap(up, storeConfig(t, dir))
	require.NoError(t, err)
	all, err := second.FetchIssuesByStates(t.Context(), board)
	require.NoError(t, err)
	got := map[string]domain.Issue{}
	for _, is := range all {
		got[is.Identifier] = is
	}
	require.Contains(t, got, "ENG-1")
	assert.Equal(t, orig.DuplicatedBy, got["ENG-1"].DuplicatedBy)
	assert.Nil(t, got["ENG-2"].DuplicatedBy)
	assert.Zero(t, up.listCalls(), "served from the file")
}
