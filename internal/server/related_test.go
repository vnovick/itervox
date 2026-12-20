package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
)

// fakeRelated is a RelatedClient over fixed items.
type fakeRelated struct {
	resp  RelatedResponse
	asked []string
}

func (f *fakeRelated) Related(_ context.Context, identifier string) RelatedResponse {
	f.asked = append(f.asked, identifier)
	return f.resp
}

// TestIssueRelatedRouteScopeAndShape (docs/design/manager.md §3, §10): GET
// /api/v1/issues/{identifier}/related is a viewer read declared in the route
// table; it answers the items with identifier, title, state, url, the PR,
// live, kind and reason; an empty list is [] (never null); no client is 503;
// no token is 401; it is read-only (no other method).
func TestIssueRelatedRouteScopeAndShape(t *testing.T) {
	assert.Equal(t, accessViewer, routeScopes["GET /api/v1/issues/{identifier}/related"])

	store := apitokens.Open(filepath.Join(t.TempDir(), ".itervox", apitokens.FileName))
	_, viewer, err := store.Create("viewer-token", apitokens.ScopeViewer, nil, "test")
	require.NoError(t, err)
	fr := &fakeRelated{resp: RelatedResponse{Enabled: true, Ready: true, Items: []RelatedItemView{
		{Identifier: "ENG-2", Title: "Add CSV parser", State: "Done", URL: "https://linear.app/x/ENG-2",
			PRURL: "https://github.com/o/r/pull/87", PRState: "merged", Kind: "declared", Reason: "blocks this"},
		{Identifier: "ENG-3", Title: "Paginate the orders list", State: "In Progress", Live: true,
			Kind: "files", Reason: "also edits src/export.ts"},
	}}}
	srv := New(Config{
		Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Tokens: store, Related: fr,
	})

	rec := doBody(t, srv, http.MethodGet, "/api/v1/issues/ENG-1/related", viewer, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"identifier":"ENG-1","enabled":true,"ready":true,"items":[
	  {"identifier":"ENG-2","title":"Add CSV parser","state":"Done","url":"https://linear.app/x/ENG-2",
	   "prUrl":"https://github.com/o/r/pull/87","prState":"merged","kind":"declared","reason":"blocks this"},
	  {"identifier":"ENG-3","title":"Paginate the orders list","state":"In Progress","live":true,
	   "kind":"files","reason":"also edits src/export.ts"}]}`, rec.Body.String())
	assert.Equal(t, []string{"ENG-1"}, fr.asked)

	// Off (or not built yet): an empty list, never null.
	fr.resp = RelatedResponse{}
	rec = doBody(t, srv, http.MethodGet, "/api/v1/issues/ENG-1/related", viewer, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"identifier":"ENG-1","enabled":false,"ready":false,"items":[]}`, rec.Body.String())
	var parsed RelatedResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &parsed))
	assert.NotNil(t, parsed.Items)

	// No token: refused before the client is asked.
	rec = doBody(t, srv, http.MethodGet, "/api/v1/issues/ENG-1/related", "", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Len(t, fr.asked, 2)

	// Read-only: no route takes a write.
	rec = doBody(t, srv, http.MethodPost, "/api/v1/issues/ENG-1/related", scopesTestBootstrap, "{}")
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Len(t, fr.asked, 2)

	// Not wired: 503.
	bare := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Tokens: store})
	rec = doBody(t, bare, http.MethodGet, "/api/v1/issues/ENG-1/related", viewer, "")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "not_supported")
}

// TestIssueRelatedRouteMarksAnUnreadIssue: when the tracker did not answer
// for the issue, the route serves the links known locally and says so
// ("unavailable": true), so a client can tell an incomplete list from
// "nothing related"; a complete answer leaves the field out.
func TestIssueRelatedRouteMarksAnUnreadIssue(t *testing.T) {
	fr := &fakeRelated{resp: RelatedResponse{Enabled: true, Ready: true, Unavailable: true, Items: []RelatedItemView{
		{Identifier: "ENG-1", Title: "Export orders as CSV", State: "Todo", Kind: "declared", Reason: "blocked by this"}}}}
	srv := New(Config{Snapshot: func() StateSnapshot { return StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		APIToken: scopesTestBootstrap, Related: fr})
	rec := doBody(t, srv, http.MethodGet, "/api/v1/issues/ENG-2/related", scopesTestBootstrap, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"identifier":"ENG-2","enabled":true,"ready":true,"unavailable":true,"items":[
	  {"identifier":"ENG-1","title":"Export orders as CSV","state":"Todo","kind":"declared","reason":"blocked by this"}]}`,
		rec.Body.String())

	fr.resp = RelatedResponse{Enabled: true, Ready: true}
	rec = doBody(t, srv, http.MethodGet, "/api/v1/issues/ENG-2/related", scopesTestBootstrap, "")
	assert.JSONEq(t, `{"identifier":"ENG-2","enabled":true,"ready":true,"items":[]}`, rec.Body.String())
}
