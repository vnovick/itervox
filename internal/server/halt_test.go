package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
)

// haltDispatch is a DispatchClient and HaltClient that records the halts
// it was asked for.
type haltDispatch struct {
	mu    sync.Mutex
	halts [][2]string // reason, by
	err   error
	snap  StateSnapshot // what the server's snapshot shows
}

func (h *haltDispatch) Feed(int64, int) FeedPage { return FeedPage{} }
func (h *haltDispatch) PauseDispatch(context.Context, string, time.Time) (*DispatchPauseRow, error) {
	return &DispatchPauseRow{}, nil
}
func (h *haltDispatch) ResumeDispatch(context.Context) (*DispatchPauseRow, error) { return nil, nil }
func (h *haltDispatch) Halt(_ context.Context, reason, by string) (*DispatchPauseRow, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.halts = append(h.halts, [2]string{reason, by})
	if h.err != nil {
		return nil, h.err
	}
	return &DispatchPauseRow{Reason: reason, Halt: true, By: by, Stopped: []string{"ENG-1"}}, nil
}

// stopClient is a FuncClient that also stops with a reason.
type stopClient struct {
	*FuncClient
	mu      sync.Mutex
	stops   [][3]string // identifier, reason, by
	cancels []string
}

func (c *stopClient) StopIssue(identifier, reason, by string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops = append(c.stops, [3]string{identifier, reason, by})
	return nil
}

func haltTestServer(t *testing.T) (*Server, *haltDispatch, *stopClient, map[string]string, map[string]string) {
	t.Helper()
	store := apitokens.Open(filepath.Join(t.TempDir(), ".itervox", apitokens.FileName))
	secrets, ids := map[string]string{}, map[string]string{}
	for _, sc := range []apitokens.Scope{apitokens.ScopeViewer, apitokens.ScopeOperator} {
		tok, secret, err := store.Create(string(sc)+"-token", sc, nil, "test")
		require.NoError(t, err)
		secrets[string(sc)], ids[string(sc)] = secret, tok.ID
	}
	hubTok, hubSecret, err := store.CreateKind("hub-member", apitokens.ScopeOperator, apitokens.KindHub, "test")
	require.NoError(t, err)
	secrets["hub"], ids["hub"] = hubSecret, hubTok.ID
	hd := &haltDispatch{}
	sc := &stopClient{FuncClient: &FuncClient{}}
	sc.CancelIssueFn = func(id string) error {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		sc.cancels = append(sc.cancels, id)
		return nil
	}
	srv := New(Config{
		Snapshot: func() StateSnapshot {
			hd.mu.Lock()
			defer hd.mu.Unlock()
			return hd.snap
		},
		RefreshChan: make(chan struct{}, 1),
		APIToken:    scopesTestBootstrap,
		Tokens:      store,
		Metrics:     http.NotFoundHandler(),
		Dispatch:    hd,
		Client:      sc,
	})
	return srv, hd, sc, secrets, ids
}

func haltReq(t *testing.T, h http.Handler, method, path, token, body string, header map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8090"+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Host = "127.0.0.1:8090"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestHaltRouteRecordsWhoAndWhy (#375): POST /api/v1/halt is an operator
// route that halts with the body's reason and the caller as who asked —
// the token, or for the hub's own member token the person it names; a
// viewer is refused, and a reason over 500 bytes is a 400.
func TestHaltRouteRecordsWhoAndWhy(t *testing.T) {
	srv, hd, _, secrets, ids := haltTestServer(t)

	code, body := haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["operator"], `{"reason":" runaway loop "}`, nil)
	require.Equal(t, http.StatusOK, code, body)
	var resp struct {
		DispatchPaused DispatchPauseRow `json:"dispatchPaused"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.True(t, resp.DispatchPaused.Halt)
	assert.Equal(t, []string{"ENG-1"}, resp.DispatchPaused.Stopped)

	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["hub"], `{"reason":"from slack"}`,
		map[string]string{HubCallerHeader: "slack:U123"})
	require.Equal(t, http.StatusOK, code)
	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["operator"], "", map[string]string{HubCallerHeader: "mallory"})
	require.Equal(t, http.StatusOK, code, "an empty body halts with no reason")
	assert.Equal(t, [][2]string{
		{"runaway loop", "dashboard:" + ids["operator"]},
		{"from slack", "hub:slack:U123"},
		{"", "dashboard:" + ids["operator"]}, // the caller header is trusted only from the hub's token
	}, hd.halts)

	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["viewer"], `{}`, nil)
	assert.Equal(t, http.StatusForbidden, code, "a viewer cannot halt")
	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["operator"], `{"reason":"`+strings.Repeat("r", 501)+`"}`, nil)
	assert.Equal(t, http.StatusBadRequest, code)
	hd.err = ErrBusy
	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/halt", secrets["operator"], `{}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Len(t, hd.halts, 4, "neither refused request reached the daemon")
}

// TestResumeAfterHaltListsTheIssuesStillPaused (#375): ending a halt
// leaves the issues it stopped paused, and the resume answer lists those
// (sorted) — not issues paused for another reason, and nothing after a
// plain pause.
func TestResumeAfterHaltListsTheIssuesStillPaused(t *testing.T) {
	srv, hd, _, secrets, _ := haltTestServer(t)
	hd.mu.Lock()
	hd.snap = StateSnapshot{PauseReasons: map[string]string{"ENG-2": "halted", "ENG-1": "halted", "ENG-3": "user_cancelled"}}
	hd.mu.Unlock()
	code, body := haltReq(t, srv, http.MethodPost, "/api/v1/dispatch/resume", secrets["operator"], "", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"dispatchPaused":null,"haltedIssues":["ENG-1","ENG-2"]}`, body)

	hd.mu.Lock()
	hd.snap = StateSnapshot{PauseReasons: map[string]string{"ENG-3": "user_cancelled"}}
	hd.mu.Unlock()
	code, body = haltReq(t, srv, http.MethodPost, "/api/v1/dispatch/resume", secrets["operator"], "", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"dispatchPaused":null}`, body)
}

// TestCancelRouteRecordsAStopReason (#375): a cancel with a reason is a stop
// that records it and who asked; a cancel without one is the plain cancel.
func TestCancelRouteRecordsAStopReason(t *testing.T) {
	srv, _, sc, secrets, ids := haltTestServer(t)
	code, body := haltReq(t, srv, http.MethodPost, "/api/v1/issues/ENG-1/cancel", secrets["operator"], `{"reason":"wrong branch"}`, nil)
	require.Equal(t, http.StatusOK, code, body)
	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/issues/ENG-2/cancel", secrets["operator"], "", nil)
	require.Equal(t, http.StatusOK, code)
	code, _ = haltReq(t, srv, http.MethodPost, "/api/v1/issues/ENG-3/cancel", secrets["operator"], `{"reason":"`+strings.Repeat("r", 501)+`"}`, nil)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, [][3]string{{"ENG-1", "wrong branch", "dashboard:" + ids["operator"]}}, sc.stops)
	assert.Equal(t, []string{"ENG-2"}, sc.cancels)
}

// TestPauseActorsHiddenBelowOperator (#375): who halted and who stopped an
// issue reach operators and admins only, like the feed's actor; the
// snapshot shared with other callers is not changed.
func TestPauseActorsHiddenBelowOperator(t *testing.T) {
	snap := StateSnapshot{
		DispatchPaused: &DispatchPauseRow{Reason: "loop", Halt: true, By: "dashboard:tok_1"},
		PauseNotes:     map[string]PauseNoteRow{"ENG-1": {Reason: "loop", By: "dashboard:tok_1"}},
	}
	viewer := snapshotForScope(snap, apitokens.ScopeViewer)
	assert.Empty(t, viewer.DispatchPaused.By)
	assert.Equal(t, "loop", viewer.DispatchPaused.Reason)
	assert.Empty(t, viewer.PauseNotes["ENG-1"].By)
	assert.Equal(t, "loop", viewer.PauseNotes["ENG-1"].Reason)
	assert.Equal(t, "dashboard:tok_1", snap.DispatchPaused.By, "the shared snapshot is untouched")
	assert.Equal(t, "dashboard:tok_1", snap.PauseNotes["ENG-1"].By)
	op := snapshotForScope(snap, apitokens.ScopeOperator)
	assert.Equal(t, "dashboard:tok_1", op.DispatchPaused.By)
	assert.Equal(t, "dashboard:tok_1", op.PauseNotes["ENG-1"].By)
}
