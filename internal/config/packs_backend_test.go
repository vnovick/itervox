package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestSwitchToBackendAcceptsAPackProfilesOtherBackend (packs §5.4): a
// rate_limited rule may switch a pack profile to a backend the pack has a
// command for (AgentProfile.BackendCommands); another backend still fails.
func TestSwitchToBackendAcceptsAPackProfilesOtherBackend(t *testing.T) {
	profiles := map[string]config.AgentProfile{
		"primary":  {Command: "claude"},
		"fallback": {Command: "claude --model sonnet", Pack: "acme/secfix@1.2.0", BackendCommands: map[string]string{"codex": "codex -m gpt-5-codex"}},
	}
	require.NoError(t, config.ValidateAutomationsWithDefaults(switchRuleAutomations(), profiles, "claude"))
	rules := switchRuleAutomations()
	rules[0].Policy.SwitchToBackend = "cursor"
	require.Error(t, config.ValidateAutomationsWithDefaults(rules, profiles, "claude"))
}
