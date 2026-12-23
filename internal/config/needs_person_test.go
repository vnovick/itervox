package config_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestNeedsPersonKindsConfig (#387): needs_person.kinds is a layered
// setting (a settings file sets it); absent, any kind is kept and nobody is
// named; set, a listed kind is kept with whom it is for and any other kind
// is recorded as other; a malformed kind or value fails the load.
func TestNeedsPersonKindsConfig(t *testing.T) {
	assert.Contains(t, config.LayeredSections, "needs_person")

	cfg, err := config.Load(layeredProject(t, "", "", ""))
	require.NoError(t, err)
	assert.Empty(t, cfg.NeedsPerson.Kinds)
	assert.Equal(t, "scope", cfg.NeedsPerson.NeedsPersonKind("scope"), "no kinds: any kind is kept")
	assert.Equal(t, "", cfg.NeedsPerson.Mention("scope"))

	cfg, err = config.Load(layeredProject(t, "", "",
		`{"needs_person": {"kinds": {"product": "U0123ABCD", "architecture": " S0456EFGH ", "owner": "release owner"}}}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"product": "U0123ABCD", "architecture": "S0456EFGH", "owner": "release owner"}, cfg.NeedsPerson.Kinds)
	assert.Equal(t, "product", cfg.NeedsPerson.NeedsPersonKind("product"))
	assert.Equal(t, config.NeedsPersonOtherKind, cfg.NeedsPerson.NeedsPersonKind("scope"), "an unlisted kind is other")
	assert.Equal(t, "U0123ABCD", cfg.NeedsPerson.Mention("product"))
	assert.True(t, config.IsSlackMentionID("U0123ABCD"))
	assert.True(t, config.IsSlackMentionID("S0456EFGH"))
	assert.False(t, config.IsSlackMentionID("release owner"))
	assert.False(t, config.IsSlackMentionID("C0123ABCD"), "a channel is not a mention")

	tests := []struct {
		name, settings, wantErr string
	}{
		{"upper-case kind", `{"needs_person": {"kinds": {"Product": "U1"}}}`, `"Product" is not a kind`},
		{"kind with a space", `{"needs_person": {"kinds": {"pro duct": ""}}}`, `"pro duct" is not a kind`},
		{"kind too long", `{"needs_person": {"kinds": {"` + strings.Repeat("a", 33) + `": ""}}}`, "is not a kind"},
		{"number value", `{"needs_person": {"kinds": {"product": 7}}}`, "needs_person.kinds.product must be a string"},
		{"null value", `{"needs_person": {"kinds": {"product": null}}}`, "needs_person.kinds.product has no value"},
		{"every value null", `{"needs_person": {"kinds": {"product": null, "owner": null}}}`, "has no value"},
		{"not an object", `{"needs_person": {"kinds": ["product"]}}`, "needs_person.kinds must be an object"},
		{"value too long", `{"needs_person": {"kinds": {"product": "` + strings.Repeat("x", 65) + `"}}}`, "at most 64 characters"},
		{"angle brackets", `{"needs_person": {"kinds": {"product": "<!channel>"}}}`, "control character, < or >"},
		{"control character", `{"needs_person": {"kinds": {"product": "a\u0007b"}}}`, "control character, < or >"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Load(layeredProject(t, "", "", tc.settings))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}

	// An empty value lists the kind and names nobody: the list stays on.
	cfg, err = config.Load(layeredProject(t, "", "", `{"needs_person": {"kinds": {"product": ""}}}`))
	require.NoError(t, err)
	assert.Equal(t, config.NeedsPersonOtherKind, cfg.NeedsPerson.NeedsPersonKind("scope"))
	// A YAML key with no value (null) in the front matter is refused too.
	_, err = config.Load(layeredProject(t, "needs_person:\n  kinds:\n    product:\n", "", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs_person.kinds.product has no value")

	// A save is checked the same way before it is written.
	require.NoError(t, config.ValidateSettingValue("needs_person.kinds", map[string]any{"product": "U0123ABCD"}))
	err = config.ValidateSettingValue("needs_person.kinds", map[string]any{"Product": "U1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"Product" is not a kind`)
	err = config.ValidateSettingValue("needs_person.kinds", map[string]any{"product": nil})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has no value")
	err = config.ValidateSettingValue("needs_person.kinds", map[string]any{"product": "<!here>"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "control character, < or >")
}
