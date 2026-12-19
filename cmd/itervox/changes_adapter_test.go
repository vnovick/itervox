package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
)

// helperRunner: the worker asks a question; the manager's input_required
// helper blocks in its first turn until released, so a test can read the
// issue's run context while the helper runs.
type helperRunner struct {
	release, started chan struct{}
	once             sync.Once
}

func (r *helperRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, prompt, _, _, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	if !strings.Contains(prompt, "MANAGER-ROLE") {
		return agent.TurnResult{SessionID: "worker-session", InputTokens: 7, OutputTokens: 3,
			InputRequired: true, FailureText: "Which database should the export use?"}, nil
	}
	r.once.Do(func() { close(r.started) })
	select {
	case <-r.release:
	case <-ctx.Done():
		return agent.TurnResult{}, ctx.Err()
	}
	return agent.TurnResult{SessionID: "manager-session", InputTokens: 5, OutputTokens: 3, ResultText: "drafted"}, nil
}

// servedRunContext is the part of GET /api/v1/issues/{identifier}/context's
// run the hub's Slack channel reads, decoded from the row as served.
type servedRunContext struct {
	RunID        string `json:"runId"`
	Live         bool   `json:"live"`
	Kind         string `json:"kind"`
	PendingInput string `json:"pendingInput"`
	PendingRunID string `json:"pendingRunId"`
}

func serveRunContext(t *testing.T, c changesAdapter, identifier string) servedRunContext {
	t.Helper()
	row, ok := c.RunContext(identifier)
	require.True(t, ok)
	raw, err := json.Marshal(row)
	require.NoError(t, err)
	var out servedRunContext
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// askingRunID is the run the issue's input_required feed event names: the
// run that asked, which the hub signs Slack's reply box for.
func askingRunID(o *orchestrator.Orchestrator, identifier string) string {
	id := ""
	for _, ev := range o.Feed(0, 0).Events {
		if ev.Kind == orchestrator.FeedInputRequired && ev.Identifier == identifier {
			id = ev.Payload.RunID
		}
	}
	return id
}

// TestRunContextNamesTheRunThatAsked: the run context Slack reads names
// the run that asked the waiting question (run.pendingRunId, the run its
// input_required feed event names) while the manager's input_required
// helper runs on the issue and after it exits, when the context's own run
// (runId) is the helper's. Slack binds a reply to the question's run, so a
// person's answer still reaches the question.
func TestRunContextNamesTheRunThatAsked(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tracker.ActiveStates = []string{"Todo", "In Progress"}
	cfg.Tracker.TerminalStates = []string{"Done", "Cancelled"}
	cfg.Agent.MaxConcurrentAgents = 3
	cfg.Agent.MaxConcurrentAgentsByState = map[string]int{}
	cfg.Agent.MaxTurns = 2
	cfg.Polling.IntervalMs = 20
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"implementer": {Command: "claude", Instructions: "IMPLEMENTER-ROLE"},
		"manager":     {Command: "claude", Instructions: "MANAGER-ROLE", AllowedActions: []string{"comment", "suggest_input"}},
	}
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "Export", State: "In Progress"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	runner := &helperRunner{release: make(chan struct{}), started: make(chan struct{})}
	orch := orchestrator.New(cfg, mt, runner, nil)
	orch.SetIssueProfile("ENG-1", "implementer")
	// The manager template's rule: every question, no filter, no auto_resume.
	orch.SetInputRequiredAutomations([]orchestrator.InputRequiredAutomation{{ID: "manager-draft-answer", ProfileName: "manager"}})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan struct{})
	go func() { _ = orch.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case <-runner.started:
	case <-time.After(20 * time.Second):
		t.Fatal("the input_required helper never started")
	}
	// Feed reads the published snapshot, which the loop stores after the
	// iteration that started the helper, so the helper can start before
	// the question's event is visible: wait for the event.
	var asked string
	require.Eventually(t, func() bool {
		asked = askingRunID(orch, "ENG-1")
		return asked != ""
	}, 10*time.Second, 10*time.Millisecond, "the question's input_required feed event names its run")
	adapter := changesAdapter{orch: orch}
	var rc servedRunContext
	require.Eventually(t, func() bool {
		rc = serveRunContext(t, adapter, "ENG-1")
		return rc.Live && rc.Kind == "automation"
	}, 10*time.Second, 10*time.Millisecond, "the helper is the issue's live run")
	assert.NotEqual(t, asked, rc.RunID, "the context's own run is the helper's")
	assert.NotEmpty(t, rc.PendingInput, "the question still waits")
	assert.Equal(t, asked, rc.PendingRunID, "while the helper runs, the context names the run that asked")

	helper := rc.RunID
	close(runner.release)
	require.Eventually(t, func() bool { return len(orch.Snapshot().Running) == 0 }, 10*time.Second, 10*time.Millisecond)
	require.Contains(t, orch.Snapshot().InputRequiredIssues, "ENG-1", "no auto_resume: the question still waits for a person")
	rc = serveRunContext(t, adapter, "ENG-1")
	assert.Equal(t, helper, rc.RunID, "the newest finished context is the helper's")
	assert.Equal(t, asked, rc.PendingRunID, "after the helper exits, the context still names the run that asked")
}
