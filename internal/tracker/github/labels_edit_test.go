package github_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	ghclient "github.com/vnovick/itervox/internal/tracker/github"
)

// labelEditServer serves repository labels (repoLabels exist) and records
// every request as "METHOD path body".
type labelEditServer struct {
	mu         sync.Mutex
	repoLabels []string
	onIssue    map[string]bool
	calls      []string
}

func (s *labelEditServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, strings.TrimSpace(r.Method+" "+r.URL.EscapedPath()+" "+string(body)))
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/owner/repo/labels/"):
			name := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/labels/")
			for _, l := range s.repoLabels {
				if strings.EqualFold(l, name) {
					_ = json.NewEncoder(w).Encode(map[string]any{"name": l})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/7/labels":
			var in map[string][]string
			require.NoError(t, json.Unmarshal(body, &in))
			for _, l := range in["labels"] {
				s.onIssue[strings.ToLower(l)] = true
			}
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/owner/repo/issues/7/labels/"):
			name := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/issues/7/labels/"))
			if !s.onIssue[name] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(s.onIssue, name)
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
}

func (s *labelEditServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// TestGitHubEditIssueLabels (#368): GitHub's label names — each added name
// is looked up on the repository, the adds go in one POST before the
// removes, and each removed name is one DELETE.
func TestGitHubEditIssueLabels(t *testing.T) {
	s := &labelEditServer{repoLabels: []string{"itervox-compatible", "itervox-built"}, onIssue: map[string]bool{"itervox-compatible": true}}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	client := ghclient.NewClient(defaultConfig(srv.URL))

	require.NoError(t, client.EditIssueLabels(t.Context(), "7", []string{"itervox-built"}, []string{"itervox-compatible"}))
	assert.Equal(t, []string{
		"GET /repos/owner/repo/labels/itervox-built",
		`POST /repos/owner/repo/issues/7/labels {"labels":["itervox-built"]}`,
		"DELETE /repos/owner/repo/issues/7/labels/itervox-compatible",
	}, s.requests())
	assert.Equal(t, map[string]bool{"itervox-built": true}, s.onIssue)

	// Again: the DELETE's 404 (label already gone) is not an error.
	require.NoError(t, client.EditIssueLabels(t.Context(), "7", []string{"itervox-built"}, []string{"itervox-compatible"}))
}

// TestGitHubEditIssueLabelsMissingLabel: GitHub would create an unknown
// label on add, so a missing one fails before any write.
func TestGitHubEditIssueLabelsMissingLabel(t *testing.T) {
	s := &labelEditServer{repoLabels: []string{"itervox-compatible"}, onIssue: map[string]bool{"itervox-compatible": true}}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	client := ghclient.NewClient(defaultConfig(srv.URL))

	err := client.EditIssueLabels(t.Context(), "7", []string{"itervox-built"}, []string{"itervox-compatible"})
	var nf *tracker.LabelNotFoundError
	require.True(t, errors.As(err, &nf), "got %v", err)
	assert.Equal(t, []string{"GET /repos/owner/repo/labels/itervox-built"}, s.requests(), "nothing is written")
	assert.True(t, s.onIssue["itervox-compatible"])
}

// TestGitHubEditIssueLabelsEscapesNames: a label name with a space or a
// slash is path-escaped.
func TestGitHubEditIssueLabelsEscapesNames(t *testing.T) {
	s := &labelEditServer{onIssue: map[string]bool{"agent built/v2": true}}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	client := ghclient.NewClient(defaultConfig(srv.URL))
	require.NoError(t, client.EditIssueLabels(t.Context(), "7", nil, []string{"agent built/v2"}))
	assert.Equal(t, []string{"DELETE /repos/owner/repo/issues/7/labels/agent%20built%2Fv2"}, s.requests())
}
