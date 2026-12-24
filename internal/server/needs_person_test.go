package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
)

// needsPersonClient is an orchestrator client that dismisses needs-person
// items from a fixed set.
type needsPersonClient struct {
	OrchestratorClient
	items     map[string]string // key → identifier
	busy      bool
	dismissed [][2]string
	answered  [][3]string
}

func (c *needsPersonClient) DismissNeedsPerson(identifier, key string) error {
	if c.busy {
		return ErrBusy
	}
	if c.items[key] != identifier {
		return ErrNeedsPersonNotFound
	}
	c.dismissed = append(c.dismissed, [2]string{identifier, key})
	delete(c.items, key)
	return nil
}

// TestDismissNeedsPersonRouteIsOperator (#389): POST
// /api/v1/issues/{identifier}/needs-person/{key}/dismiss is an operator
// route: a viewer is refused, an operator clears the item (202), an
// unknown item is 404, a full event queue 503, and a daemon without
// needs-person items answers 501.
func (c *needsPersonClient) AnswerNeedsPerson(identifier, key, answer string) error {
	if c.busy {
		return ErrBusy
	}
	if len(answer) > 8000 {
		return ErrNeedsPersonAnswer
	}
	if key == "pending" {
		return ErrNeedsPersonAnswerPending
	}
	if c.items[key] != identifier {
		return ErrNeedsPersonNotFound
	}
	c.answered = append(c.answered, [3]string{identifier, key, answer})
	delete(c.items, key)
	return nil
}

// TestAnswerNeedsPersonRoute (#387): POST
// /api/v1/issues/{identifier}/needs-person/{key}/answer is an operator
// route: a viewer is refused; an operator's answer reaches the
// orchestrator (202) and the item is gone; an empty message or a refused
// answer is 400, an unknown or answered item 404, a full event queue 503,
// and a daemon without needs-person items answers 501.
func TestAnswerNeedsPersonRoute(t *testing.T) {
	assert.Equal(t, accessOperator, routeScopes["POST /api/v1/issues/{identifier}/needs-person/{key}/answer"])

	store := apitokens.Open(filepath.Join(t.TempDir(), ".itervox", apitokens.FileName))
	_, viewer, err := store.Create("viewer-token", apitokens.ScopeViewer, nil, "test")
	require.NoError(t, err)
	_, operator, err := store.Create("operator-token", apitokens.ScopeOperator, nil, "test")
	require.NoError(t, err)
	client := &needsPersonClient{OrchestratorClient: &FuncClient{}, items: map[string]string{"k1": "ENG-1", "k2": "ENG-1"}}
	srv := New(Config{
		Snapshot:    func() StateSnapshot { return StateSnapshot{} },
		RefreshChan: make(chan struct{}, 1),
		Client:      client,
		APIToken:    scopesTestBootstrap,
		Tokens:      store,
	})
	path := "/api/v1/issues/ENG-1/needs-person/k1/answer"
	answer := map[string]string{"message": "Keep the old default."}

	assert.Equal(t, http.StatusForbidden, doJSON(t, srv, http.MethodPost, path, viewer, answer).Code, "a viewer may not answer")
	assert.Empty(t, client.answered)
	assert.Equal(t, http.StatusBadRequest, doJSON(t, srv, http.MethodPost, path, operator, map[string]string{"message": "  "}).Code,
		"an empty answer")
	assert.Equal(t, http.StatusBadRequest, doJSON(t, srv, http.MethodPost, path, operator,
		map[string]string{"message": strings.Repeat("x", 8001)}).Code, "a refused answer")

	rec := doJSON(t, srv, http.MethodPost, path, operator, answer)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, [][3]string{{"ENG-1", "k1", "Keep the old default."}}, client.answered)
	assert.Equal(t, http.StatusNotFound, doJSON(t, srv, http.MethodPost, path, operator, answer).Code, "already answered")
	assert.Equal(t, http.StatusNotFound, doJSON(t, srv, http.MethodPost, "/api/v1/issues/ENG-2/needs-person/k2/answer", operator, answer).Code,
		"another issue's key")
	rec = doJSON(t, srv, http.MethodPost, "/api/v1/issues/ENG-1/needs-person/pending/answer", operator, answer)
	assert.Equal(t, http.StatusConflict, rec.Code, "an answer still being posted")
	assert.Contains(t, rec.Body.String(), "answer_pending")
	client.busy = true
	assert.Equal(t, http.StatusServiceUnavailable, doJSON(t, srv, http.MethodPost, "/api/v1/issues/ENG-1/needs-person/k2/answer", operator, answer).Code)

	plain := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Tokens: store})
	assert.Equal(t, http.StatusNotImplemented, doJSON(t, plain, http.MethodPost, path, operator, answer).Code)
}

// TestBuildNeedsYouLaneNamesTheRunAndKind (#387): a needs-person item a
// run's output raised shows the run (sessionId), its own kind and its text.
func TestBuildNeedsYouLaneNamesTheRunAndKind(t *testing.T) {
	people := []NeedsPersonRow{{Key: "k9", Identifier: "ENG-3", Kind: "product", Text: "Keep the old default or change it?",
		RunID: "run-42", RaisedAt: time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC), Source: "run_output"}}
	lane := BuildNeedsYouLane(nil, people, nil, "web-app")
	require.Len(t, lane, 1)
	assert.Equal(t, NeedsYouRow{Kind: NeedsYouNeedsPerson, Identifier: "ENG-3", Project: "web-app", SessionID: "run-42",
		Summary: "Keep the old default or change it?", WaitingSince: "2026-10-22T09:00:00Z", Key: "k9", PersonKind: "product"}, lane[0])

	// A failed answer shows its error and the kept answer, to send again.
	people[0].Answer, people[0].AnswerError = "Keep it.", "the answer was not posted on the issue: down"
	lane = BuildNeedsYouLane(nil, people, nil, "web-app")
	assert.Equal(t, "Keep it.", lane[0].Answer)
	assert.Equal(t, "the answer was not posted on the issue: down", lane[0].AnswerError)
	people[0].AnswerPending = true
	assert.True(t, BuildNeedsYouLane(nil, people, nil, "web-app")[0].AnswerPending)

	// The kept answer is an operator's unsent text: withheld below operator
	// and from the summary; the error stays.
	snap := StateSnapshot{NeedsPerson: people, NeedsYou: lane}
	viewer := snapshotForScope(snap, apitokens.ScopeViewer)
	assert.Empty(t, viewer.NeedsPerson[0].Answer)
	assert.Empty(t, viewer.NeedsYou[0].Answer)
	assert.Equal(t, lane[0].AnswerError, viewer.NeedsYou[0].AnswerError)
	assert.Equal(t, "Keep it.", snap.NeedsYou[0].Answer, "the shared snapshot is not changed")
	op := snapshotForScope(snap, apitokens.ScopeOperator)
	assert.Equal(t, "Keep it.", op.NeedsYou[0].Answer)
	assert.Equal(t, "Keep it.", op.NeedsPerson[0].Answer)
	assert.Empty(t, buildSummary(snap, "test").NeedsYou[0].Answer)
}

func TestDismissNeedsPersonRouteIsOperator(t *testing.T) {
	assert.Equal(t, accessOperator, routeScopes["POST /api/v1/issues/{identifier}/needs-person/{key}/dismiss"])

	store := apitokens.Open(filepath.Join(t.TempDir(), ".itervox", apitokens.FileName))
	_, viewer, err := store.Create("viewer-token", apitokens.ScopeViewer, nil, "test")
	require.NoError(t, err)
	_, operator, err := store.Create("operator-token", apitokens.ScopeOperator, nil, "test")
	require.NoError(t, err)
	client := &needsPersonClient{OrchestratorClient: &FuncClient{}, items: map[string]string{"k1": "ENG-1", "k2": "ENG-1"}}
	srv := New(Config{
		Snapshot:    func() StateSnapshot { return StateSnapshot{} },
		RefreshChan: make(chan struct{}, 1),
		Client:      client,
		APIToken:    scopesTestBootstrap,
		Tokens:      store,
	})
	path := "/api/v1/issues/ENG-1/needs-person/k1/dismiss"

	rec := doReq(t, srv, http.MethodPost, path, viewer)
	assert.Equal(t, http.StatusForbidden, rec.Code, "a viewer may not dismiss")
	assert.Empty(t, client.dismissed)

	rec = doReq(t, srv, http.MethodPost, path, operator)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, [][2]string{{"ENG-1", "k1"}}, client.dismissed)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, map[string]any{"ok": true, "identifier": "ENG-1", "key": "k1"}, body)

	assert.Equal(t, http.StatusNotFound, doReq(t, srv, http.MethodPost, path, operator).Code, "already dismissed")
	assert.Equal(t, http.StatusNotFound, doReq(t, srv, http.MethodPost, "/api/v1/issues/ENG-2/needs-person/k2/dismiss", operator).Code,
		"another issue's key")
	client.busy = true
	rec = doReq(t, srv, http.MethodPost, "/api/v1/issues/ENG-1/needs-person/k2/dismiss", operator)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))

	plain := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Tokens: store})
	assert.Equal(t, http.StatusNotImplemented, doReq(t, plain, http.MethodPost, path, operator).Code)
}

// TestBuildNeedsYouLaneCarriesNeedsPerson (#389): a needs-person item is a
// needs-person row of the Needs you lane, in age order with the questions,
// with its key and the daemon's sentence as its summary.
func TestBuildNeedsYouLaneCarriesNeedsPerson(t *testing.T) {
	raised := time.Date(2026, 10, 22, 9, 30, 0, 0, time.UTC)
	input := []InputRequiredRow{{Identifier: "ENG-2", State: "input_required", QueuedAt: "2026-10-22T10:00:00Z", Context: "Which DB?"}}
	people := []NeedsPersonRow{{Key: "abc123", Identifier: "ENG-1", Kind: "ci", PRURL: "https://github.com/acme/app/pull/42",
		Text: "PR https://github.com/acme/app/pull/42 reached its round cap for ci at h3: a person needs to look.", RaisedAt: raised,
		Source: "pr_lane_cap"}}
	lane := BuildNeedsYouLane(input, people, map[string]string{"ENG-1": "Fix the flaky test"}, "web-app")
	require.Len(t, lane, 2)
	assert.Equal(t, NeedsYouRow{Kind: NeedsYouNeedsPerson, Identifier: "ENG-1", Title: "Fix the flaky test", Project: "web-app",
		Summary:      "PR https://github.com/acme/app/pull/42 reached its round cap for ci at h3: a person needs to look.",
		WaitingSince: "2026-10-22T09:30:00Z", Key: "abc123", PersonKind: "ci"}, lane[0], "oldest first")
	assert.Equal(t, NeedsYouQuestion, lane[1].Kind)
	assert.Empty(t, lane[1].Key)

	assert.Equal(t, BuildNeedsYou(input, nil, "web-app"), BuildNeedsYouLane(input, nil, nil, "web-app"),
		"without needs-person items the lane is what it was")

	sum := buildSummary(StateSnapshot{NeedsPerson: people, NeedsYou: lane}, "test")
	assert.Equal(t, 1, sum.Counts.NeedsPerson)
	require.Len(t, sum.NeedsYou, 2)
	assert.Equal(t, NeedsYouNeedsPerson, sum.NeedsYou[0].Kind)
}
