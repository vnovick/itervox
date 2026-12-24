package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ghclient "github.com/vnovick/itervox/internal/tracker/github"
)

func familyServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, base string) bool) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !handle(w, r, srv.URL) {
			t.Errorf("unexpected %s", r.URL.String())
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func familyClient(srv *httptest.Server) *ghclient.Client {
	return ghclient.NewClient(ghclient.ClientConfig{APIKey: "k", ProjectSlug: "o/r", Endpoint: srv.URL,
		ActiveStates: []string{"todo"}, TerminalStates: []string{"closed"}})
}

func familyIssue(base, repo string, n int) map[string]any {
	return map[string]any{"number": n, "url": fmt.Sprintf("%s/repos/%s/issues/%d", base, repo, n),
		"repository_url": base + "/repos/" + repo}
}

// TestGitHubFetchIssueFamily (#398): the parent through /parent, then its
// sub-issues page by page; another repository's issue is owner/repo#N.
func TestGitHubFetchIssueFamily(t *testing.T) {
	srv := familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
		switch r.URL.Path {
		case "/repos/o/r/issues/3/parent":
			_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
		case "/repos/o/r/issues/1/sub_issues":
			if r.URL.Query().Get("page") == "1" {
				items := []any{}
				for i := 0; i < 100; i++ {
					items = append(items, familyIssue(base, "o/r", 100+i))
				}
				_ = json.NewEncoder(w).Encode(items)
			} else {
				_ = json.NewEncoder(w).Encode([]any{familyIssue(base, "o/r", 3), familyIssue(base, "x/y", 4)})
			}
		default:
			return false
		}
		return true
	})
	fam, err := familyClient(srv).FetchIssueFamily(context.Background(), "#3")
	require.NoError(t, err)
	require.NotNil(t, fam.Parent)
	assert.Equal(t, "#1", fam.Parent.Identifier)
	require.Len(t, fam.Children, 102)
	assert.Equal(t, "#3", fam.Children[100].Identifier)
	assert.Equal(t, "x/y#4", fam.Children[101].Identifier)
}

// A 404 on /parent is no parent.
func TestGitHubFetchIssueFamilyNoParent(t *testing.T) {
	srv := familyServer(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != "/repos/o/r/issues/3/parent" {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No parent issue found"}`))
		return true
	})
	fam, err := familyClient(srv).FetchIssueFamily(context.Background(), "#3")
	require.NoError(t, err)
	assert.Nil(t, fam.Parent)
}

func TestGitHubFetchIssueFamilyFailsClosed(t *testing.T) {
	full := func(base string) []any {
		items := []any{}
		for i := 0; i < 100; i++ {
			items = append(items, familyIssue(base, "o/r", 100+i))
		}
		return items
	}
	cases := map[string]func(w http.ResponseWriter, r *http.Request, base string) bool{
		"parent read fails": func(w http.ResponseWriter, r *http.Request, _ string) bool {
			w.WriteHeader(http.StatusBadGateway)
			return true
		},
		"sub-issues read fails": func(w http.ResponseWriter, r *http.Request, base string) bool {
			if r.URL.Path == "/repos/o/r/issues/3/parent" {
				_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
				return true
			}
			w.WriteHeader(http.StatusInternalServerError)
			return true
		},
		"too many sub-issues": func(w http.ResponseWriter, r *http.Request, base string) bool {
			if r.URL.Path == "/repos/o/r/issues/3/parent" {
				_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
				return true
			}
			_ = json.NewEncoder(w).Encode(full(base))
			return true
		},
		"parent outside the API": func(w http.ResponseWriter, r *http.Request, base string) bool {
			if r.URL.Path == "/repos/o/r/issues/3/parent" {
				_ = json.NewEncoder(w).Encode(familyIssue(base+"/elsewhere", "o/r", 1))
				return true
			}
			_ = json.NewEncoder(w).Encode([]any{})
			return true
		},
		"sub-issue without number": func(w http.ResponseWriter, r *http.Request, base string) bool {
			if r.URL.Path == "/repos/o/r/issues/3/parent" {
				_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
				return true
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"title": "x"}})
			return true
		},
	}
	// The cap is read pages, not a loop until GitHub stops answering.
	pages := 0
	_, err := familyClient(familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
		if r.URL.Path == "/repos/o/r/issues/3/parent" {
			_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
			return true
		}
		pages++
		_ = json.NewEncoder(w).Encode(full(base))
		return true
	})).FetchIssueFamily(context.Background(), "#3")
	assert.Error(t, err)
	assert.Equal(t, 3, pages, "at most tracker.FamilyMaxChildren (250) sub-issues are read")

	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := familyClient(familyServer(t, h)).FetchIssueFamily(context.Background(), "#3")
			assert.Error(t, err)
		})
	}
	_, err = familyClient(familyServer(t, func(http.ResponseWriter, *http.Request, string) bool { return false })).
		FetchIssueFamily(context.Background(), "ENG-3")
	assert.Error(t, err, "not an issue number")
}
