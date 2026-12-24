package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestNoAgentStartsWhileHalted (#375): while the daemon is halted a plan
// draft and a dependency analysis, manual or scheduled, are refused with
// server.ErrHalted and call no agent; after the resume both start.
func TestNoAgentStartsWhileHalted(t *testing.T) {
	enabled := true
	cfg := &config.Config{
		Agent: config.AgentConfig{
			DepsAnalyzerChunkSize: 8,
			Profiles: map[string]config.AgentProfile{
				"deps-analyzer": {Command: "stub-analyzer", Enabled: &enabled},
			},
		},
		Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}},
	}
	tr := tracker.NewMemoryTracker(nil, []string{"Todo"}, nil)
	runner := &stubRunner{response: `{"edges":[]}`}
	orch := orchestrator.New(cfg, tr, runner, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = orch.Run(ctx); close(done) }() // test driver
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool {
		_, err := orch.Halt(ctx, "loop", "test")
		return err == nil
	}, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, orch.Halted, 5*time.Second, 5*time.Millisecond)

	deps := newDepsAnalyzerService(ctx, orch, cfg, tr, runner, t.TempDir()+"/sidecar.json", "", func() {})
	f := &planDraftFake{}
	plans, _ := newTestPlanService(t, f)
	plans.orch = orch

	before := runner.calls.Load()
	for _, trigger := range []string{depsAnalyzeTriggerManual, "auto"} {
		_, _, err := deps.EnqueueAnalysisWithTrigger("deps-analyzer", "auto", trigger)
		assert.ErrorIs(t, err, server.ErrHalted, "analysis, trigger %s", trigger)
	}
	_, err := plans.StartPlan(ctx, "ENG-1", server.PlanDraftRequest{})
	assert.ErrorIs(t, err, server.ErrHalted, "plan draft")
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, before, runner.calls.Load(), "no analyzer pass while halted")
	f.mu.Lock()
	assert.Empty(t, f.calls, "no planner turn while halted")
	f.mu.Unlock()

	_, err = orch.ResumeDispatch(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return !orch.Halted() }, 5*time.Second, 5*time.Millisecond)
	id, _, err := deps.EnqueueAnalysis("deps-analyzer", "auto")
	require.NoError(t, err, "control: the analysis starts after the resume")
	require.Eventually(t, func() bool { r, ok := deps.Status(id); return ok && r.Status != "queued" && r.Status != "running" },
		5*time.Second, 5*time.Millisecond)
	_, err = plans.StartPlan(ctx, "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err, "control: the plan draft starts after the resume")
	plans.Close()
}
