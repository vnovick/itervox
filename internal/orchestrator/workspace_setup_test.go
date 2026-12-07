package orchestrator

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// TestWorkspacePortForSSHWorkers (#250): an SSH worker gets ITERVOX_PORT as
// an assignment in front of the turn's command (the local environment does
// not reach the remote shell), after the backend hint; a local run gets it
// through the run environment and its command is unchanged; no port, no
// change.
func TestWorkspacePortForSSHWorkers(t *testing.T) {
	assert.Equal(t, "ITERVOX_PORT='41002' claude --verbose", withRemoteWorkspacePort("claude --verbose", 41002, "worker-1"))
	assert.Equal(t, "@@itervox-backend=codex ITERVOX_PORT='41002' run-codex",
		withRemoteWorkspacePort("@@itervox-backend=codex run-codex", 41002, "worker-1"))
	assert.Equal(t, "claude", withRemoteWorkspacePort("claude", 41002, ""), "local: the command is unchanged")
	assert.Equal(t, "claude", withRemoteWorkspacePort("claude", 0, "worker-1"))

	ctx := agent.WithRunEnv(context.Background(), agent.RunEnv{Vars: []string{"A=1"}, PathPrepend: "/shims"})
	local := agent.RunEnvFrom(withLocalWorkspacePort(ctx, 41002, ""))
	assert.Equal(t, []string{"A=1", "ITERVOX_PORT=41002"}, local.Vars)
	assert.Equal(t, "/shims", local.PathPrepend, "the guardrail PATH is kept")
	assert.Equal(t, []string{"A=1"}, agent.RunEnvFrom(withLocalWorkspacePort(ctx, 41002, "worker-1")).Vars)
	assert.Equal(t, []string{"A=1"}, agent.RunEnvFrom(withLocalWorkspacePort(ctx, 0, "")).Vars)
}

// A compound command (a validated brace group or && list) gets the env as
// `export …;` in front: bash refuses `VAR=x { …; }`, and the runner's
// flags must still splice inside the group.
func TestEnvPrefixOnACompoundCommandStaysValidShell(t *testing.T) {
	got := withRemoteWorkspacePort("{ source ~/.nvm/nvm.sh; claude; }", 4001, "worker-1")
	assert.Equal(t, "export ITERVOX_PORT='4001'; { source ~/.nvm/nvm.sh; claude; }", got)
	spliced, err := config.SpliceAgentArgs(got, "", " -p")
	require.NoError(t, err)
	assert.Equal(t, "export ITERVOX_PORT='4001'; { source ~/.nvm/nvm.sh; claude -p; }", spliced)
	out, err := exec.Command("bash", "-n", "-c", spliced).CombinedOutput()
	require.NoError(t, err, string(out))

	got = prependEnvToCommand("@@itervox-backend=claude cd sub && claude", map[string]string{"B": "2", "A": "1", "E": ""})
	assert.Equal(t, "@@itervox-backend=claude export A='1' B='2'; cd sub && claude", got)
	assert.Equal(t, "A='1' claude", prependEnvToCommand("claude", map[string]string{"A": "1"}), "a simple command keeps the assignment form")
}
