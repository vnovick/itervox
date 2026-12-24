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

	"github.com/vnovick/itervox/internal/domain"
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

// A 404 on /parent is no parent only when the issue itself reads as this
// repository's; a gone, transferred or unreadable issue is an error.
func TestGitHubFetchIssueFamilyNoParent(t *testing.T) {
	serve := func(issue func(w http.ResponseWriter, base string)) *httptest.Server {
		return familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
			switch r.URL.Path {
			case "/repos/o/r/issues/3/parent":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No parent issue found"}`))
			case "/repos/o/r/issues/3":
				issue(w, base)
			default:
				return false
			}
			return true
		})
	}
	fam, err := familyClient(serve(func(w http.ResponseWriter, base string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 3, "title": "t", "state": "open", "repository_url": base + "/repos/o/r"})
	})).FetchIssueFamily(context.Background(), "#3")
	require.NoError(t, err)
	assert.Nil(t, fam.Parent)

	_, err = familyClient(serve(func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusNotFound) })).
		FetchIssueFamily(context.Background(), "#3")
	assert.Error(t, err, "the issue itself is gone or out of reach: not no parent")

	_, err = familyClient(serve(func(w http.ResponseWriter, base string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 9, "title": "t", "state": "open", "repository_url": base + "/repos/x/y"})
	})).FetchIssueFamily(context.Background(), "#3")
	assert.Error(t, err, "transferred: not no parent")
}

// The bound holds on every page, not only at page starts.
func TestGitHubFetchIssueFamilyBoundMidPage(t *testing.T) {
	srv := familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
		if r.URL.Path == "/repos/o/r/issues/3/parent" {
			_ = json.NewEncoder(w).Encode(familyIssue(base, "o/r", 1))
			return true
		}
		n := 100
		if r.URL.Query().Get("page") == "3" {
			n = 60
		}
		items := []any{}
		for i := 0; i < n; i++ {
			items = append(items, familyIssue(base, "o/r", 1000+i))
		}
		_ = json.NewEncoder(w).Encode(items)
		return true
	})
	_, err := familyClient(srv).FetchIssueFamily(context.Background(), "#3")
	assert.Error(t, err, "260 sub-issues is over the 250 bound")
}

// TestGitHubFetchIssueBlockers (#398): the issue's Blocked-by references
// read now, each blocker's state read from its own issue, another
// repository's reference returned as cross-repo with no state.
func TestGitHubFetchIssueBlockers(t *testing.T) {
	issue := func(base string, n int, body string, labels ...string) map[string]any {
		ls := []any{}
		for _, l := range labels {
			ls = append(ls, map[string]any{"name": l})
		}
		return map[string]any{"number": n, "title": "t", "state": "open", "body": body, "labels": ls,
			"repository_url": base + "/repos/o/r", "html_url": fmt.Sprintf("https://github.com/o/r/issues/%d", n)}
	}
	srv := familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
		switch r.URL.Path {
		case "/repos/o/r/issues/3":
			_ = json.NewEncoder(w).Encode(issue(base, 3, "Blocked by #2, x/y#4"))
		case "/repos/o/r/issues/2":
			_ = json.NewEncoder(w).Encode(issue(base, 2, "", "todo"))
		default:
			return false
		}
		return true
	})
	refs, err := familyClient(srv).FetchIssueBlockers(context.Background(), "#3")
	require.NoError(t, err)
	require.Len(t, refs, 2)
	assert.Equal(t, "#2", *refs[0].Identifier)
	require.NotNil(t, refs[0].State)
	assert.Equal(t, "todo", *refs[0].State)
	assert.Equal(t, "x/y#4", *refs[1].Identifier)
	assert.Equal(t, domain.BlockerOriginCrossRepo, refs[1].Origin)
	assert.Nil(t, refs[1].State)

	// A blocker that cannot be read is an error, never a shorter list.
	srv = familyServer(t, func(w http.ResponseWriter, r *http.Request, base string) bool {
		switch r.URL.Path {
		case "/repos/o/r/issues/3":
			_ = json.NewEncoder(w).Encode(issue(base, 3, "Blocked by #2"))
		case "/repos/o/r/issues/2":
			w.WriteHeader(http.StatusNotFound)
		default:
			return false
		}
		return true
	})
	_, err = familyClient(srv).FetchIssueBlockers(context.Background(), "#3")
	assert.Error(t, err)
	_, err = familyClient(srv).FetchIssueBlockers(context.Background(), "ENG-3")
	assert.Error(t, err)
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
