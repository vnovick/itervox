package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestRelatedConfigDefaultsAndSettingsLayer (docs/design/manager.md §3):
// absent, the related section is off with its defaults; a settings file sets
// it (a layered section) and so does the WORKFLOW.md front matter;
// non-positive values fall back to the defaults and max_items is capped.
func TestRelatedConfigDefaultsAndSettingsLayer(t *testing.T) {
	wf := layeredProject(t, "", "", "")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.RelatedConfig{
		Enabled: false, MaxItems: config.DefaultRelatedMaxItems,
		TokenBudget: config.DefaultRelatedTokenBudget, MaxAgeDays: config.DefaultRelatedMaxAgeDays,
	}, cfg.Related)
	assert.Equal(t, 5, config.DefaultRelatedMaxItems)
	assert.Equal(t, 400, config.DefaultRelatedTokenBudget)
	assert.Equal(t, 90, config.DefaultRelatedMaxAgeDays)

	wf = layeredProject(t, "", "", `{"related": {"enabled": true, "max_items": 3, "token_budget": 250, "max_age_days": 30}}`)
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.RelatedConfig{Enabled: true, MaxItems: 3, TokenBudget: 250, MaxAgeDays: 30}, cfg.Related)
	assert.Contains(t, config.LayeredSections, "related")

	// The user layer sets it too; zero and negative values are the defaults,
	// and too many items are capped.
	wf = layeredProject(t, "", `{"related": {"enabled": true, "max_items": 99, "token_budget": 0, "max_age_days": -4}}`, "")
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.RelatedConfig{
		Enabled: true, MaxItems: config.MaxRelatedMaxItems,
		TokenBudget: config.DefaultRelatedTokenBudget, MaxAgeDays: config.DefaultRelatedMaxAgeDays,
	}, cfg.Related)

	// The front matter still sets a layered section.
	wf = layeredProject(t, "related:\n  enabled: true\n  max_items: 2\n", "", "")
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.True(t, cfg.Related.Enabled)
	assert.Equal(t, 2, cfg.Related.MaxItems)

	// Every related key is in the published schema with the loader's default.
	for key, want := range map[string]any{
		"related.enabled": false, "related.max_items": config.DefaultRelatedMaxItems,
		"related.token_budget": config.DefaultRelatedTokenBudget, "related.max_age_days": config.DefaultRelatedMaxAgeDays,
	} {
		f, ok := config.SettingFieldFor(key)
		require.True(t, ok, key)
		assert.Equal(t, want, f.Default, key)
	}
}

// TestRelatedMaxAgeDaysIsBounded: related.max_age_days is capped at 100
// years when loaded (from a settings file or the front matter) and the
// Settings page refuses more, so the age limit never overflows into a
// negative or tiny duration.
func TestRelatedMaxAgeDaysIsBounded(t *testing.T) {
	wf := layeredProject(t, "", "", `{"related": {"enabled": true, "max_age_days": 213504}}`)
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.MaxRelatedMaxAgeDays, cfg.Related.MaxAgeDays, "a settings file")

	wf = layeredProject(t, "related:\n  enabled: true\n  max_age_days: 106752\n", "", "")
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, config.MaxRelatedMaxAgeDays, cfg.Related.MaxAgeDays, "the front matter")

	assert.Error(t, config.ValidateSettingValue("related.max_age_days", float64(213504)), "the Settings page refuses it")
	assert.NoError(t, config.ValidateSettingValue("related.max_age_days", float64(config.MaxRelatedMaxAgeDays)))
	assert.Equal(t, 36500, config.MaxRelatedMaxAgeDays)
}
