package hub

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The public health answer of a running hub repeats the pid and start time
// its hub.lock publishes, so a client that read the lock can tell this hub
// from another process now answering at the lock's address (a hub killed
// before it emptied the lock) before it sends a token.
func TestHubHealthEchoesTheLocksPIDAndStartTime(t *testing.T) {
	regDir, stateDir := t.TempDir(), filepath.Join(t.TempDir(), "hub")
	reg := &memberList{}
	a := newFakeMember(t, "alpha", time.Now().Add(-time.Minute))
	reg.add(a.rec)
	startDaemon(t, electionConfig(t, regDir, stateDir, a, reg))
	var info LockInfo
	eventually(t, 5*time.Second, func() bool {
		var ok bool
		info, ok = lockOwner(t, regDir)
		return ok
	}, "the daemon becomes the hub")
	require.NotZero(t, info.PID)
	require.NotEmpty(t, info.StartedAt, "the lock names its start time")

	resp := doHub(t, info.URL+"api/v1/health", http.MethodGet, "", nil)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, "health needs no token")
	assert.JSONEq(t, fmt.Sprintf(`{"status":"ok","hub":true,"pid":%d,"startedAt":%q}`, info.PID, info.StartedAt), readBody(t, resp))
}
