package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agent.plan_max_questions (#411): 3 when unset, 0 to 6 from any layer, and
// anything else stops the load; a settings save refuses it too.
func TestPlanMaxQuestionsDefaultsAndRange(t *testing.T) {
	t.Setenv("ITERVOX_USER_SETTINGS", "off")
	cfg, err := Load(writeWorkflowAt(t, t.TempDir(), ""))
	require.NoError(t, err)
	assert.Equal(t, 3, cfg.Agent.PlanMaxQuestions, "unset: the 0 to 3 the prompt asked for before")
	for _, n := range []int{0, 1, 6} {
		cfg, err := Load(writeWorkflowAt(t, t.TempDir(), fmt.Sprintf("agent:\n  plan_max_questions: %d\n", n)))
		require.NoError(t, err)
		assert.Equal(t, n, cfg.Agent.PlanMaxQuestions)
	}
	for _, n := range []int{-1, 7} {
		_, err := Load(writeWorkflowAt(t, t.TempDir(), fmt.Sprintf("agent:\n  plan_max_questions: %d\n", n)))
		assert.ErrorContains(t, err, "agent.plan_max_questions must be 0 to 6")
	}

	wf := writeWorkflowAt(t, t.TempDir(), "")
	require.NoError(t, os.MkdirAll(filepath.Dir(ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(ProjectSettingsPath(wf), []byte(`{"agent": {"plan_max_questions": 0}}`), 0o644))
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, 0, cfg.Agent.PlanMaxQuestions, "from the project settings file")

	assert.Error(t, ValidateSettingValue("agent.plan_max_questions", 7))
	assert.Error(t, ValidateSettingValue("agent.plan_max_questions", -1))
	assert.NoError(t, ValidateSettingValue("agent.plan_max_questions", 0))
}
