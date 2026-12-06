//go:build unix

package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestKnowledgeRefreshCommandAsksTheDaemon: refresh posts to the daemon's
// refresh route with the slug.
func TestKnowledgeRefreshCommandAsksTheDaemon(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		writeJSONBody(w, map[string]string{"slug": "checkout"})
	})
	code, out, errOut := runKnowledgeCmd(t, "refresh", "checkout", "--url", d.srv.URL)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Asked the daemon to refresh checkout")
	calls := d.recorded()
	require.Len(t, calls, 1)
	assert.Equal(t, http.MethodPost, calls[0].method)
	assert.Equal(t, "/api/v1/knowledge/refresh", calls[0].path)
	assert.JSONEq(t, `{"slug":"checkout"}`, calls[0].body)
}
