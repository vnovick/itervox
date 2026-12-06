package packs

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/rules"
)

const fakeGitHubToken = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

// claudePluginFiles is a Claude Code plugin with every component §9 names.
func claudePluginFiles() map[string]string {
	return map[string]string{
		".claude-plugin/plugin.json": `{"name": "Sec Helper", "version": "1.4.0", "description": "Security helpers.",
			"author": {"name": "Acme", "email": "dev@acme.example"}, "license": "MIT",
			"hooks": {"PreToolUse": []}}`,
		"agents/reviewer.md":         "---\nname: reviewer\ndescription: Reviews security fixes.\nmodel: sonnet\ntools: Read, Grep\n---\nCheck every fix twice.\n",
		"skills/sarif/SKILL.md":      "---\nname: sarif\ndescription: Read SARIF.\n---\nRead it.\n",
		"skills/sarif/ref/levels.md": "error, warning",
		"commands/fix-cve.md":        "---\ndescription: Fix a CVE.\nallowed-tools: Bash\n---\nFix $ARGUMENTS and re-scan.\n",
		".mcp.json": `{"mcpServers": {
			"github": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-github"], "env": {"GITHUB_TOKEN": "` + fakeGitHubToken + `", "GH_HOST": "${GH_HOST}"}},
			"remote": {"type": "http", "url": "https://mcp.example.com"},
			"templated": {"command": "srv", "args": ["--key=${API_KEY}"]}
		}}`,
		"hooks/hooks.json": `{"hooks": {}}`,
		"README.md":        "# Sec Helper\n\nexport GITHUB_TOKEN=" + fakeGitHubToken + "\n",
	}
}

func importFixture(t *testing.T, files map[string]string, opts ImportOptions) *Imported {
	t.Helper()
	if opts.DaemonVersion == "" {
		opts.DaemonVersion = "0.3.5"
	}
	r, err := Import(writePack(t, files), opts)
	require.NoError(t, err)
	return r
}

// writeImported writes an import into a new directory, validated.
func writeImported(t *testing.T, r *Imported) (string, Pack) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "out")
	p, err := r.WriteTo(dir, "0.3.5")
	require.NoError(t, err)
	return dir, p
}

// TestImportClaudePlugin (packs §9): plugin.json → manifest identity;
// agents → profiles (model → models.claude); skills → provides.skills;
// commands → playbooks; .mcp.json → mcp.jsonc with names kept and values
// dropped; hooks dropped; a conservative envelope; the result validates and
// installs.
func TestImportClaudePlugin(t *testing.T) {
	r := importFixture(t, claudePluginFiles(), ImportOptions{})
	assert.Equal(t, []string{SourceClaudePlugin}, r.Sources)
	assert.Equal(t, "imported/sec-helper", r.Name)
	assert.Equal(t, "1.4.0", r.Version)
	for _, f := range []string{ManifestFile, "profiles/reviewer/SOUL.md", "profiles/reviewer/INSTRUCTIONS.md",
		"skills/sarif/SKILL.md", "skills/sarif/ref/levels.md", "playbooks/fix-cve.md", "mcp.jsonc", "README.md"} {
		assert.Contains(t, r.Files, f)
	}
	for f, data := range r.Files {
		assert.NotContains(t, string(data), fakeGitHubToken, f)
	}
	report := strings.Join(append(append([]string{}, r.Dropped...), r.Notes...), "\n")
	assert.Contains(t, report, "hooks")
	assert.Contains(t, report, "mcp remote: only stdio servers")
	assert.Contains(t, report, "mcp templated: servers.templated: command and args are literal")
	assert.Contains(t, report, "tools not imported")
	assert.Contains(t, report, "the value of GITHUB_TOKEN was dropped")
	assert.NotContains(t, report, "the value of GH_HOST", "a ${VAR} reference keeps its meaning")
	assert.Contains(t, report, "$ARGUMENTS")
	assert.Contains(t, report, "README.md: text that looked like a credential was redacted")

	dir, p := writeImported(t, r)
	m := p.Manifest
	assert.Equal(t, "Security helpers.", m.Description)
	assert.Equal(t, []string{"Acme <dev@acme.example>"}, m.Authors)
	assert.Equal(t, "MIT", m.License)
	assert.Equal(t, ">=0.3.5", m.Itervox)
	assert.Equal(t, Permissions{Isolation: "process", Egress: "allowlist", EgressDefaults: ptr(true), Push: "daemon", PermissionMode: "sandbox"}, m.Permissions)
	assert.Equal(t, map[string]string{"claude": "native", "codex": "native", "cursor": "native", "opencode": "native"}, m.Backends)
	rev := m.Provides.Profiles["reviewer"]
	assert.Equal(t, "claude", rev.Backend)
	assert.Equal(t, map[string]string{"claude": "sonnet"}, rev.Models)
	assert.Equal(t, []string{"GH_HOST", "GITHUB_TOKEN"}, m.Requires.Env)
	assert.Equal(t, []string{"npx"}, m.Requires.Tools)
	require.Len(t, p.MCPServers, 1)
	assert.Equal(t, MCPServer{Name: "github", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}, Env: []string{"GH_HOST", "GITHUB_TOKEN"}}, p.MCPServers[0])
	instr, err := os.ReadFile(filepath.Join(dir, "profiles", "reviewer", "INSTRUCTIONS.md"))
	require.NoError(t, err)
	assert.Equal(t, "Check every fix twice.\n", string(instr))

	// The output installs like any pack.
	wf := testProject(t, guardrailsOn)
	s, err := Stage(wf, dir, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
}

func ptr[T any](v T) *T { return &v }

// TestImportCodexSkillsAndAgentsMD: .agents/skills and .codex/skills become
// skills; AGENTS.md becomes a profile's INSTRUCTIONS.md, or rules (one per
// top-level list item) with --agents-md rules.
func TestImportCodexSkillsAndAgentsMD(t *testing.T) {
	files := map[string]string{
		".agents/skills/release/SKILL.md": "---\ndescription: Cut a release.\n---\nTag it.\n",
		".codex/skills/triage/SKILL.md":   "---\ndescription: Triage.\n---\nLabel it.\n",
		"AGENTS.md":                       "# Conventions\n\n- Use pnpm, never npm.\n- Run `make test`\n  before every push.\n\nThanks.\n",
	}
	r := importFixture(t, files, ImportOptions{Name: "acme/codexy"})
	assert.Equal(t, []string{SourceAgentsMD, SourceCodexSkills}, r.Sources)
	_, p := writeImported(t, r)
	assert.Equal(t, []string{"skills/release", "skills/triage"}, p.Manifest.Provides.Skills)
	mainProf := p.Manifest.Provides.Profiles["main"]
	assert.Equal(t, "codex", mainProf.Backend)
	assert.Contains(t, string(r.Files["profiles/main/INSTRUCTIONS.md"]), "Use pnpm, never npm.")

	r = importFixture(t, files, ImportOptions{Name: "acme/codexy", AgentsMD: AgentsMDRules})
	_, p = writeImported(t, r)
	assert.Empty(t, p.Manifest.Provides.Profiles)
	l, err := ReadRulesLayer(p.Dir, "rules.json", "codexy")
	require.NoError(t, err)
	var texts []string
	for _, rl := range l.Rules {
		texts = append(texts, rl.Text)
	}
	assert.Equal(t, []string{"Use pnpm, never npm.", "Run `make test`\nbefore every push."}, texts)

	_, err = Import(writePack(t, files), ImportOptions{AgentsMD: "both"})
	require.Error(t, err)
}

// TestImportCursorRules: .cursor/rules/**/*.mdc become rules.json entries
// (description kept, globs reported), which load as a pack rules layer.
func TestImportCursorRules(t *testing.T) {
	files := map[string]string{
		".cursor/rules/style.mdc":       "---\ndescription: House style\nglobs: [\"**/*.ts\"]\nalwaysApply: false\n---\nPrefer named exports.\n",
		".cursor/rules/backend/sql.mdc": "---\nalwaysApply: true\n---\nNever build SQL with string concatenation.\n",
		".cursor/rules/empty.mdc":       "---\ndescription: nothing\n---\n",
		".cursor/hooks.json":            `{"hooks": {}}`,
		".cursor/rules/a-very-long-rule-name-that-goes-on-and-on-and-on-forever.mdc": "Keep it short.",
	}
	r := importFixture(t, files, ImportOptions{Name: "acme/cursory"})
	assert.Equal(t, []string{SourceCursorRules}, r.Sources)
	_, p := writeImported(t, r)
	l, err := ReadRulesLayer(p.Dir, "rules.json", "cursory")
	require.NoError(t, err)
	byID := map[string]rules.Rule{}
	for _, rl := range l.Rules {
		byID[rl.ID] = rl
	}
	assert.Equal(t, "Never build SQL with string concatenation.", byID["cursory.sql"].Text)
	assert.Equal(t, "House style", byID["cursory.style"].Description)
	report := strings.Join(append(append([]string{}, r.Dropped...), r.Notes...), "\n")
	assert.Contains(t, report, "globs")
	assert.Contains(t, report, "empty rule")
	assert.Contains(t, report, ".cursor/hooks.json")
	for id := range byID {
		assert.LessOrEqual(t, len(id), 64, id)
	}
}

// TestImportOpenCode: .opencode agents/commands/skills and opencode.json's
// local MCP servers (legacy and mcp.servers shapes); remote servers and
// plugins dropped.
func TestImportOpenCode(t *testing.T) {
	files := map[string]string{
		".opencode/agents/planner.md":     "---\ndescription: Plans work.\nmodel: anthropic/claude-sonnet\npermission:\n  edit: deny\n---\nPlan first.\n",
		".opencode/command/ship.md":       "---\ndescription: Ship it.\n---\nShip the change.\n",
		".opencode/skills/notes/SKILL.md": "---\ndescription: Notes.\n---\nWrite notes.\n",
		".opencode/plugins/x.ts":          "export default {}",
		"opencode.json": `{"mcp": {
			"db": {"type": "local", "command": ["db-mcp", "--ro"], "environment": {"DB_URL": "{env:DB_URL}", "MODE": "ro"}},
			"servers": {"web": {"type": "remote", "url": "https://x.example"}, "fs": {"type": "local", "command": ["fs-mcp"]}}
		}}`,
	}
	r := importFixture(t, files, ImportOptions{Name: "acme/oc"})
	assert.Equal(t, []string{SourceOpenCode}, r.Sources)
	_, p := writeImported(t, r)
	planner := p.Manifest.Provides.Profiles["planner"]
	assert.Equal(t, "opencode", planner.Backend)
	assert.Equal(t, map[string]string{"opencode": "anthropic/claude-sonnet"}, planner.Models)
	assert.Equal(t, []string{"playbooks/ship.md"}, p.Manifest.Provides.Playbooks)
	assert.Equal(t, []string{"skills/notes"}, p.Manifest.Provides.Skills)
	require.Len(t, p.MCPServers, 2)
	assert.Equal(t, MCPServer{Name: "db", Command: "db-mcp", Args: []string{"--ro"}, Env: []string{"DB_URL", "MODE"}}, p.MCPServers[0])
	report := strings.Join(append(append([]string{}, r.Dropped...), r.Notes...), "\n")
	assert.Contains(t, report, "mcp web: only local")
	assert.Contains(t, report, ".opencode/plugins")
	assert.Contains(t, report, "the value of MODE was dropped")
	assert.Contains(t, report, "permission not imported")
}

// TestImportFromZipAndNothingFound: a zip (one top-level folder) imports
// like its directory; a directory with nothing to import is an error.
func TestImportFromZipAndNothingFound(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "plugin.zip")
	f, err := os.Create(zipPath)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	for rel, content := range claudePluginFiles() {
		w, err := zw.Create("sec-helper/" + rel)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())
	r, err := Import(zipPath, ImportOptions{DaemonVersion: "dev"})
	require.NoError(t, err)
	assert.Equal(t, "imported/sec-helper", r.Name)
	require.NoError(t, r.Check("dev"))

	_, err = Import(writePack(t, map[string]string{"main.go": "package main"}), ImportOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "found nothing to import")
}

// TestImportWriteToRefusesANonEmptyDir: the output directory must be new or
// empty; a refused write leaves it as it was.
func TestImportWriteToRefusesANonEmptyDir(t *testing.T) {
	r := importFixture(t, claudePluginFiles(), ImportOptions{})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o644))
	_, err := r.WriteTo(dir, "0.3.5")
	require.Error(t, err)
	entries, _ := os.ReadDir(dir)
	assert.Len(t, entries, 1)
}
