package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestFaultPatternsLoadAndOverride (#390): the fault signatures default to
// the built-in lists and are configurable per cause, like
// agent.rate_limit_error_patterns; the loaded list is a copy (a caller
// cannot edit the defaults through it).
func TestFaultPatternsLoadAndOverride(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("")))
	require.NoError(t, err)
	assert.Equal(t, config.DefaultProviderErrorPatterns, cfg.Agent.ProviderErrorPatterns)
	assert.Equal(t, config.DefaultNetworkErrorPatterns, cfg.Agent.NetworkErrorPatterns)
	assert.Equal(t, config.DefaultDiskErrorPatterns, cfg.Agent.DiskErrorPatterns)
	assert.Equal(t, config.DefaultForgeErrorPatterns, cfg.Agent.ForgeErrorPatterns)
	cfg.Agent.ProviderErrorPatterns[0] = "edited"
	assert.NotEqual(t, "edited", config.DefaultProviderErrorPatterns[0], "the defaults are not shared")

	cfg, err = config.Load(workflowWithContent(t, minimal(`agent:
  provider_error_patterns: ["upstream model unavailable"]
  network_error_patterns: ["proxy unreachable"]
  disk_error_patterns: ["volume full"]
  forge_error_patterns: ["gitea down"]
`)))
	require.NoError(t, err)
	assert.Equal(t, []string{"upstream model unavailable"}, cfg.Agent.ProviderErrorPatterns)
	assert.Equal(t, []string{"proxy unreachable"}, cfg.Agent.NetworkErrorPatterns)
	assert.Equal(t, []string{"volume full"}, cfg.Agent.DiskErrorPatterns)
	assert.Equal(t, []string{"gitea down"}, cfg.Agent.ForgeErrorPatterns)
}

// TestRunOnBaseFailureFilter (#390): filter.run_on_base_failure parses and
// is meaningful on pr_check_completed only.
func TestRunOnBaseFailureFilter(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal(`automations:
  - id: fix-ci
    profile: fixer
    trigger:
      type: pr_check_completed
    filter:
      run_on_base_failure: true
`)))
	require.NoError(t, err)
	require.Len(t, cfg.Automations, 1)
	assert.True(t, cfg.Automations[0].Filter.RunOnBaseFailure)
	profiles := map[string]config.AgentProfile{"fixer": {}}
	require.NoError(t, config.ValidateAutomations(cfg.Automations, profiles))

	other := []config.AutomationConfig{{ID: "a", Enabled: true, Profile: "fixer",
		Trigger: config.AutomationTriggerConfig{Type: config.AutomationTriggerPRSynchronized},
		Filter:  config.AutomationFilterConfig{RunOnBaseFailure: true}}}
	assert.ErrorContains(t, config.ValidateAutomations(other, profiles), "filter.run_on_base_failure is only meaningful on pr_check_completed")
}
