package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// policyReadable applies IsolationPolicy's rule (the deepest matching path
// wins; on the same path Deny over Read over Write; unlisted is readable).
func policyReadable(pol agent.IsolationPolicy, p string) bool {
	p, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	best, verdict := -1, true
	consider := func(list []string, readable bool, rank int) {
		for _, root := range list {
			if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
				d := len(root)*4 + rank
				if d > best {
					best, verdict = d, readable
				}
			}
		}
	}
	consider(pol.Write, true, 0)
	consider(pol.Read, true, 1)
	consider(pol.Deny, false, 2)
	return verdict
}

// TestPackDeliveryIsReadableInTheSandbox (packs §5.2/§5.3, #258): with
// isolation: process (a pack envelope's default) the agent can read what
// the run delivered: the worktree skill copies, the MCP config temp file,
// and — for an inlined backend — SKILL.md inside the installed pack; the
// project's secrets stay denied.
func TestPackDeliveryIsReadableInTheSandbox(t *testing.T) {
	project := t.TempDir()
	wsRoot := t.TempDir()
	ws := filepath.Join(wsRoot, "ENG-1")
	skill := filepath.Join(ws, ".claude", "skills", "secfix.sarif", "SKILL.md")
	packSkill := filepath.Join(project, ".itervox", "packs", "acme", "secfix", "1.2.0", "skills", "sarif", "SKILL.md")
	envFile := filepath.Join(project, ".itervox", ".env")
	for _, p := range []string{skill, packSkill, envFile} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
	}
	mcpDir, err := os.MkdirTemp("", "itervox-mcp-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(mcpDir) })
	mcpFile := filepath.Join(mcpDir, "mcp.json")
	require.NoError(t, os.WriteFile(mcpFile, []byte("{}"), 0o600))

	in := agent.RunIsolationInputs(ws, wsRoot, project, config.AgentProfile{Isolation: config.IsolationProcess})
	pol := agent.BuildIsolationPolicy(in)
	assert.True(t, policyReadable(pol, skill), "delivered skill")
	assert.True(t, policyReadable(pol, mcpFile), "MCP config temp file")
	assert.True(t, policyReadable(pol, packSkill), "inlined SKILL.md in the installed pack")
	assert.False(t, policyReadable(pol, envFile), "the project's .env stays denied")
	other := filepath.Join(wsRoot, "ENG-2", "x")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o755))
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o644))
	assert.False(t, policyReadable(pol, other), "another issue's worktree stays hidden")
}
