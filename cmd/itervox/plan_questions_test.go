package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/server"
)

// The plan service asks the planner for at most agent.plan_max_questions.
func TestPlanServicePassesTheQuestionLimit(t *testing.T) {
	f := &planDraftFake{}
	svc, _ := newTestPlanService(t, f)
	svc.cfg.Agent.PlanMaxQuestions = 2
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	require.Len(t, f.calls, 1)
	require.NotNil(t, f.calls[0].Request.QuestionLimit)
	assert.Equal(t, 2, *f.calls[0].Request.QuestionLimit)
}

// itervox doctor reports an agent.plan_max_questions outside 0 to 6 (the
// load refuses it) and exits non-zero.
func TestDoctorRejectsAPlanQuestionLimitOutOfRange(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	body := strings.Replace(ppWorkflow, "agent:\n  command: claude\n", "agent:\n  command: claude\n  plan_max_questions: 9\n", 1)
	require.NotEqual(t, ppWorkflow, body)
	require.NoError(t, os.WriteFile(wf, []byte(body), 0o644))
	report, code := runDoctorChecks(wf, nil)
	assert.Contains(t, report, "agent.plan_max_questions must be 0 to 6")
	assert.NotEqual(t, 0, code)
}
