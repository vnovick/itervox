package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// packFixer is a pack profile as the resolver builds it: its command on its
// default backend plus its command on each other backend the pack lists.
func packFixer() config.AgentProfile {
	return config.AgentProfile{
		Command: "claude --model sonnet",
		Backend: "claude",
		Pack:    "acme/secfix@1.2.0",
		BackendCommands: map[string]string{
			"codex":    "codex -m gpt-5-codex -c 'model_reasoning_effort=\"high\"'",
			"opencode": "opencode --model anthropic/claude-sonnet",
		},
	}
}

// TestPackProfileBackendSwitchUsesThePacksCommand (packs §5.4): when the
// issue's backend differs from a pack profile's (an operator pin, an
// automatic switch, a recovery run), the resolver runs the pack's command
// for that backend — its model and args — instead of refusing; a backend
// the pack does not list is still refused; a project profile is unchanged.
func TestPackProfileBackendSwitchUsesThePacksCommand(t *testing.T) {
	p := packFixer()
	got := resolveDispatchTarget(dispatchTargetInput{DefaultCommand: "claude", Profile: &p, IssueBackend: "codex"})
	assert.Equal(t, "codex", got.Backend)
	assert.Equal(t, p.BackendCommands["codex"], got.Command)
	assert.Equal(t, got.Command, got.RunnerCommand)
	assert.Empty(t, got.Reason)

	// Pinned to codex, a recovery run back on claude gets the primary.
	got = resolveDispatchTarget(dispatchTargetInput{DefaultCommand: "claude", Profile: &p, IssueBackend: "codex", RecoveryBackend: "claude"})
	assert.Equal(t, "claude", got.Backend)
	assert.Equal(t, "claude --model sonnet", got.Command)

	got = resolveDispatchTarget(dispatchTargetInput{DefaultCommand: "claude", Profile: &p, IssueBackend: "cursor"})
	assert.Equal(t, "claude", got.Backend, "the pack does not list cursor: refused as before")
	assert.NotEmpty(t, got.Reason)

	proj := config.AgentProfile{Command: "claude --model sonnet"}
	got = resolveDispatchTarget(dispatchTargetInput{DefaultCommand: "claude", Profile: &proj, IssueBackend: "codex"})
	assert.Equal(t, "claude", got.Backend, "a project profile keeps CORE-115's refusal")
	assert.NotEmpty(t, got.Reason)
}

// TestPackProfileBackendFallbackUsesThePacksCommand: a claude limit
// reroutes a pack profile's issue through agent.backend_fallback
// (on_unmapped: backend_hint) to codex, running the pack's codex command.
// Before pass 2 the reroute was refused (the hint over a claude command).
func TestPackProfileBackendFallbackUsesThePacksCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := breakerIssue("1")
	fb := fallbackOn()
	fb.ProfileMap = nil
	fb.OnUnmapped = config.BackendFallbackUnmappedBackendHint
	o, rr := breakerOrchestrator(t, fb, a)
	o.cfg.Agent.Profiles["secfix.fixer"] = packFixer()
	state := NewState(o.cfg)
	state.IssueProfiles[a.Identifier] = "secfix.fixer"

	state = limitExit(ctx, o, state, a, "secfix.fixer", "claude", 0, TerminalRateLimited, quotaLimit(time.Now().Add(time.Hour)))
	require.Contains(t, state.Running, a.ID)
	assert.Equal(t, "codex", state.Running[a.ID].Backend)
	rr.waitCount(t, "codex", 1)
	cmds := rr.snapshot()
	require.Len(t, cmds, 1)
	assert.True(t, strings.HasSuffix(cmds[0], "codex -m gpt-5-codex -c 'model_reasoning_effort=\"high\"'"), cmds[0])
	cancel()
}

// TestOperatorPinAcceptsAPackProfilesOtherBackend: the dashboard's backend
// pin check (CheckIssueBackendPin) accepts a backend the pack profile has a
// command for and still refuses one it has not.
func TestOperatorPinAcceptsAPackProfilesOtherBackend(t *testing.T) {
	o, _ := breakerOrchestrator(t, config.BackendFallbackConfig{})
	o.cfg.Agent.Profiles["secfix.fixer"] = packFixer()
	o.SetIssueProfile("ENG-1", "secfix.fixer")
	require.NoError(t, o.CheckIssueBackendPin("ENG-1", "codex"))
	require.NoError(t, o.CheckIssueBackendPin("ENG-1", "opencode"))
	require.Error(t, o.CheckIssueBackendPin("ENG-1", "cursor"))
}
