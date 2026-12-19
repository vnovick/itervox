package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/config"
)

// suggestClient records SuggestInput calls.
type suggestClient struct {
	FuncClient
	got []InputSuggestionRequest
	err error
}

func (c *suggestClient) SuggestInput(identifier string, s InputSuggestionRequest) error {
	if c.err != nil {
		return c.err
	}
	s.Text = identifier + ":" + s.Text
	c.got = append(c.got, s)
	return nil
}

func postSuggest(t *testing.T, srv *Server, identifier, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-actions/"+identifier+"/suggest-input", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

// TestAgentSuggestInputNeedsTheAction: the route takes a draft only from a
// run whose grant lists suggest_input, hands it over with the drafting
// run's profile and session, and answers nothing itself.
func TestAgentSuggestInputNeedsTheAction(t *testing.T) {
	store := agentactions.NewStore()
	ok, err := store.IssueWithScope("ENG-1", "run-m", []string{config.AgentActionSuggestInput}, agentactions.Scope{Profile: "manager"}, time.Minute)
	require.NoError(t, err)
	provideOnly, err := store.Issue("ENG-1", "run-w", []string{config.AgentActionProvideInput}, "", time.Minute)
	require.NoError(t, err)
	c := &suggestClient{}
	var answered bool
	c.ProvideInputFn = func(string, string) error { answered = true; return nil }
	srv := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		Client: c, ActionTokenStore: store, APIToken: "admin-token", AllowedHosts: []string{"example.com"}})

	w := postSuggest(t, srv, "ENG-1", ok, `{"text":"Round half-up.","sources":["DEMO-9"]}`)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Len(t, c.got, 1)
	assert.Equal(t, "ENG-1:Round half-up.", c.got[0].Text)
	assert.Equal(t, []string{"DEMO-9"}, c.got[0].Sources)
	assert.Equal(t, "manager", c.got[0].Profile)
	assert.Equal(t, "run-m", c.got[0].RunSessionID)
	assert.False(t, answered, "a draft never answers the question")

	w = postSuggest(t, srv, "ENG-1", provideOnly, `{"text":"x"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, "provide_input does not grant suggest_input")
	w = postSuggest(t, srv, "ENG-2", ok, `{"text":"x"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, "the grant is for its own issue only")
	w = postSuggest(t, srv, "ENG-1", "", `{"text":"x"}`)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	w = postSuggest(t, srv, "ENG-1", "admin-token", `{"text":"x"}`)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "the dashboard token is not an action grant")
	assert.Len(t, c.got, 1)
}

// TestAgentSuggestInputValidation: an empty draft is a 400 before the
// daemon sees it, the daemon's refusal is a 400 with its reason, a busy
// daemon is a 503, and a question that already has a draft is a 409.
func TestAgentSuggestInputValidation(t *testing.T) {
	store := agentactions.NewStore()
	token, err := store.Issue("ENG-1", "run-m", []string{config.AgentActionSuggestInput}, "", time.Minute)
	require.NoError(t, err)
	c := &suggestClient{}
	srv := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		Client: c, ActionTokenStore: store, APIToken: "admin-token", AllowedHosts: []string{"example.com"}})

	w := postSuggest(t, srv, "ENG-1", token, `{"text":"   "}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = postSuggest(t, srv, "ENG-1", token, `not json`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	c.err = fmt.Errorf("%w: the text is longer than 3000 characters", ErrSuggestionInvalid)
	w = postSuggest(t, srv, "ENG-1", token, `{"text":"long"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "longer than 3000 characters")

	c.err = ErrBusy
	w = postSuggest(t, srv, "ENG-1", token, `{"text":"x"}`)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)

	c.err = ErrSuggestionExists
	w = postSuggest(t, srv, "ENG-1", token, `{"text":"x"}`)
	assert.Equal(t, http.StatusConflict, w.Code, "a second draft is refused, not accepted")
	assert.Contains(t, w.Body.String(), "already_drafted")
	assert.Empty(t, c.got)
}

// TestNeedsYouCarriesTheDraft: a question's draft rides on its "Needs you"
// row; an approval's row never carries one.
func TestNeedsYouCarriesTheDraft(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	draft := &InputSuggestionView{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager"}
	rows := []InputRequiredRow{
		{Identifier: "ENG-1", State: "input_required", Context: "Round?", QueuedAt: at, Suggestion: draft},
		{Identifier: "ENG-2", State: "input_required", Context: "approve?", QueuedAt: at, GuardrailApproval: true, Suggestion: draft},
	}
	lane := BuildNeedsYou(rows, nil, "demo")
	require.Len(t, lane, 2)
	byID := map[string]NeedsYouRow{lane[0].Identifier: lane[0], lane[1].Identifier: lane[1]}
	require.NotNil(t, byID["ENG-1"].Suggestion)
	assert.Equal(t, "Round half-up.", byID["ENG-1"].Suggestion.Text)
	assert.Nil(t, byID["ENG-2"].Suggestion)
	byID["ENG-1"].Suggestion.Sources[0] = "changed"
	assert.Equal(t, "DEMO-9", draft.Sources[0], "the lane owns its copy")
	raw, err := json.Marshal(byID["ENG-1"])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"suggestion":{"text":"Round half-up."`)
}
