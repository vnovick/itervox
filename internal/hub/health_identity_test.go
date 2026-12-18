package hub

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The public health answer repeats hub.lock's pid and start time, so a client
// that read the lock can tell this hub from another process now answering at
// the lock's address (a hub killed before it emptied the lock) before it
// sends a token.
func TestHubHealthEchoesTheLocksPIDAndStartTime(t *testing.T) {
	h, err := newHub(Config{StateDir: filepath.Join(t.TempDir(), "hub"), RegistryDir: t.TempDir()})
	require.NoError(t, err)
	h.self = LockInfo{PID: 4242, StartedAt: "2026-12-18T09:00:00Z"}
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hub/api/v1/health", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok","hub":true,"pid":4242,"startedAt":"2026-12-18T09:00:00Z"}`, rec.Body.String())
}
