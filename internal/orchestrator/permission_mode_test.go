package orchestrator

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// modeCapturingRunner records the permission mode of every turn.
type modeCapturingRunner struct {
	mu    sync.Mutex
	modes []agent.PermissionMode
}

func (r *modeCapturingRunner) RunTurn(_ context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, _, _, _, _, _ string, _, _ int, mode agent.PermissionMode) (agent.TurnResult, error) {
	r.mu.Lock()
	r.modes = append(r.modes, mode)
	r.mu.Unlock()
	return agent.TurnResult{ResultText: "done", InputTokens: 1, OutputTokens: 1, TotalTokens: 2}, nil
}

// TestWorkerPermissionModeResolution runs the real runWorker and checks the
// mode its turn launches with: a profile's own permission_mode wins, a
// profile that sets none and a run with no profile take
// agent.permission_mode, and with neither the built-in bypass applies.
func TestWorkerPermissionModeResolution(t *testing.T) {
	for name, tc := range map[string]struct {
		agentMode, profile, profileMode string
		want                            agent.PermissionMode
	}{
		"profile wins over agent default":  {config.PermissionModeSandbox, "p", config.PermissionModeBypass, agent.PermissionBypass},
		"profile without mode takes agent": {config.PermissionModeSandbox, "p", "", agent.PermissionSandbox},
		"no profile takes agent default":   {config.PermissionModeSandbox, "", "", agent.PermissionSandbox},
		"built-in default":                 {"", "", "", agent.PermissionBypass},
		"profile sandbox, no agent mode":   {"", "p", config.PermissionModeSandbox, agent.PermissionSandbox},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := automationBaseCfg()
			cfg.Agent.MaxTurns = 1
			cfg.Agent.PermissionMode = tc.agentMode
			cfg.Agent.Profiles["p"] = config.AgentProfile{PermissionMode: tc.profileMode}
			issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
			mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
			runner := &modeCapturingRunner{}
			o := New(cfg, mt, runner, &stubWorkspaceProvider{path: t.TempDir()})
			o.events = make(chan OrchestratorEvent, 64)
			o.workersWg.Add(issue.Identifier)
			o.runWorker(t.Context(), issue, 0, "", "claude", "claude", tc.profile, true, nil, nil, nil)
			runner.mu.Lock()
			defer runner.mu.Unlock()
			require.NotEmpty(t, runner.modes)
			assert.Equal(t, tc.want, runner.modes[0])
		})
	}
}
