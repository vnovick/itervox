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

// policyMatch applies IsolationPolicy's rule (the deepest matching path
// wins; on the same path Deny over Read over Write) and returns which list
// decides p: "write", "read", "deny", or "" when no root covers it
// (unlisted, readable by default). "missing" when p does not resolve.
func policyMatch(pol agent.IsolationPolicy, p string) string {
	p, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "missing"
	}
	best, kind := -1, ""
	consider := func(list []string, k string, rank int) {
		for _, root := range list {
			if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
				d := len(root)*4 + rank
				if d > best {
					best, kind = d, k
				}
			}
		}
	}
	consider(pol.Write, "write", 0)
	consider(pol.Read, "read", 1)
	consider(pol.Deny, "deny", 2)
	return kind
}

// policyReadable: anything but a Deny (or a path that does not exist).
func policyReadable(pol agent.IsolationPolicy, p string) bool {
	k := policyMatch(pol, p)
	return k != "deny" && k != "missing"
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
	// S9: unlisted paths are readable by default, so "readable" alone
	// proves nothing: the config must be granted by a Write root (the
	// system temp dir), and the worktree copies by the run's workspace.
	assert.Equal(t, "write", policyMatch(pol, mcpFile), "the --mcp-config file is granted by the temp dir: %s", mcpFile)
	for _, rel := range skillPaths[:4] {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		require.FileExists(t, p)
		assert.Equal(t, "write", policyMatch(pol, p), "delivered skill %s is granted by the workspace", rel)
	}

	inl := rp
	inl.Backends = map[string]string{"claude": "inlined"}
	block := packSkillsBlock([]config.ResolvedPack{inl}, "secfix.fixer", config.AgentProfile{Pack: inl.Ref()}, "claude")
	_, after, ok := strings.Cut(block, "File: ")
	require.True(t, ok, block)
	inlinedSkill := strings.TrimSpace(strings.SplitN(after, "\n", 2)[0])
	require.FileExists(t, inlinedSkill)
	// The installed pack is not under any granted root: what keeps it
	// readable is that no Deny covers it. The control shows the helper
	// does see a Deny over it, so the first check can fail.
	assert.Equal(t, "", policyMatch(pol, inlinedSkill), "inlined SKILL.md: no Deny covers the installed pack")
	assert.True(t, policyReadable(pol, inlinedSkill))
	denyIn := in
	denyIn.ExtraDeny = []string{filepath.Join(project, ".itervox", "packs")}
	assert.Equal(t, "deny", policyMatch(agent.BuildIsolationPolicy(denyIn), inlinedSkill), "control: a Deny over the pack is seen")

	assert.False(t, policyReadable(pol, envFile), "the project's .env stays denied")
	other := filepath.Join(wsRoot, "ENG-2", "x")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o755))
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o644))
	assert.False(t, policyReadable(pol, other), "another issue's worktree stays hidden")
}
