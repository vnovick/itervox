package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With the daemon's start time configured, the public health answer adds the
// pid and that time, which match the host registry record, so a client can
// tell this daemon from another process at a stale record's address before
// it sends a token. Without it the answer stays {"status":"ok"}.
func TestHealthEchoesPIDAndStartTimeWhenConfigured(t *testing.T) {
	get := func(cfg Config) string {
		cfg.Snapshot = func() StateSnapshot { return StateSnapshot{} }
		cfg.RefreshChan = make(chan struct{}, 1)
		rec := httptest.NewRecorder()
		New(cfg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	assert.JSONEq(t, `{"status":"ok"}`, get(Config{}))
	assert.JSONEq(t,
		fmt.Sprintf(`{"status":"ok","pid":%d,"startedAt":"2026-12-18T09:00:00Z"}`, os.Getpid()),
		get(Config{StartedAt: "2026-12-18T09:00:00Z"}))
}
