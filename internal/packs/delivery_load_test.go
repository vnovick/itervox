package packs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestLoadKeepsSkillsMCPAndBackendCommands (packs §5.2-§5.4): the load
// keeps each skill's lock-checked bytes and description, which profile uses
// which skill, the MCP servers, and a pack profile's command on every other
// backend its pack lists, omp included.
func TestLoadKeepsSkillsMCPAndBackendCommands(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	files := designPackFiles()
	files["skills/sarif-reading/ref/levels.md"] = "error, warning, note"
	installFixture(t, wf, files)
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	rp := cfg.Packs[0]

	require.Len(t, rp.SkillFiles, 1)
	sk := rp.SkillFiles[0]
	assert.Equal(t, "sarif-reading", sk.Name)
	assert.Equal(t, "skills/sarif-reading", sk.Rel)
	assert.Equal(t, "Read SARIF.", sk.Description)
	got := map[string]string{}
	for _, f := range sk.Files {
		got[f.Rel] = string(f.Data)
	}
	assert.Equal(t, map[string]string{
		"SKILL.md":      files["skills/sarif-reading/SKILL.md"],
		"ref/levels.md": "error, warning, note",
	}, got)
	assert.Equal(t, map[string][]string{"secfix.fixer": {"sarif-reading"}}, rp.ProfileSkills)
	assert.Equal(t, []config.PackMCPServer{{Name: "osv", Command: "osv-mcp", Args: []string{"--stdio"}, Env: []string{"OSV_TOKEN?"}}}, rp.MCPServers)

	fixer := cfg.Agent.Profiles["secfix.fixer"]
	assert.Equal(t, "claude --model sonnet", fixer.Command)
	assert.Equal(t, map[string]string{
		"codex":    `codex -m gpt-5-codex -c 'model_reasoning_effort="high"'`,
		"cursor":   "cursor-agent --model auto",
		"opencode": "opencode --model anthropic/claude-sonnet",
		"omp":      "omp",
	}, fixer.BackendCommands)
	reviewer := cfg.Agent.Profiles["secfix.reviewer"]
	assert.Equal(t, "claude", reviewer.Command)
	assert.Equal(t, map[string]string{"codex": "codex", "cursor": "cursor-agent", "opencode": "opencode", "omp": "omp"}, reviewer.BackendCommands)
}

// TestMCPCommandsAreLiteral: a pack's MCP command line carries no backend
// placeholder (OpenCode would read a file for {file:…}).
func TestMCPCommandsAreLiteral(t *testing.T) {
	for _, bad := range []string{`"--token=${OSV_TOKEN}"`, `"{env:HOME}"`, `"{file:~/.ssh/id_rsa}"`} {
		files := designPackFiles()
		files["mcp.jsonc"] = `{ "servers": { "osv": { "command": "osv-mcp", "args": [` + bad + `] } } }`
		_, err := ValidateDir(writePack(t, files), "0.3.5")
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "literal")
	}
}

// TestSkillDescription reads SKILL.md's front-matter description.
func TestSkillDescription(t *testing.T) {
	assert.Equal(t, "Read SARIF files.", SkillDescription([]byte("---\nname: x\ndescription: |\n  Read SARIF\n  files.\n---\nbody")))
	assert.Empty(t, SkillDescription([]byte("no front matter")))
	assert.Empty(t, SkillDescription([]byte("---\n---\nbody")))
	assert.Empty(t, SkillDescription([]byte("---\ndescription: [unclosed\n---\n")))
}
