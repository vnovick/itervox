package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/server"
)

// The planner sees what an earlier plan decided (#412): the research
// action's own search, over the project's real records, puts the earlier
// plan with its answered question in the planner's earlier-work block, and
// the planner's turn gets the read-only research grant: valid on the real
// search route for its issue during the turn, for research only, and
// revoked when the turn ends.
func TestPlannerSeesAnEarlierPlanAndGetsAResearchGrant(t *testing.T) {
	f := newResearchFixture(t, []domain.Issue{
		{ID: "id-7", Identifier: "ENG-7", Title: "Retry failed jobs", State: "Done"},
		{ID: "id-1", Identifier: "ENG-1", Title: "Fix retries", State: "Todo"},
	})
	_, err := f.plans.Update("ENG-7", func(p *issueplan.Plan, _ bool) error {
		*p = issueplan.Plan{Identifier: "ENG-7", Status: issueplan.StatusApproved, Revision: 2, Summary: "Retry failed jobs with backoff.",
			Rounds: []issueplan.Round{{Revision: 1, Questions: []issueplan.Question{{ID: "q1", Text: "How many retries before a job fails?"}},
				Answers: map[string]string{"q1": "three retries, then fail"}}}}
		return nil
	})
	require.NoError(t, err)

	var during struct {
		in                    issueplan.DraftInput
		search, comment, read int
		shim                  bool
	}
	fake := &planDraftFake{}
	svc, _ := newTestPlanService(t, fake)
	svc.setResearcher(f.adapter)
	svc.setActionBridge(f.grants, "http://127.0.0.1:8090")
	svc.cfg.Agent.Egress = config.EgressAllowlist
	svc.draft = func(ctx context.Context, in issueplan.DraftInput) (issueplan.Content, issueplan.Tokens, error) {
		during.in = in
		_, statErr := os.Stat(filepath.Join(in.PathPrepend, "itervox"))
		during.shim = statErr == nil
		token := envValue(in.Env, "ITERVOX_ACTION_TOKEN")
		during.search = f.postCode("search-work", "ENG-1", token, map[string]any{"query": "retries"})
		during.read = f.postCode("read-work", "ENG-1", token, map[string]any{"id": "plan:ENG-7"})
		during.comment = f.postCode("comment", "ENG-1", token, map[string]any{"body": "hi"})
		return fake.draft(ctx, in)
	}
	_, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()

	req := during.in.Request
	assert.Contains(t, req.EarlierWork, "## Earlier work")
	assert.Contains(t, req.EarlierWork, "plan:ENG-7")
	assert.NotContains(t, req.EarlierWork, "issue:ENG-1", "the issue's own records are left out")
	assert.Contains(t, req.EarlierWork, server.ResearchOpenTag)
	assert.Contains(t, req.EarlierWork, server.ResearchCloseTag)
	assert.Contains(t, req.EarlierWork, server.ResearchUntrusted)
	assert.True(t, req.ResearchCommands)

	assert.Equal(t, "http://127.0.0.1:8090", envValue(during.in.Env, "ITERVOX_DAEMON_URL"))
	assert.Equal(t, "ENG-1", envValue(during.in.Env, "ITERVOX_ISSUE_IDENTIFIER"))
	assert.True(t, during.shim, "the itervox shim is on the turn's PATH")
	require.NotNil(t, during.in.Egress)
	assert.Contains(t, during.in.Egress.LocalPorts, 8090, "the sandbox reaches the daemon's API")
	assert.Equal(t, http.StatusOK, during.search)
	assert.Equal(t, http.StatusOK, during.read)
	assert.Equal(t, http.StatusForbidden, during.comment, "the grant is research only")

	token := envValue(during.in.Env, "ITERVOX_ACTION_TOKEN")
	_, _, ok := f.grants.Validate(token, "ENG-1", config.AgentActionResearch, time.Now())
	assert.False(t, ok, "revoked when the turn ended")
	_, statErr := os.Stat(during.in.PathPrepend)
	assert.True(t, os.IsNotExist(statErr), "the shim is removed")
}

// Without the daemon's action grants the planner still gets the earlier
// work, but no grant and no commands; without a researcher, neither.
func TestPlannerWithoutTheActionBridge(t *testing.T) {
	f := newResearchFixture(t, []domain.Issue{{ID: "id-7", Identifier: "ENG-7", Title: "Retry failed jobs", State: "Done"}})
	_, err := f.plans.Update("ENG-7", func(p *issueplan.Plan, _ bool) error {
		*p = issueplan.Plan{Identifier: "ENG-7", Status: issueplan.StatusApproved, Revision: 1, Summary: "Fix retries for failed jobs."}
		return nil
	})
	require.NoError(t, err)
	fake := &planDraftFake{}
	svc, _ := newTestPlanService(t, fake)
	svc.setResearcher(f.adapter)
	_, err = svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	require.Len(t, fake.calls, 1)
	assert.Contains(t, fake.calls[0].Request.EarlierWork, "plan:ENG-7")
	assert.False(t, fake.calls[0].Request.ResearchCommands)
	assert.Empty(t, fake.calls[0].Env)

	bare := &planDraftFake{}
	svc2, _ := newTestPlanService(t, bare)
	_, err = svc2.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc2.wg.Wait()
	require.Len(t, bare.calls, 1)
	assert.Empty(t, bare.calls[0].Request.EarlierWork)
}

// envValue is the value of name in NAME=value entries.
func envValue(env []string, name string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// postCode is the status of an agent-action request, for use off the test
// goroutine (no assertions inside).
func (f *researchFixture) postCode(route, identifier, token string, body any) int {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		return -1
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-actions/"+identifier+"/"+route, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec.Code
}
