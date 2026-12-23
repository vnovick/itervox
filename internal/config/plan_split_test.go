package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPlanSplitConfig (#388): agent.plan_split defaults to copying the
// dispatch labels and the assignee and holding the parent, with an unset
// parent link following parent_after_split; each key reads from WORKFLOW.md and the settings layer (any
// case); an unknown value or a non-string fails the load; a zero
// PlanSplitConfig (a Config built in code) means the defaults.
func TestPlanSplitConfig(t *testing.T) {
	t.Setenv("ITERVOX_USER_SETTINGS", "off")
	cfg, err := Load(writeWorkflowAt(t, t.TempDir(), ""))
	require.NoError(t, err)
	ps := cfg.Agent.PlanSplit
	assert.Equal(t, PlanSplitConfig{Labels: "dispatch", Assignee: "parent", ParentAfterSplit: "hold"}, ps, "parent unset")
	assert.True(t, ps.CopyAssignee())
	assert.True(t, ps.LinkParent())
	assert.True(t, ps.HoldParent())

	var zero PlanSplitConfig
	assert.Equal(t, PlanSplitLabelsDispatch, zero.LabelsMode())
	assert.True(t, zero.CopyAssignee() && zero.LinkParent() && zero.HoldParent(), "zero value: the defaults")

	cfg, err = Load(writeWorkflowAt(t, t.TempDir(),
		"agent:\n  plan_split:\n    labels: None\n    assignee: none\n    parent: none\n    parent_after_split: run\n"))
	require.NoError(t, err)
	ps = cfg.Agent.PlanSplit
	assert.Equal(t, PlanSplitLabelsNone, ps.LabelsMode())
	assert.False(t, ps.CopyAssignee())
	assert.False(t, ps.LinkParent())
	assert.False(t, ps.HoldParent())

	dir := t.TempDir()
	wf := writeWorkflowAt(t, dir, "")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"),
		[]byte(`{"agent": {"plan_split": {"labels": "all"}}}`), 0o644))
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, PlanSplitLabelsAll, cfg.Agent.PlanSplit.LabelsMode(), "the settings layer carries it too")
	assert.True(t, cfg.Agent.PlanSplit.HoldParent())

	// An unset parent follows parent_after_split; an explicit one wins.
	cfg, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    parent_after_split: run\n"))
	require.NoError(t, err)
	assert.False(t, cfg.Agent.PlanSplit.LinkParent(), "run, parent unset: not linked")
	cfg, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    parent_after_split: run\n    parent: link\n"))
	require.NoError(t, err)
	assert.True(t, cfg.Agent.PlanSplit.LinkParent(), "an explicit link wins")
	cfg, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    parent: none\n"))
	require.NoError(t, err)
	assert.False(t, cfg.Agent.PlanSplit.LinkParent(), "an explicit none wins over hold")
	assert.True(t, cfg.Agent.PlanSplit.HoldParent())
	_, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    parent: sideways\n"))
	require.ErrorContains(t, err, `agent.plan_split.parent must be one of link, none, got "sideways"`)

	_, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    parent_after_split: later\n"))
	require.ErrorContains(t, err, `agent.plan_split.parent_after_split must be one of hold, run, got "later"`)
	_, err = Load(writeWorkflowAt(t, t.TempDir(), "agent:\n  plan_split:\n    labels: [bug]\n"))
	require.ErrorContains(t, err, "agent.plan_split.labels must be one of dispatch, all, none")
}
