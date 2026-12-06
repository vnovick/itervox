package packs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func importReport(r *Imported) string {
	return strings.Join(append(append([]string{}, r.Dropped...), r.Notes...), "\n")
}

var okAgent = "---\nname: ok\ndescription: Fine.\n---\nDo it.\n"

// TestImportDropsAProfileWhoseFilesDoNotFit (C5): an agent over the file
// cap is dropped whole (no manifest entry, no files), the rest imports and
// validates.
func TestImportDropsAProfileWhoseFilesDoNotFit(t *testing.T) {
	big := "---\nname: big\ndescription: Too big.\n---\n" + strings.Repeat("x", MaxFileBytes+10) + "\n"
	r := importFixture(t, map[string]string{".claude/agents/big.md": big, ".claude/agents/ok.md": okAgent}, ImportOptions{Name: "acme/fit"})
	_, p := writeImported(t, r)
	assert.Contains(t, p.Manifest.Provides.Profiles, "ok")
	assert.NotContains(t, p.Manifest.Provides.Profiles, "big")
	for rel := range r.Files {
		assert.NotContains(t, rel, "profiles/big/", "no file of the dropped profile")
	}
	assert.Contains(t, importReport(r), "profile big")
	assert.Contains(t, importReport(r), "not imported")
}

// TestImportSkillThatFailsLeavesNoFiles (C13): a skill folder whose
// SKILL.md cannot be imported leaves none of its files, and the next
// folder of the same name imports clean.
func TestImportSkillThatFailsLeavesNoFiles(t *testing.T) {
	r := importFixture(t, map[string]string{
		".claude/skills/foo/SKILL.md": strings.Repeat("y", MaxFileBytes+1),
		".claude/skills/foo/extra.md": "from the dropped folder",
		".agents/skills/foo/SKILL.md": "---\ndescription: Foo.\n---\nDo foo.\n",
	}, ImportOptions{Name: "acme/skilly"})
	_, p := writeImported(t, r)
	assert.Equal(t, []string{"skills/foo"}, p.Manifest.Provides.Skills)
	assert.NotContains(t, r.Files, "skills/foo/extra.md", "the dropped folder's files are gone")
	assert.Contains(t, string(r.Files["skills/foo/SKILL.md"]), "Do foo.")
	assert.Contains(t, importReport(r), "the skill was not imported")
}

// TestImportPluginMCPServersOfOtherShapes (C6): a list of config paths is
// read; any other shape is named in the report.
func TestImportPluginMCPServersOfOtherShapes(t *testing.T) {
	r := importFixture(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"arr","version":"1.0.0","mcpServers":["./extra-mcp.json"]}`,
		"extra-mcp.json":             `{"mcpServers":{"db":{"command":"db-mcp"}}}`,
		"agents/a.md":                okAgent,
	}, ImportOptions{})
	_, p := writeImported(t, r)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, "db", p.MCPServers[0].Name)

	r = importFixture(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"num","version":"1.0.0","mcpServers":5}`,
		"agents/a.md":                okAgent,
	}, ImportOptions{})
	assert.Contains(t, importReport(r), "plugin.json mcpServers: not an object of servers, a config path or a list of paths (a number)")
}

// TestImportNamesAnUnreadableAgentsMD (C7): an AGENTS.md that cannot be
// read is named, also in the "nothing to import" error.
func TestImportNamesAnUnreadableAgentsMD(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "AGENTS.md"), 0o755)) // EISDIR on read
	_, err := Import(dir, ImportOptions{DaemonVersion: "0.3.5"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "found nothing to import")
	assert.Contains(t, err.Error(), "not read: AGENTS.md:")
}

// TestImportKeepsTheOpenCodeParseError (C8): a syntax error in
// opencode.json is reported with its cause, not as "not a JSON object".
func TestImportKeepsTheOpenCodeParseError(t *testing.T) {
	r := importFixture(t, map[string]string{
		".opencode/command/ship.md": "---\ndescription: Ship.\n---\nShip it.\n",
		"opencode.json":             "{\"mcp\": {\n  \"db\": {\"type\": \"local\" \"command\": [\"x\"]}\n}}",
	}, ImportOptions{Name: "acme/oc"})
	rep := importReport(r)
	assert.Contains(t, rep, "opencode.json: ")
	assert.NotContains(t, rep, "not a JSON object")
	assert.Contains(t, rep, "invalid character")
}

// TestImportDropsAServerMCPJSONCWouldRefuse (C20): a blank command (which
// mcp.jsonc refuses after trimming) drops that one server with the reason;
// the import still validates with the others.
func TestImportDropsAServerMCPJSONCWouldRefuse(t *testing.T) {
	r := importFixture(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"p","version":"1.0.0","mcpServers":{"db":{"command":" "},"ok":{"command":"x"}}}`,
		"agents/a.md":                okAgent,
	}, ImportOptions{})
	require.NoError(t, r.Check("0.3.5"))
	_, p := writeImported(t, r)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, "ok", p.MCPServers[0].Name)
	assert.Contains(t, importReport(r), "mcp db: servers.db.command is required")

	r = importFixture(t, map[string]string{
		".opencode/command/ship.md": "---\ndescription: Ship.\n---\nShip it.\n",
		"opencode.json":             `{"mcp":{"blank":{"type":"local","command":[" "]},"ok":{"type":"local","command":["y"]}}}`,
	}, ImportOptions{Name: "acme/oc"})
	require.NoError(t, r.Check("0.3.5"))
	assert.Contains(t, importReport(r), "mcp blank: servers.blank.command is required")
}

// TestImportKeepsAnEnvDefaultAsOptional (C22): ${VAR:-default} makes VAR
// optional (VAR?) and reports the default, instead of making VAR
// required and losing the default without a word.
func TestImportKeepsAnEnvDefaultAsOptional(t *testing.T) {
	r := importFixture(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"p","version":"1.0.0","mcpServers":{"db":{"command":"db-mcp","env":{"FOO":"${FOO:-bar}","REQ":"${REQ}"}}}}`,
		"agents/a.md":                okAgent,
	}, ImportOptions{})
	_, p := writeImported(t, r)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, []string{"FOO?", "REQ"}, p.MCPServers[0].Env)
	assert.Contains(t, importReport(r), `FOO had the default "bar"`)
	assert.NotContains(t, p.Manifest.Requires.Env, "FOO", "FOO is not required")
}

// TestMCPServerCommandOfTheWrongType (C16): a command that is not a string
// is "must be a string", not "is required".
func TestMCPServerCommandOfTheWrongType(t *testing.T) {
	for _, v := range []any{[]any{"npx", "-y"}, 5.0, map[string]any{}} {
		_, err := parseMCPServer("osv", map[string]any{"command": v})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "servers.osv.command must be a string")
		assert.NotContains(t, err.Error(), "is required")
	}
	_, err := parseMCPServer("osv", map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "servers.osv.command is required")
}
