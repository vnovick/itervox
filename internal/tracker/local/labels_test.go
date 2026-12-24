package local

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestLocalEditIssueLabels (#368): the label edit rewrites the issue
// file's labels (read from the file itself), and an edit that changes
// nothing leaves the file untouched.
func TestLocalEditIssueLabels(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	created, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "T", State: "Done", Labels: []string{"itervox-compatible", "cli"}})
	require.NoError(t, err)

	var le tracker.LabelEditor = tr
	require.NoError(t, le.EditIssueLabels(ctx, created.ID, []string{"itervox-built"}, []string{"Itervox-Compatible"}))
	again := New(Config{Dir: dir, ActiveStates: []string{"Todo"}})
	iss, err := again.FetchIssueDetail(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"cli", "itervox-built"}, iss.Labels, "the file carries the edit")

	path := tr.entries[created.ID].path
	// A later clock: a write would change the file's updated stamp.
	tr.now = func() time.Time { return time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC) }
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, le.EditIssueLabels(ctx, created.ID, []string{"itervox-built"}, []string{"itervox-compatible"}))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "an edit with nothing to change does not write")

	assert.Error(t, le.EditIssueLabels(ctx, "ITX-99", []string{"x"}, nil))
}

// TestTasksEditIssueLabels: the tasks join edits a task's labels in its
// file and forwards a tracker issue's edit to the tracker.
func TestTasksEditIssueLabels(t *testing.T) {
	ctx := context.Background()
	tasks, _ := newTestTracker(t)
	task, err := tasks.CreateIssue(ctx, "", tracker.NewIssue{Title: "T", State: "Done", Labels: []string{"a"}})
	require.NoError(t, err)
	main := tracker.NewMemoryTracker([]domain.Issue{{ID: "uuid-1", Identifier: "ENG-1", State: "Done", Labels: []string{"a"}}}, nil, nil)
	joined := WithTasks(main, tasks)
	le, ok := joined.(tracker.LabelEditor)
	require.True(t, ok)
	require.NoError(t, le.EditIssueLabels(ctx, task.ID, []string{"b"}, []string{"a"}))
	require.NoError(t, le.EditIssueLabels(ctx, "uuid-1", []string{"b"}, []string{"a"}))
	assert.Equal(t, 1, main.LabelEdits())
	got, err := tasks.FetchIssueDetail(ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, got.Labels)
}
