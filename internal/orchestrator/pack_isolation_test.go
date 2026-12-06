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
// the run's pack delivery (preparePackDelivery, the worker's own call)
// really wrote: the worktree skill copies, the --mcp-config file it names,
// and — for an inlined backend — the SKILL.md the `## Skills` block points
// at inside the installed pack; the project's secrets and another issue's
// worktree stay denied. The system temp dir is moved away from the
// project, so a path is readable because the policy grants it, not because
// every test file sits under one temp dir.
func TestPackDeliveryIsReadableInTheSandbox(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	base := t.TempDir()
	project := filepath.Join(base, "project")
	wsRoot := filepath.Join(base, "workspaces")
	sysTmp := filepath.Join(base, "systmp")
	for _, d := range []string{project, wsRoot, sysTmp} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	t.Setenv("TMPDIR", sysTmp)
	ws := filepath.Join(wsRoot, "ENG-1")
	require.NoError(t, os.Rename(gitWorktree(t), ws))
	envFile := filepath.Join(project, ".itervox", ".env")
	require.NoError(t, os.MkdirAll(filepath.Dir(envFile), 0o755))
	require.NoError(t, os.WriteFile(envFile, []byte("x"), 0o644))

	// The pack is installed where the resolver puts it.
	rp := testPack(t, allNative)
	installed := filepath.Join(project, ".itervox", "packs", "acme", "secfix", "1.2.0")
	require.NoError(t, os.MkdirAll(filepath.Dir(installed), 0o755))
	require.NoError(t, os.Rename(rp.Dir, installed))
	rp.Dir = installed

	in := agent.RunIsolationInputs(ws, wsRoot, project, config.AgentProfile{Isolation: config.IsolationProcess})
	pol := agent.BuildIsolationPolicy(in)

	o := &Orchestrator{cfg: &config.Config{Packs: []config.ResolvedPack{rp}}}
	_, args, cleanup, err := o.preparePackDelivery(t.Context(), "ENG-1", "secfix.fixer", config.AgentProfile{Pack: rp.Ref()}, "claude", ws, "")
	require.NoError(t, err)
	defer cleanup()
	require.Len(t, args, 2)
	require.Equal(t, "--mcp-config", args[0])
	mcpFile := args[1]
	require.FileExists(t, mcpFile)
	assert.True(t, policyReadable(pol, mcpFile), "the --mcp-config file the delivery wrote: %s", mcpFile)
	for _, rel := range skillPaths[:4] {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		require.FileExists(t, p)
		assert.True(t, policyReadable(pol, p), "delivered skill %s", rel)
	}

	inl := rp
	inl.Backends = map[string]string{"claude": "inlined"}
	block := packSkillsBlock([]config.ResolvedPack{inl}, "secfix.fixer", config.AgentProfile{Pack: inl.Ref()}, "claude")
	_, after, ok := strings.Cut(block, "File: ")
	require.True(t, ok, block)
	inlinedSkill := strings.TrimSpace(strings.SplitN(after, "\n", 2)[0])
	require.FileExists(t, inlinedSkill)
	assert.True(t, policyReadable(pol, inlinedSkill), "inlined SKILL.md in the installed pack")

	assert.False(t, policyReadable(pol, envFile), "the project's .env stays denied")
	other := filepath.Join(wsRoot, "ENG-2", "x")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o755))
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o644))
	assert.False(t, policyReadable(pol, other), "another issue's worktree stays hidden")
}
