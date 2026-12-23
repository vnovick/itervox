package tracker_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestEditLabelNames (#368): removes by name ignoring case, keeps order and
// spelling, adds what is missing, and never removes a name it also adds.
func TestEditLabelNames(t *testing.T) {
	out, changed := tracker.EditLabelNames([]string{"Frontend", "Itervox-Compatible"}, []string{"itervox-built", "frontend"}, []string{"itervox-compatible", "frontend"})
	assert.True(t, changed)
	assert.Equal(t, []string{"Frontend", "itervox-built"}, out)
	out, changed = tracker.EditLabelNames([]string{"itervox-built"}, []string{"Itervox-Built"}, []string{"itervox-compatible"})
	assert.False(t, changed, "already swapped: nothing to write")
	assert.Equal(t, []string{"itervox-built"}, out)
}

// TestMemoryEditIssueLabels: the memory tracker edits the issue's labels,
// counts only edits that changed something, and fails on a missing issue.
func TestMemoryEditIssueLabels(t *testing.T) {
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "1", Identifier: "ENG-1", State: "Done", Labels: []string{"itervox-compatible"}}}, nil, nil)
	ctx := context.Background()
	require.NoError(t, mt.EditIssueLabels(ctx, "1", []string{"itervox-built"}, []string{"itervox-compatible"}))
	require.NoError(t, mt.EditIssueLabels(ctx, "1", []string{"itervox-built"}, []string{"itervox-compatible"}))
	assert.Equal(t, 1, mt.LabelEdits())
	iss, err := mt.FetchIssueDetail(ctx, "1")
	require.NoError(t, err)
	assert.Equal(t, []string{"itervox-built"}, iss.Labels)
	require.Error(t, mt.EditIssueLabels(ctx, "nope", []string{"x"}, nil))
}
