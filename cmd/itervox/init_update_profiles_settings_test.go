package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestInitUpdateAddsTheDepsAnalyzerWhereTheProfilesLive: with the profiles in
// the settings file (a profile save or an earlier migration put them there),
// init --update adds a missing deps-analyzer profile to that file, not to
// WORKFLOW.md where it would conflict with them, and a re-run has nothing to
// do.
func TestInitUpdateAddsTheDepsAnalyzerWhereTheProfilesLive(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	t.Setenv("LINEAR_API_KEY", "fixture-not-a-real-key")
	dir := t.TempDir()
	path := filepath.Join(dir, "WORKFLOW.md")
	writeFileString(t, path, "---\nitervox_schema_version: 2\ntracker:\n  kind: linear\n  api_key: $LINEAR_API_KEY\n  project_slug: core\n"+
		"agent:\n  command: claude\n  deps_analyzer_profile: deps-analyzer\nguardrails:\n  enabled: true\n---\nWork on it.\n")
	for _, f := range []string{"SOUL.md", "INSTRUCTIONS.md"} {
		p := filepath.Join(dir, ".itervox", "agents", "coder", f)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		writeFileString(t, p, "# coder\n")
	}
	settings := config.ProjectSettingsPath(path)
	writeFileString(t, settings, `{"agent": {"profiles": {"coder": {"command": "claude", "soul_file": ".itervox/agents/coder/SOUL.md", "instructions_file": ".itervox/agents/coder/INSTRUCTIONS.md"}}}}`+"\n")

	var out, errOut bytes.Buffer
	require.NoError(t, initUpdate(path, false, false, -1, time.Unix(0, 0), &out, &errOut), errOut.String())
	data, err := config.ReadSettingsFile(settings)
	require.NoError(t, err)
	profiles := data["agent"].(map[string]any)["profiles"].(map[string]any)
	assert.Contains(t, profiles, "coder")
	assert.Contains(t, profiles, initDepsAnalyzerProfileName, "the scaffold joins the profiles in the settings file")
	front, _ := splitWorkflowText(t, readString(t, path))
	if agent, ok := front["agent"].(map[string]any); ok {
		assert.NotContains(t, agent, "profiles", "nothing is added to WORKFLOW.md")
	}
	cfg, err := config.Load(path)
	require.NoError(t, err)
	assert.Contains(t, cfg.Agent.Profiles, initDepsAnalyzerProfileName)
	assert.Contains(t, cfg.Agent.Profiles, "coder")

	out.Reset()
	errOut.Reset()
	require.NoError(t, initUpdate(path, false, false, -1, time.Unix(0, 0), &out, &errOut), errOut.String())
	assert.Contains(t, out.String(), "nothing to migrate")
}
