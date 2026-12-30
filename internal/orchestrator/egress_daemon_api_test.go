package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/agent"
)

// AllowDaemonAPI bridges a loopback daemon API in as a local port, allows a
// remote one by host and port, adds each once, and leaves nil inputs and a
// base URL without a host and port alone.
func TestAllowDaemonAPI(t *testing.T) {
	in := &agent.EgressInputs{}
	AllowDaemonAPI(in, "http://127.0.0.1:8090")
	AllowDaemonAPI(in, "http://127.0.0.1:8090")
	assert.Equal(t, []int{8090}, in.LocalPorts)
	assert.Empty(t, in.Allow)

	remote := &agent.EgressInputs{}
	AllowDaemonAPI(remote, "http://daemon.example.com:9000")
	AllowDaemonAPI(remote, "http://daemon.example.com:9000")
	assert.Equal(t, []string{"daemon.example.com:9000"}, remote.Allow)
	assert.Empty(t, remote.LocalPorts)

	AllowDaemonAPI(nil, "http://127.0.0.1:8090")
	none := &agent.EgressInputs{}
	AllowDaemonAPI(none, "")
	assert.Empty(t, none.LocalPorts)
	assert.Empty(t, none.Allow)
}
