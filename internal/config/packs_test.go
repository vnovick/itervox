package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func packsProject(t *testing.T) string {
	t.Helper()
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\n---\nDo {{ issue.title }}\n"), 0o644))
	return wf
}

func writeLayer(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// TestPacksWithoutResolverFailClosed: this package's tests link no pack
// resolver, so a configuration that enables a pack fails the load rather
// than running without the pack and its envelope.
func TestPacksWithoutResolverFailClosed(t *testing.T) {
	packResolverMu.RLock()
	registered := packResolver != nil
	packResolverMu.RUnlock()
	require.False(t, registered, "this package's tests link no pack resolver")
	wf := packsProject(t)
	writeLayer(t, ProjectSettingsPath(wf), `{ "packs": [{ "name": "acme/secfix", "version": "^1" }] }`)
	_, err := Load(wf)
	assert.ErrorIs(t, err, ErrNoPackSupport)

	// No packs: nothing to resolve.
	writeLayer(t, ProjectSettingsPath(wf), `{ "packs": [] }`)
	cfg, err := Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.PackEntries)
}

// TestPacksIsALayeredListSection: packs comes from a settings file whole,
// the highest layer that sets it wins, and its layer is recorded.
func TestPacksIsALayeredListSection(t *testing.T) {
	wf := packsProject(t)
	var seen *Config
	RegisterPackResolver(func(cfg *Config) error { seen = cfg; return nil })
	defer RegisterPackResolver(nil)

	writeLayer(t, ProjectSettingsPath(wf), `{ "packs": [{ "name": "acme/a", "version": "^1" }, { "name": "acme/b", "version": "1.0.0", "profiles": ["x"] }] }`)
	cfg, err := Load(wf)
	require.NoError(t, err)
	require.Same(t, cfg, seen)
	assert.Equal(t, LayerProject, cfg.PacksLayer)
	assert.Equal(t, []PackEntry{{Name: "acme/a", Version: "^1"}, {Name: "acme/b", Version: "1.0.0", Profiles: []string{"x"}}}, cfg.PackEntries)

	writeLayer(t, LocalSettingsPath(wf), `{ "packs": [{ "name": "acme/a", "version": "^2", "override_permissions": true, "cursor_approve_repo_mcps": true }] }`)
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, LayerLocal, cfg.PacksLayer)
	assert.Equal(t, []PackEntry{{Name: "acme/a", Version: "^2", OverridePermissions: true, CursorApproveRepoMCPs: true}}, cfg.PackEntries, "the local list replaces the project's whole")

	entries, layer, err := ReadPackEntries(wf)
	require.NoError(t, err)
	assert.Equal(t, LayerLocal, layer)
	assert.Equal(t, cfg.PackEntries, entries)
}

func TestParsePackEntriesRejects(t *testing.T) {
	cases := map[string]struct {
		v     any
		layer string
		want  string
	}{
		"not a list":     {map[string]any{}, LayerProject, "packs must be a list"},
		"entry not obj":  {[]any{"acme/a"}, LayerProject, "packs[0] must be an object"},
		"no slash":       {[]any{map[string]any{"name": "a", "version": "1"}}, LayerProject, "publisher/name"},
		"no version":     {[]any{map[string]any{"name": "acme/a"}}, LayerProject, "version range"},
		"duplicate":      {[]any{map[string]any{"name": "acme/a", "version": "1"}, map[string]any{"name": "acme/a", "version": "2"}}, LayerProject, "listed twice"},
		"unknown key":    {[]any{map[string]any{"name": "acme/a", "version": "1", "enabled": true}}, LayerProject, "packs[0].enabled is not a pack setting"},
		"profiles type":  {[]any{map[string]any{"name": "acme/a", "version": "1", "profiles": "x"}}, LayerProject, "profiles must be a list"},
		"override type":  {[]any{map[string]any{"name": "acme/a", "version": "1", "override_permissions": "yes"}}, LayerLocal, "true or false"},
		"override user":  {[]any{map[string]any{"name": "acme/a", "version": "1", "override_permissions": true}}, LayerUser, "not the user layer"},
		"override front": {[]any{map[string]any{"name": "acme/a", "version": "1", "override_permissions": true}}, LayerWorkflow, "not the workflow layer"},
		"cursor project": {[]any{map[string]any{"name": "acme/a", "version": "1", "cursor_approve_repo_mcps": true}}, LayerProject, "honoured only in the local settings layer"},
	}
	for name, c := range cases {
		_, err := parsePackEntries(c.v, c.layer)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), c.want, name)
	}
	// false is fine anywhere.
	_, err := parsePackEntries([]any{map[string]any{"name": "acme/a", "version": "1", "override_permissions": false}}, LayerProject)
	assert.NoError(t, err)
}

// TestVerifyChecksMessagesUnchanged: ParseVerifyChecks kept the profile
// verify messages word for word.
func TestVerifyChecksMessagesUnchanged(t *testing.T) {
	_, err := verifyChecksField(map[string]any{"verify": []any{map[string]any{"name": "ci", "run": "x"}}}, "coder")
	require.Error(t, err)
	assert.Equal(t, `config: agent.profiles.coder.verify[0].name "ci" is reserved for the pull request's CI checks`, err.Error())
}
