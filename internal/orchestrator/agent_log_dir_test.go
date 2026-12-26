package orchestrator_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
)

// #400: a turn's agent log directory is the issue's own, named like its
// workspace: "_12" does not write into "#12"'s.
func TestAgentLogDirIsPerIssue(t *testing.T) {
	cfg := baseConfig()
	cfg.Polling.IntervalMs = 20
	mt := tracker.NewMemoryTracker([]domain.Issue{makeIssue("id1", "_12", "In Progress", nil, nil)},
		cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	wrapped := &capturingRunner{
		Runner: agenttest.NewFakeRunner([]agent.StreamEvent{{Type: "system", SessionID: "s1"}, {Type: "result", SessionID: "s1"}}),
		done:   make(chan struct{}),
	}
	orch := orchestrator.New(cfg, mt, wrapped, nil)
	logs := t.TempDir()
	orch.SetAgentLogDir(logs)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go orch.Run(ctx) //nolint:errcheck
	select {
	case <-wrapped.done:
	case <-ctx.Done():
		t.Fatal("runner was not invoked")
	}
	wrapped.mu.Lock()
	got := wrapped.logDir
	wrapped.mu.Unlock()
	assert.Equal(t, filepath.Join(logs, "___12.5F"), got)
}
