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

// TestPlanGateConfigRoundTrip: agent.plan_required_labels (trimmed, blanks
// and case-insensitive duplicates dropped) and agent.plan_auto_draft
// (default true) are read from WORKFLOW.md and the settings layer.
func TestPlanGateConfigRoundTrip(t *testing.T) {
	t.Setenv("ITERVOX_USER_SETTINGS", "off")
	cfg, err := Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_required_labels: [needs-plan, ' Needs-Plan ', '', risky]\n  plan_auto_draft: false\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"needs-plan", "risky"}, cfg.Agent.PlanRequiredLabels)
	assert.False(t, cfg.Agent.PlanAutoDraft)

	cfg, err = Load(writeWorkflowAt(t, t.TempDir(), ""))
	require.NoError(t, err)
	assert.Empty(t, cfg.Agent.PlanRequiredLabels, "absent: no gate")
	assert.True(t, cfg.Agent.PlanAutoDraft, "drafting is on by default")

	dir := t.TempDir()
	wf := writeWorkflowAt(t, dir, "")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"),
		[]byte(`{"agent": {"plan_required_labels": ["epic"], "plan_auto_draft": false}}`), 0o644))
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"epic"}, cfg.Agent.PlanRequiredLabels, "the settings layer carries it too")
	assert.False(t, cfg.Agent.PlanAutoDraft)
}
