package store_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	ghclient "github.com/vnovick/itervox/internal/tracker/github"
	"github.com/vnovick/itervox/internal/tracker/linear"
	"github.com/vnovick/itervox/internal/tracker/store"
)

// TestStoreForwardsProjectContextReader (project brief): the store over the
// Linear client answers the tracker.ProjectContextReader assertion and
// forwards the read to the tracker (project knowledge is not stored); over
// GitHub, which does not read project context, the assertion fails exactly
// as it does on the adapter.
func TestStoreForwardsProjectContextReader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"projects": map[string]any{"nodes": []any{
			map[string]any{"id": "p1", "name": "Checkout", "slugId": "checkout", "description": "Why we build it."},
		}}}})
	}))
	defer srv.Close()
	up := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL, ProjectSlug: "checkout", ActiveStates: []string{"Todo"}})
	tr, _, err := store.Wrap(up, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	r, ok := tr.(tracker.ProjectContextReader)
	require.True(t, ok, "the Linear store forwards project context")
	pc, err := r.FetchProjectContext(t.Context(), "checkout")
	require.NoError(t, err)
	assert.Equal(t, "Why we build it.", pc.Project.Body)

	gh := ghclient.NewClient(ghclient.ClientConfig{APIKey: "ghp_test", ProjectSlug: "owner/repo", Endpoint: srv.URL,
		ActiveStates: []string{"todo"}, TerminalStates: []string{"done"}})
	_, ghOK := any(gh).(tracker.ProjectContextReader)
	ghStore, _, err := store.Wrap(gh, storeConfig(t, t.TempDir()))
	require.NoError(t, err)
	_, storeOK := ghStore.(tracker.ProjectContextReader)
	assert.False(t, ghOK)
	assert.Equal(t, ghOK, storeOK, "the GitHub store answers like the adapter")
}
