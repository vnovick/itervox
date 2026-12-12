package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPlannerProfileRoundTrip: agent.planner_profile is read from
// WORKFLOW.md and from the project settings layer, and defaults to "".
func TestPlannerProfileRoundTrip(t *testing.T) {
	t.Setenv("ITERVOX_USER_SETTINGS", "off")
	cfg, err := Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  planner_profile: planner\n"))
	require.NoError(t, err)
	assert.Equal(t, "planner", cfg.Agent.PlannerProfile)

	cfg, err = Load(writeWorkflowAt(t, t.TempDir(), ""))
	require.NoError(t, err)
	assert.Empty(t, cfg.Agent.PlannerProfile, "absent: empty (the reviewer profile, else agent.command)")

	dir := t.TempDir()
	wf := writeWorkflowAt(t, dir, "")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"),
		[]byte(`{"agent": {"planner_profile": "deep"}}`), 0o644))
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "deep", cfg.Agent.PlannerProfile, "the settings layer carries it too")
}
