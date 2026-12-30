package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/issueplan"
)

var pngUpload = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{1}, 64)...)

func doRaw(t *testing.T, h http.Handler, method, path, token, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	req.Host = "127.0.0.1:8090"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func attachmentRig(t *testing.T) (planRig, *attachments.Store) {
	t.Helper()
	base := newPlanRig(t, false)
	store := attachments.NewStore(filepath.Join(t.TempDir(), "attachments"))
	base.srv = New(Config{
		Snapshot:     func() StateSnapshot { return StateSnapshot{} },
		RefreshChan:  make(chan struct{}, 1),
		APIToken:     scopesTestBootstrap,
		Tokens:       base.srv.tokens,
		Changes:      base.changes,
		Sessions:     base.steers,
		ChangeReview: base.cont,
		Plans:        base.plans,
		Attachments:  store,
	})
	return base, store
}

// TestAttachmentRoutes: an operator uploads a file (its type from its
// bytes), lists and reads an issue's files with safe headers, and removes
// a staged upload; a viewer can do none of it; refusals are mapped.
func TestAttachmentRoutes(t *testing.T) {
	rig, store := attachmentRig(t)
	op := rig.secrets[apitokens.ScopeOperator]
	viewer := rig.secrets[apitokens.ScopeViewer]

	rec := doRaw(t, rig.srv, http.MethodPost, "/api/v1/attachments?name=shot.png", viewer, "image/png", pngUpload)
	assert.Equal(t, http.StatusForbidden, rec.Code, "a viewer cannot upload")

	rec = doRaw(t, rig.srv, http.MethodPost, "/api/v1/attachments?name=Screen%20Shot.png", op, "application/octet-stream", pngUpload)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var shot attachments.Attachment
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &shot))
	assert.Equal(t, attachments.TypePNG, shot.Type, "the type comes from the bytes, not the declared one")
	assert.Equal(t, "Screen Shot.png", shot.Name)

	rec = doRaw(t, rig.srv, http.MethodPost, "/api/v1/attachments?name=notes.txt", op, "text/plain", []byte("<script>alert(1)</script>\nnotes\n"))
	require.Equal(t, http.StatusCreated, rec.Code)
	var notes attachments.Attachment
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &notes))

	for name, c := range map[string]struct {
		body []byte
		code int
		want string
	}{
		"binary": {[]byte{0, 1, 2, 0xff, 0}, http.StatusUnsupportedMediaType, "attachment_type"},
		"empty":  {nil, http.StatusBadRequest, "attachment_empty"},
		"big":    {bytes.Repeat([]byte("a"), attachments.MaxBytes+1), http.StatusRequestEntityTooLarge, "attachment_too_large"},
	} {
		rec = doRaw(t, rig.srv, http.MethodPost, "/api/v1/attachments?name=x", op, "", c.body)
		assert.Equal(t, c.code, rec.Code, name)
		assert.Contains(t, rec.Body.String(), c.want, name)
	}

	_, err := store.Claim("ENG-1", []string{shot.ID, notes.ID})
	require.NoError(t, err)
	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments", viewer, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code, "a file can hold anything the operator pasted")
	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments", op, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var list AttachmentsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Attachments, 2)
	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-2/attachments", op, nil)
	assert.JSONEq(t, `{"attachments":[]}`, rec.Body.String())

	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments/"+shot.ID, op, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, pngUpload, rec.Body.Bytes())
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, rec.Header().Get("Content-Security-Policy"), "sandbox")
	assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Disposition"), "inline;"))

	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments/"+notes.ID, op, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"), "HTML is served as text")
	assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;"))

	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments/0123456789abcdef", op, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = doJSON(t, rig.srv, http.MethodGet, "/api/v1/issues/ENG-1/attachments/..%2F..%2Fx", op, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	staged := doRaw(t, rig.srv, http.MethodPost, "/api/v1/attachments?name=n.txt", op, "", []byte("x"))
	require.Equal(t, http.StatusCreated, staged.Code)
	var n attachments.Attachment
	require.NoError(t, json.Unmarshal(staged.Body.Bytes(), &n))
	rec = doJSON(t, rig.srv, http.MethodDelete, "/api/v1/attachments/"+n.ID, op, nil)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	_, err = store.Staged(n.ID)
	assert.ErrorIs(t, err, attachments.ErrUnknown)
}

// TestContinuePlanRoute: the next round carries the answers, the message
// and the files to the plan service; bounds, a live run and the service's
// refusals are mapped; a viewer cannot continue.
func TestContinuePlanRoute(t *testing.T) {
	rig := newPlanRig(t, false)
	op := rig.secrets[apitokens.ScopeOperator]
	rig.plans.plans["ENG-1"] = draftPlan()
	path := "/api/v1/issues/ENG-1/plan/continue"

	rec := doJSON(t, rig.srv, http.MethodPost, path, rig.secrets[apitokens.ScopeViewer], map[string]any{})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = doJSON(t, rig.srv, http.MethodPost, path, op, map[string]any{
		"answers": map[string]string{"q1": "Neither:\nmy own way"}, "message": "  What about refunds?  ",
		"attachments": []string{"0123456789abcdef"}})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.Len(t, rig.plans.continues, 1)
	got := rig.plans.continues[0]
	assert.Equal(t, "What about refunds?", got.Message, "trimmed")
	assert.Equal(t, "Neither:\nmy own way", got.Answers["q1"])
	assert.Equal(t, []string{"0123456789abcdef"}, got.Attachments)
	var p issueplan.Plan
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Len(t, p.Rounds, 1)
	assert.Zero(t, got.Revision)
	assert.Empty(t, got.Via)

	// #409: the hub binds a Slack answer to the revision it answers.
	rec = doJSON(t, rig.srv, http.MethodPost, path, op, map[string]any{"message": "x", "revision": 2, "via": "slack"})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 2, rig.plans.continues[1].Revision)
	assert.Equal(t, issueplan.ViaSlack, rig.plans.continues[1].Via)

	for name, body := range map[string]map[string]any{
		"message":     {"message": strings.Repeat("m", issueplan.MaxNoteBytes+1)},
		"answers":     {"answers": map[string]string{"q1": strings.Repeat("a", issueplan.MaxAnswerBytes+1)}},
		"attachments": {"attachments": make([]string, issueplan.MaxAttachmentsPerRound+1)},
		"via":         {"via": issueplan.ViaTracker}, // only the daemon's own watcher says tracker
		"revision":    {"revision": -1},
	} {
		rec = doJSON(t, rig.srv, http.MethodPost, path, op, body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
		assert.Contains(t, rec.Body.String(), `"field":"`+name+`"`, name)
	}

	for err, code := range map[error]string{
		issueplan.ErrTooManyRounds:   "plan_rounds",
		issueplan.ErrNothingToRetry:  "plan_not_failed",
		issueplan.ErrNotDraft:        "plan_not_draft",
		attachments.ErrUnknown:       "attachment_unknown",
		attachments.ErrIssueFull:     "attachments_full",
		issueplan.ErrRevisionChanged: "plan_changed", // #409: a late answer to an older revision
	} {
		rig.plans.contErr = err
		rec = doJSON(t, rig.srv, http.MethodPost, path, op, map[string]any{"message": "x"})
		assert.Contains(t, rec.Body.String(), code, err.Error())
	}

	live := newPlanRig(t, true)
	live.plans.plans["ENG-1"] = draftPlan()
	rec = doJSON(t, live.srv, http.MethodPost, path, live.secrets[apitokens.ScopeOperator], map[string]any{"message": "x"})
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "run_live")

	// A first draft takes files too.
	rec = doJSON(t, rig.srv, http.MethodPost, "/api/v1/issues/ENG-1/plan", op, map[string]any{"note": "go", "attachments": []string{"0123456789abcdef"}})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"0123456789abcdef"}, rig.plans.drafts[len(rig.plans.drafts)-1].Attachments)
}
