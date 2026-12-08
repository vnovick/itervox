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

// TestKnowledgeRefreshCommandFailsWhenRefused: a daemon that refuses the
// refresh (briefs off, tracker without project context) makes the command
// fail instead of reporting that it asked.
func TestKnowledgeRefreshCommandFailsWhenRefused(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		writeJSONBody(w, map[string]any{"error": map[string]string{"code": "knowledge_unavailable",
			"message": "project briefs are off (knowledge.enabled) or the tracker cannot read project context"}})
	})
	code, out, errOut := runKnowledgeCmd(t, "refresh", "checkout", "--url", d.srv.URL)
	assert.Equal(t, 1, code)
	assert.NotContains(t, out, "Asked the daemon")
	assert.Contains(t, errOut, "project briefs are off")
}
