package orchestrator

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestPendingQuestionNamesTheRunThatAsked: a guardrail approval names the
// live run that asked, and the run context reports it as the pending run;
// a waiting question's run is persisted with it and loaded back. (A
// question asked at a run's exit is covered end to end by cmd/itervox's
// TestRunContextNamesTheRunThatAsked.)
func TestPendingQuestionNamesTheRunThatAsked(t *testing.T) {
	cfg := testConfig()
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, nil)
	state := NewState(cfg)
	state.Running["id1"] = &RunEntry{Issue: domain.Issue{ID: "id1", Identifier: "ENG-1"}, RunID: "run-1", SessionID: "run-1", Backend: "claude"}
	o.handleGuardrailApproval(&state, OrchestratorEvent{Type: EventGuardrailApproval, Identifier: "ENG-1",
		guardrail: &guardrailApprovalEvent{ID: "a1", RunID: "run-1", Command: "vercel --prod"}})
	entry := state.InputRequiredIssues["ENG-1"]
	require.NotNil(t, entry)
	assert.Equal(t, "run-1", entry.RunID)
	o.storeSnap(state)
	v, ok := o.RunContext("ENG-1")
	require.True(t, ok)
	assert.True(t, v.PendingApproval)
	assert.Equal(t, "run-1", v.PendingRunID, "an approval belongs to the live run that asked")

	path := filepath.Join(t.TempDir(), "input_required.json")
	o.SetInputRequiredFile(path)
	state.InputRequiredIssues["ENG-2"] = &InputRequiredEntry{IssueID: "id2", Identifier: "ENG-2", Context: "Which port?", RunID: "run-2", QueuedAt: time.Now()}
	o.storeSnap(state)
	loaded := o.loadInputRequiredFromDisk(NewState(cfg))
	require.NotNil(t, loaded.InputRequiredIssues["ENG-2"])
	assert.Equal(t, "run-2", loaded.InputRequiredIssues["ENG-2"].RunID, "the question's run survives a restart")
}

// TestRunContextAfterRestartReportsTheWaitingQuestion: run contexts are
// session-scoped, so after a restart an issue that waits on a question
// has none of its own. The run context still reports the question, its
// draft and the run that asked it (persisted with the question), as that
// run finished asking: a Slack reply box signed for that run before the
// restart still answers the question. A question that names no run (one
// rehydrated from the tracker) reports nothing a reply could be bound to.
func TestRunContextAfterRestartReportsTheWaitingQuestion(t *testing.T) {
	cfg := testConfig()
	path := filepath.Join(t.TempDir(), "input_required.json")
	before := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, nil)
	before.SetInputRequiredFile(path)
	state := NewState(cfg)
	state.InputRequiredIssues["ENG-2"] = &InputRequiredEntry{IssueID: "id2", Identifier: "ENG-2", Context: "Which port?",
		RunID: "run-2", ProfileName: "implementer", Backend: "claude", QueuedAt: time.Now(),
		Suggestion: &InputSuggestion{Text: "8080", DraftedBy: "manager"}}
	state.InputRequiredIssues["ENG-3"] = &InputRequiredEntry{IssueID: "id3", Identifier: "ENG-3", Context: "Ship it?", QueuedAt: time.Now()}
	state.InputRequiredIssues["ENG-4"] = &InputRequiredEntry{IssueID: "id4", Identifier: "ENG-4", Context: "Approve the PR?",
		RunID: "run-4", ProfileName: "reviewer", Reviewer: true, QueuedAt: time.Now()}
	before.storeSnap(state) // writes input_required.json

	after := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, nil)
	after.SetInputRequiredFile(path)
	after.storeSnap(after.loadInputRequiredFromDisk(NewState(cfg)))
	require.Empty(t, after.Snapshot().RunContexts, "a restart keeps no run context")

	v, ok := after.RunContext("ENG-2")
	require.True(t, ok, "the waiting question has a run context after a restart")
	assert.False(t, v.Live)
	assert.Equal(t, "run-2", v.RunID, "the run that asked")
	assert.Equal(t, "run-2", v.PendingRunID, "a reply binds to the run that asked")
	assert.Equal(t, "Which port?", v.PendingInput)
	assert.False(t, v.PendingApproval)
	assert.Equal(t, "worker", v.Kind)
	assert.Equal(t, "implementer", v.ProfileName)
	assert.Equal(t, string(TerminalInputRequired), v.Outcome)
	require.NotNil(t, v.Suggestion, "its drafted answer survives too")
	assert.Equal(t, "8080", v.Suggestion.Text)

	v, ok = after.RunContext("ENG-4")
	require.True(t, ok)
	assert.Equal(t, "reviewer", v.Kind, "a reviewer's question names a reviewer run")
	assert.Equal(t, "run-4", v.PendingRunID)

	_, ok = after.RunContext("ENG-3")
	assert.False(t, ok, "a question that names no run reports no run")
}
