package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// followUpFailing creates the issue, then reports its board status write
// as failed: CreateIssue's partial success (tracker.PartialCreate).
type followUpFailing struct{ *tracker.MemoryTracker }

func (f followUpFailing) CreateIssue(ctx context.Context, source string, in tracker.NewIssue) (*domain.Issue, error) {
	is, err := f.MemoryTracker.CreateIssue(ctx, source, in)
	if err != nil {
		return nil, err
	}
	return is, &tracker.FollowUpError{Identifier: is.Identifier, Failed: []string{tracker.FollowUpStatus}, Err: errors.New("board write refused")}
}

// TestAgentCreateIssuePartialCreateIsRecorded: an agent's create_issue
// whose follow-up write failed is listed with the recent failures (the
// action answers with a warning too: TestCreateIssueKeepsAPartialCreate).
func TestAgentCreateIssuePartialCreateIsRecorded(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tracker.ActiveStates = []string{"Todo"}
	cfg.Polling.IntervalMs = 50
	mt := followUpFailing{tracker.NewMemoryTracker([]domain.Issue{{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "Todo"}},
		cfg.Tracker.ActiveStates, nil)}
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = orch.Run(ctx); close(done) }() // test driver
	t.Cleanup(func() { cancel(); <-done })

	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, notify: func() {}}
	created, err := adapter.CreateIssue(context.Background(), "ENG-1", tracker.NewIssue{Title: "Follow-up", State: "Todo"})
	require.True(t, tracker.PartialCreate(created, err))
	require.Eventually(t, func() bool {
		for _, f := range orch.Snapshot().RecentFailures {
			if f.Kind == orchestrator.FailureKindTrackerWrite && f.Identifier == created.Identifier && f.Source == "agent_create_issue" {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the partial create is recorded")
}

// TestActionWarningIsPrinted: an action's answer that carries a warning
// (a create-issue whose follow-up failed) is shown to the agent.
func TestActionWarningIsPrinted(t *testing.T) {
	assert.Equal(t, "board write refused", actionWarning([]byte(`{"ok":true,"issue":{},"warning":" board write refused "}`)))
	assert.Empty(t, actionWarning([]byte(`{"ok":true}`)))
	assert.Empty(t, actionWarning([]byte(`not json`)))
}

// TestTasksAdapterPassesTheFollowUpWarning: New task on the tracker whose
// follow-up write failed answers with the task and a warning.
func TestTasksAdapterPassesTheFollowUpWarning(t *testing.T) {
	cfg := &config.Config{}
	cfg.WorkflowPath = filepath.Join(t.TempDir(), "WORKFLOW.md")
	cfg.Tracker.ActiveStates = []string{"Todo"}
	mt := followUpFailing{tracker.NewMemoryTracker([]domain.Issue{{ID: "id-1", Identifier: "ENG-1", Title: "T", State: "Todo"}},
		cfg.Tracker.ActiveStates, nil)}
	orch := orchestrator.New(cfg, mt, nil, nil)
	a := newTasksAdapter(orch, cfg.WorkflowPath, nil, false)
	out, err := a.CreateTask(t.Context(), server.TaskCreateRequest{Title: "Add parser tests", Where: server.TaskWhereTracker})
	require.NoError(t, err)
	assert.NotEmpty(t, out.Identifier)
	assert.Contains(t, out.Warning, "board write refused")
}
