package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestKnowledgeConfigDefaultsAndSettingsLayer (project brief): absent, the
// knowledge section is off with its defaults; the project settings file sets
// it (a layered section), non-positive budgets fall back to the defaults.
func TestKnowledgeConfigDefaultsAndSettingsLayer(t *testing.T) {
	wf := layeredProject(t, "", "", "")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.KnowledgeConfig{
		Enabled: false, TokenBudget: config.DefaultKnowledgeTokenBudget,
		RefreshIntervalHours: config.DefaultKnowledgeRefreshIntervalHours,
		DraftTokenBudget:     config.DefaultKnowledgeDraftTokenBudget, DraftTimeoutMs: config.DefaultKnowledgeDraftTimeoutMs,
	}, cfg.Knowledge)

	wf = layeredProject(t, "", "", `{"knowledge": {"enabled": true, "token_budget": 800, "refresh_interval_hours": 0,
  "auto_approve_template": true, "draft_profile": " writer ", "draft_token_budget": 5000, "draft_timeout_ms": 30000}}`)
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.KnowledgeConfig{
		Enabled: true, TokenBudget: 800, RefreshIntervalHours: config.DefaultKnowledgeRefreshIntervalHours,
		AutoApproveTemplate: true, DraftProfile: "writer", DraftTokenBudget: 5000, DraftTimeoutMs: 30000,
	}, cfg.Knowledge)
	assert.Contains(t, config.LayeredSections, "knowledge")
}
