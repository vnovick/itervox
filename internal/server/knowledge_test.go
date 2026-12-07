package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
)

// fakeKnowledge is a KnowledgeClient over real knowledge files.
type fakeKnowledge struct {
	store       knowledge.Store
	refreshed   []string
	busy        bool
	unavailable bool
}

func (f *fakeKnowledge) Knowledge() KnowledgeResponse {
	return KnowledgeResponse{Enabled: true, Supported: true, Projects: f.store.List()}
}
func (f *fakeKnowledge) ApproveKnowledge(slug string) (knowledge.Proposal, error) {
	return f.store.Approve(slug)
}
func (f *fakeKnowledge) RejectKnowledge(slug string) (knowledge.Proposal, error) {
	return f.store.Reject(slug)
}
func (f *fakeKnowledge) RefreshKnowledge(slug string) error {
	if f.busy {
		return ErrBusy
	}
	if f.unavailable {
		return knowledge.ErrRefreshUnavailable
	}
	if slug != "" && !knowledge.ValidSlug(slug) {
		return knowledge.ErrBadSlug
	}
	f.refreshed = append(f.refreshed, slug)
	return nil
}

// TestKnowledgeEndpointsScopesAndApproval (project brief): the list is a
// viewer read carrying the proposal; refresh, approve and reject need
// operator; approve writes the brief, a second approve is 404 no_proposal,
// a bad slug is 400 and a full event channel 503.
func TestKnowledgeEndpointsScopesAndApproval(t *testing.T) {
	tokens := apitokens.Open(filepath.Join(t.TempDir(), ".itervox", apitokens.FileName))
	secrets := map[apitokens.Scope]string{}
	for _, sc := range apitokens.Scopes {
		_, secret, err := tokens.Create(string(sc)+"-token", sc, nil, "test")
		require.NoError(t, err)
		secrets[sc] = secret
	}
	store := knowledge.Store{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}
	_, err := store.Refresh(knowledge.RefreshInput{Now: time.Now(), Context: domain.ProjectContext{Slug: "checkout", Name: "Checkout",
		Project: domain.KnowledgeDoc{ID: "p1", Kind: domain.KnowledgeSourceProject, Body: "Why checkout.", UpdatedAt: time.Now()}}})
	require.NoError(t, err)
	fk := &fakeKnowledge{store: store}
	srv := New(Config{
		Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Tokens: tokens, Knowledge: fk,
	})
	viewer, operator := secrets[apitokens.ScopeViewer], secrets[apitokens.ScopeOperator]

	rec := doBody(t, srv, http.MethodGet, "/api/v1/knowledge", viewer, "")
	require.Equal(t, http.StatusOK, rec.Code)
	var list KnowledgeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Projects, 1)
	require.NotNil(t, list.Projects[0].Proposal)
	assert.Contains(t, list.Projects[0].Proposal.Brief, "Why checkout.")

	for _, path := range []string{"/api/v1/knowledge/checkout/approve", "/api/v1/knowledge/checkout/reject", "/api/v1/knowledge/refresh"} {
		rec = doBody(t, srv, http.MethodPost, path, viewer, "{}")
		assert.Equal(t, http.StatusForbidden, rec.Code, path)
	}
	brief, _ := store.Brief("checkout")
	assert.Empty(t, brief, "a viewer approved nothing")

	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/checkout/approve", operator, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"slug":"checkout","decision":"approved","draftedBy":"template","briefPath":".itervox/knowledge/checkout.md"}`, rec.Body.String())
	brief, _ = store.Brief("checkout")
	assert.Contains(t, brief, "Why checkout.")
	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/checkout/approve", operator, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "no_proposal")
	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/..bad/reject", operator, "")
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/refresh", operator, `{"slug":"checkout"}`)
	assert.Equal(t, http.StatusAccepted, rec.Code)
	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/refresh", operator, "")
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Equal(t, []string{"checkout", ""}, fk.refreshed)
	fk.busy = true
	rec = doBody(t, srv, http.MethodPost, "/api/v1/knowledge/refresh", operator, "{}")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// TestKnowledgeRefreshRefusedWhenUnavailable: a refresh the daemon cannot
// serve (briefs off, or a tracker without project context) is a 409, not a
// 202 for a request that never runs.
func TestKnowledgeRefreshRefusedWhenUnavailable(t *testing.T) {
	fk := &fakeKnowledge{store: knowledge.Store{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, unavailable: true}
	srv := New(Config{
		Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Knowledge: fk,
	})
	rec := doBody(t, srv, http.MethodPost, "/api/v1/knowledge/refresh", scopesTestBootstrap, `{"slug":"checkout"}`)
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "knowledge_unavailable")
	assert.Empty(t, fk.refreshed)
}
