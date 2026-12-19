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
