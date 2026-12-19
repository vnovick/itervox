package linear

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
)

// TestNormalizeReadsDuplicateRelations (docs/design/manager.md §3.2): the
// inverse relations of type "duplicate" name the issues that duplicate this
// one (DuplicatedBy), read from the same list as the "blocks" relations;
// a duplicate is not a blocker, a "related" relation is neither, and a
// repeat is kept once.
func TestNormalizeReadsDuplicateRelations(t *testing.T) {
	raw := map[string]any{
		"id": "id-1", "identifier": "DEMO-1", "title": "Export orders as CSV",
		"state": map[string]any{"name": "In Progress"},
		"inverseRelations": map[string]any{"nodes": []any{
			map[string]any{"type": "duplicate", "issue": map[string]any{
				"id": "id-5", "identifier": "DEMO-5", "url": "https://linear.app/x/DEMO-5",
				"state": map[string]any{"name": "Duplicate"},
			}},
			map[string]any{"type": " Duplicate ", "issue": map[string]any{"id": "id-5", "identifier": "DEMO-5"}},
			map[string]any{"type": "blocks", "issue": map[string]any{"id": "id-2", "identifier": "DEMO-2"}},
			map[string]any{"type": "related", "issue": map[string]any{"id": "id-3", "identifier": "DEMO-3"}},
			map[string]any{"type": "duplicate", "issue": map[string]any{"id": "id-6", "identifier": "DEMO-6"}},
			map[string]any{"type": "duplicate"},
		}},
	}
	is := normalizeIssue(raw)
	require.NotNil(t, is)
	assert.Equal(t, []domain.DuplicateRef{
		{ID: "id-5", Identifier: "DEMO-5", State: "Duplicate", URL: "https://linear.app/x/DEMO-5"},
		{ID: "id-6", Identifier: "DEMO-6"},
	}, is.DuplicatedBy)
	require.Len(t, is.BlockedBy, 1, "a duplicate is not a blocker")
	assert.Equal(t, "DEMO-2", *is.BlockedBy[0].Identifier)

	none := normalizeIssue(map[string]any{"id": "id-9", "identifier": "DEMO-9", "title": "Alone"})
	require.NotNil(t, none)
	assert.Nil(t, none.DuplicatedBy, "nil, not empty: a listing compares equal to the stored copy")
}
