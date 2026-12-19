package config_test

import (
	"strings"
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

// TestEmbeddingsWarningCoversRelatedWork: with related work on and
// memory.search hybrid, itervox doctor's embeddings line warns when no
// endpoint is set (related work matches by words alone) and when the
// api_key names an unset variable, memory on or not; it is one line when
// both features are on, memory's own line when only memory is on, and
// nothing with search bm25, with neither feature on, or with a key that
// resolved.
func TestEmbeddingsWarningCoversRelatedWork(t *testing.T) {
	hybrid := func(memoryOn, relatedOn bool, endpoint, unsetVar string) *config.Config {
		cfg := &config.Config{}
		cfg.Memory.Enabled = memoryOn
		cfg.Memory.Search = config.MemorySearchHybrid
		cfg.Memory.Embeddings.Endpoint = endpoint
		cfg.Memory.Embeddings.APIKeyUnsetVar = unsetVar
		cfg.Related.Enabled = relatedOn
		return cfg
	}
	const endpoint = "http://127.0.0.1:1/v1/embeddings"
	const noEndpoint = "memory.search is hybrid but memory.embeddings.endpoint is not set: "
	const unsetKey = "memory.embeddings.api_key names $DEMO_EMBED_KEY, which is not set: embeddings requests carry no key, and "

	assert.Equal(t, noEndpoint+"related work matches issues by words alone",
		hybrid(false, true, "", "").EmbeddingsWarning())
	assert.Equal(t, noEndpoint+"related work and memory search match by words alone",
		hybrid(true, true, "", "DEMO_EMBED_KEY").EmbeddingsWarning(), "one line; without an endpoint the key does not matter")
	assert.Equal(t, unsetKey+"related work falls back to words alone if the server needs one",
		hybrid(false, true, endpoint, "DEMO_EMBED_KEY").EmbeddingsWarning())
	both := hybrid(true, true, endpoint, "DEMO_EMBED_KEY")
	assert.Equal(t, unsetKey+"memory search and related work fall back to words alone if the server needs one",
		both.EmbeddingsWarning(), "one line for both features")
	assert.Equal(t, 1, strings.Count(both.EmbeddingsWarning(), "$DEMO_EMBED_KEY"))
	memoryOnly := hybrid(true, false, endpoint, "DEMO_EMBED_KEY")
	assert.Equal(t, memoryOnly.Memory.EmbeddingsKeyWarning(), memoryOnly.EmbeddingsWarning(), "memory alone: its own line")
	assert.NotEmpty(t, memoryOnly.EmbeddingsWarning())

	for name, cfg := range map[string]*config.Config{
		"related work off, no endpoint": hybrid(true, false, "", ""),
		"neither feature on":            hybrid(false, false, endpoint, "DEMO_EMBED_KEY"),
		"the key resolved":              hybrid(true, true, endpoint, ""),
	} {
		assert.Empty(t, cfg.EmbeddingsWarning(), name)
	}
	for _, cfg := range []*config.Config{hybrid(true, true, "", ""), hybrid(true, true, endpoint, "DEMO_EMBED_KEY")} {
		cfg.Memory.Search = config.MemorySearchBM25
		assert.Empty(t, cfg.EmbeddingsWarning(), "bm25 uses no embeddings")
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
