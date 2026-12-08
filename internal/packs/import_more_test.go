package packs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestImportClaudeProjectTree: a repository's own .claude/{agents,skills,
// commands} and .mcp.json import like a plugin's components; Codex TOML
// agents and config are listed as dropped; two sources naming the same
// profile keep both (renamed).
func TestImportClaudeProjectTree(t *testing.T) {
	files := map[string]string{
		".claude/agents/reviewer.md":         "---\nname: reviewer\ndescription: Reviews.\n---\nReview it.\n",
		".claude/skills/lint/SKILL.md":       "---\ndescription: Lint.\n---\nRun the linter.\n",
		".claude/commands/release.md":        "Cut a release.\n",
		".mcp.json":                          `{"mcpServers": {"fs": {"command": "fs-mcp"}}}`,
		".opencode/agents/reviewer.md":       "---\ndescription: Also reviews.\n---\nReview again.\n",
		".codex/agents/helper.toml":          "name = \"helper\"",
		".codex/config.toml":                 "[mcp_servers.x]\ncommand = \"x\"",
		".claude/settings.json":              `{"hooks": {}}`,
		".cursor/rules/ignored-elsewhere.md": "not an .mdc",
	}
	r := importFixture(t, files, ImportOptions{Name: "acme/proj"})
	assert.Equal(t, []string{SourceClaudeProject, SourceOpenCode}, r.Sources)
	_, p := writeImported(t, r)
	assert.Equal(t, "claude", p.Manifest.Provides.Profiles["reviewer"].Backend)
	assert.Equal(t, "opencode", p.Manifest.Provides.Profiles["reviewer-2"].Backend, "a clashing name is kept, renamed")
	assert.Equal(t, []string{"skills/lint"}, p.Manifest.Provides.Skills)
	assert.Equal(t, []string{"playbooks/release.md"}, p.Manifest.Provides.Playbooks)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, "fs", p.MCPServers[0].Name)
	report := strings.Join(r.Dropped, "\n")
	assert.Contains(t, report, ".codex/agents")
	assert.Contains(t, report, ".codex/config.toml")
	assert.Contains(t, report, ".claude/settings.json")
}

// TestImportPluginInlineMCPServers: plugin.json's inline mcpServers object
// imports like .mcp.json; custom component paths are reported, not followed.
func TestImportPluginInlineMCPServers(t *testing.T) {
	files := map[string]string{
		".claude-plugin/plugin.json": `{"name": "inline", "commands": "./cmds",
			"mcpServers": {"db": {"command": "db-mcp", "env": {"DB_URL": "${DB_URL}"}}}}`,
		"agents/a.md": "Do a.",
	}
	r := importFixture(t, files, ImportOptions{})
	_, p := writeImported(t, r)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, MCPServer{Name: "db", Command: "db-mcp", Env: []string{"DB_URL"}}, p.MCPServers[0])
	assert.Contains(t, strings.Join(r.Dropped, "\n"), "plugin.json commands: custom component paths are not followed")
}
