package orchestrator

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/tracker"
)

// countingCreateTracker counts CreateIssue calls and runs onCreate after
// each one.
type countingCreateTracker struct {
	tracker.Tracker
	creates  int
	onCreate func()
}

func (c *countingCreateTracker) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	c.creates++
	is, err := c.Tracker.CreateIssue(ctx, source, in)
	if c.onCreate != nil {
		c.onCreate()
	}
	return is, err
}

// TestAcceptLessonEnforcementRetryDoesNotDuplicateIssue: when the
// "Enforce:" issue was created but recording the acceptance on the lesson
// failed (the memory file broke in between), the error names the created
// issue and returns it, and accepting again once the file is fixed records
// that same issue without creating a second one.
func TestAcceptLessonEnforcementRetryDoesNotDuplicateIssue(t *testing.T) {
	f := newLessonFixture(t, nil)
	c := memory.Candidate{Trigger: memory.TriggerInputReply, Issue: "ENG-1", Corrections: []string{"Use the csv helper, not a new dependency."}, RunIDs: []string{"run-1"}}
	res, err := f.store.ProposeLesson(memory.NewLessonEntry(c, memory.TemplateDraft(c)), memory.ProposeOptions{Scope: memory.ScopeProject})
	require.NoError(t, err)
	id := res.Entry.ID
	_, ok, err := f.store.SuggestEnforcement(id, memory.Enforcement{Kind: memory.EnforceLint, Title: "Ban CSV deps", Draft: "Add a lint rule."})
	require.NoError(t, err)
	require.True(t, ok)

	path := memory.ProjectPath(f.wf)
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	ct := &countingCreateTracker{Tracker: f.o.tracker}
	ct.onCreate = func() { require.NoError(t, os.WriteFile(path, []byte(`{"memories": [`), 0o644)) }
	f.o.tracker = ct

	_, created, err := f.o.AcceptLessonEnforcement(t.Context(), id)
	require.Error(t, err, "the decision could not be recorded")
	require.NotNil(t, created, "the created issue is handed back")
	assert.Contains(t, err.Error(), created.Identifier, "and named in the error")
	assert.Equal(t, 1, ct.creates)

	ct.onCreate = nil
	require.NoError(t, os.WriteFile(path, good, 0o644))
	out, again, err := f.o.AcceptLessonEnforcement(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, 1, ct.creates, "the retry created no second Enforce: issue")
	require.NotNil(t, again)
	assert.Equal(t, created.Identifier, again.Identifier)
	assert.Equal(t, memory.EnforcementAccepted, out.Lesson.Enforcement.Status)
	assert.Equal(t, created.Identifier, out.Lesson.Enforcement.Issue)

	_, _, err = f.o.AcceptLessonEnforcement(t.Context(), id)
	require.ErrorIs(t, err, memory.ErrConflict)
	assert.Equal(t, 1, ct.creates)
}

// TestAcceptLessonEnforcementKeepsAPartialCreate: an "Enforce:" issue whose
// follow-up write failed exists, so the decision is recorded on it and a
// second accept is a conflict, never a second issue.
func TestAcceptLessonEnforcementKeepsAPartialCreate(t *testing.T) {
	f := newLessonFixture(t, nil)
	c := memory.Candidate{Trigger: memory.TriggerInputReply, Issue: "ENG-1", Corrections: []string{"Use the csv helper, not a new dependency."}, RunIDs: []string{"run-1"}}
	res, err := f.store.ProposeLesson(memory.NewLessonEntry(c, memory.TemplateDraft(c)), memory.ProposeOptions{Scope: memory.ScopeProject})
	require.NoError(t, err)
	id := res.Entry.ID
	_, ok, err := f.store.SuggestEnforcement(id, memory.Enforcement{Kind: memory.EnforceLint, Title: "Ban CSV deps", Draft: "Add a lint rule."})
	require.NoError(t, err)
	require.True(t, ok)
	ct := &countingCreateTracker{Tracker: followUpFailingTracker{f.o.tracker}}
	f.o.tracker = ct

	out, created, err := f.o.AcceptLessonEnforcement(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, created)
	require.NotNil(t, out.Lesson)
	require.NotNil(t, out.Lesson.Enforcement)
	assert.Equal(t, created.Identifier, out.Lesson.Enforcement.Issue, "recorded on the lesson")
	_, _, err = f.o.AcceptLessonEnforcement(t.Context(), id)
	require.ErrorIs(t, err, memory.ErrConflict)
	assert.Equal(t, 1, ct.creates)
}
