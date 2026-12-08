package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// noReaderTracker hides the memory tracker's ProjectContextReader.
type noReaderTracker struct{ tracker.Tracker }

// TestSingleIssueTrackerForwardsProjectContext: `itervox run` wraps the
// tracker, and the wrapper still reads the project brief's goal chain and
// project context through the real tracker (the orchestrator type-asserts
// its tracker to ProjectContextReader); over a tracker without the reader
// it answers ErrProjectContextUnsupported.
func TestSingleIssueTrackerForwardsProjectContext(t *testing.T) {
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", State: "Todo", ProjectSlug: "checkout"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, []string{"Todo"}, []string{"Done"})
	mt.SetProjectContext(domain.ProjectContext{Slug: "checkout", Name: "Checkout"})
	mt.SetGoalChain("id1", domain.GoalChain{ProjectSlug: "checkout",
		Milestone: &domain.GoalLink{Kind: domain.KnowledgeSourceMilestone, Title: "Beta"}})

	var wrapped tracker.Tracker = &singleIssueTracker{Tracker: mt, issueID: "id1"}
	r, ok := wrapped.(tracker.ProjectContextReader)
	require.True(t, ok, "the run's tracker keeps the project context reader")
	pc, err := r.FetchProjectContext(context.Background(), "checkout")
	require.NoError(t, err)
	assert.Equal(t, "Checkout", pc.Name)
	gc, err := r.FetchGoalChain(context.Background(), "id1")
	require.NoError(t, err)
	require.NotNil(t, gc.Milestone)
	assert.Equal(t, "Beta", gc.Milestone.Title)

	var plain tracker.Tracker = &singleIssueTracker{Tracker: noReaderTracker{mt}, issueID: "id1"}
	_, err = plain.(tracker.ProjectContextReader).FetchProjectContext(context.Background(), "checkout")
	require.ErrorIs(t, err, tracker.ErrProjectContextUnsupported)
	_, err = plain.(tracker.ProjectContextReader).FetchGoalChain(context.Background(), "id1")
	require.ErrorIs(t, err, tracker.ErrProjectContextUnsupported)
}
