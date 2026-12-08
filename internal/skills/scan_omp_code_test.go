package skills

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeOmpCodeTree writes the omp files that are code or metadata: custom
// tools, extension modules, rules, prompts and SYSTEM_TEMPLATE.md, after
// packages/coding-agent/src/discovery/builtin.ts (loadTools,
// loadExtensionModules, loadRules, loadPrompts, loadSystemPrompt) and
// discovery/helpers.ts (CUSTOM_TOOL_EXTENSIONS, discoverExtensionModulePaths).
func writeOmpCodeTree(t *testing.T, dir string) {
	t.Helper()
	// Tools: executable files named after the file, declarative ones after
	// their own name, packages after their directory.
	writeFile(t, filepath.Join(dir, "tools", "deploy.ts"), "const token = 'sk-tool-secret';\nexport default {};\n")
	writeFile(t, filepath.Join(dir, "tools", "lint.py"), "print('x')\n")
	writeFile(t, filepath.Join(dir, "tools", "search.json"), `{"name": "web-search", "description": "x"}`)
	writeFile(t, filepath.Join(dir, "tools", "notes.md"), "---\nname: note-taker\n---\nbody\n")
	writeFile(t, filepath.Join(dir, "tools", "pkg", "index.ts"), "export default {};\n")
	writeFile(t, filepath.Join(dir, "tools", "noindex", "main.ts"), "x")
	writeFile(t, filepath.Join(dir, "tools", ".hidden.ts"), "x")
	writeFile(t, filepath.Join(dir, "tools", "readme.txt"), "x")

	// Extensions: a direct file, an index package (index.ts wins over
	// index.js), a package.json manifest, and a settings.json entry.
	writeFile(t, filepath.Join(dir, "extensions", "guard.ts"), "export default function () {}\n")
	writeFile(t, filepath.Join(dir, "extensions", "audit", "index.ts"), "x")
	writeFile(t, filepath.Join(dir, "extensions", "audit", "index.js"), "x")
	writeFile(t, filepath.Join(dir, "extensions", "checks", "package.json"), `{"name": "checks", "omp": {"extensions": ["./src/main.ts", "./missing.ts"]}}`)
	writeFile(t, filepath.Join(dir, "extensions", "checks", "src", "main.ts"), "x")
	writeFile(t, filepath.Join(dir, "extensions", "checks", "index.ts"), "x") // shadowed by the manifest
	writeFile(t, filepath.Join(dir, "extensions", "notes.md"), "x")
	writeFile(t, filepath.Join(dir, "extra", "more.ts"), "x")
	writeFile(t, filepath.Join(dir, "settings.json"), `{"extensions": ["`+filepath.ToSlash(filepath.Join(dir, "extra", "more.ts"))+`", 3], "apiKey": "sk-settings-secret"}`)

	// Rules and prompts.
	writeFile(t, filepath.Join(dir, "rules", "style.md"), "---\ndescription: House style\nglobs: [\"**/*.go\"]\n---\nUse gofmt.\n")
	writeFile(t, filepath.Join(dir, "rules", "legacy.mdc"), "Cursor-style rule.\n")
	writeFile(t, filepath.Join(dir, "rules", "off.md"), "---\nenabled: false\n---\nx\n")
	writeFile(t, filepath.Join(dir, "rules", "notes.txt"), "x")
	writeFile(t, filepath.Join(dir, "prompts", "review.md"), "---\ndescription: Review the diff\n---\nReview $ARGUMENTS.\n")
	writeFile(t, filepath.Join(dir, "prompts", "plain.md"), "Plain prompt.\n")
}

func TestScanOmpToolsExtensionsRulesPrompts(t *testing.T) {
	proj, home := t.TempDir(), t.TempDir()
	projOmp := filepath.Join(proj, ".omp")
	userDir := filepath.Join(home, ".omp", "agent")
	writeOmpCodeTree(t, projOmp)
	writeFile(t, filepath.Join(userDir, "extensions", "mine.ts"), "x")
	writeFile(t, filepath.Join(userDir, "tools", "user-tool.sh"), "echo\n")
	writeFile(t, filepath.Join(projOmp, "SYSTEM_TEMPLATE.md"), "{{base}}\nExtra.\n")
	writeFile(t, filepath.Join(userDir, "SYSTEM_TEMPLATE.md"), "  \n\n") // whitespace-only: ignored

	inv, err := Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)

	tools := map[string]CustomTool{}
	for _, tool := range inv.Tools {
		tools[tool.Source+"/"+tool.Name] = tool
	}
	assert.Len(t, inv.Tools, 6)
	assert.Equal(t, CustomTool{Name: "deploy", Provider: providerOmp, Source: sourceOmpProject, FilePath: filepath.Join(projOmp, "tools", "deploy.ts")}, tools["project-omp/deploy"])
	assert.Contains(t, tools, "project-omp/lint")
	assert.Contains(t, tools, "project-omp/web-search")
	assert.Contains(t, tools, "project-omp/note-taker")
	assert.Equal(t, filepath.Join(projOmp, "tools", "pkg", "index.ts"), tools["project-omp/pkg"].FilePath)
	assert.Contains(t, tools, "user-omp/user-tool")

	exts := map[string]Extension{}
	for _, e := range inv.Extensions {
		exts[e.Source+"/"+e.Name] = e
	}
	assert.Len(t, inv.Extensions, 5)
	guard := exts["project-omp/guard"]
	assert.Equal(t, "project", guard.Scope)
	assert.True(t, guard.NoTrustStep, "a project extension loads without a trust step")
	assert.Equal(t, filepath.Join(projOmp, "extensions", "audit", "index.ts"), exts["project-omp/audit"].FilePath)
	assert.Equal(t, filepath.Join(projOmp, "extensions", "checks", "src", "main.ts"), exts["project-omp/main"].FilePath)
	assert.Equal(t, filepath.Join(projOmp, "extra", "more.ts"), exts["project-omp/more"].FilePath, "settings.json extensions entry")
	mine := exts["user-omp/mine"]
	assert.Equal(t, "user", mine.Scope)
	assert.False(t, mine.NoTrustStep)

	require.Len(t, inv.Rules, 2)
	assert.Equal(t, "legacy", inv.Rules[0].Name)
	assert.Equal(t, RuleFile{Name: "style", Description: "House style", Provider: providerOmp, Source: sourceOmpProject,
		FilePath: filepath.Join(projOmp, "rules", "style.md"), ApproxTokens: inv.Rules[1].ApproxTokens}, inv.Rules[1])

	prompts := ompOnly(inv.Prompts, func(p Prompt) string { return p.Provider })
	require.Len(t, prompts, 2)
	assert.Equal(t, "plain", prompts[0].Name)
	assert.Equal(t, "Review the diff", prompts[1].Description)
	assert.Equal(t, sourceOmpProject, prompts[1].Source)

	var templates []string
	for _, d := range inv.Instructions {
		if d.Name == "SYSTEM_TEMPLATE.md" {
			templates = append(templates, d.Scope)
		}
	}
	assert.Equal(t, []string{"project"}, templates, "an empty template is ignored, as omp does")

	// Only names, paths and frontmatter reach the inventory.
	dump, err := json.Marshal(inv)
	require.NoError(t, err)
	assert.NotContains(t, string(dump), "sk-tool-secret")
	assert.NotContains(t, string(dump), "sk-settings-secret")

	// The new files are watched.
	assert.Contains(t, inv.WatchDirs, filepath.Join(projOmp, "tools"))
	assert.Contains(t, inv.WatchDirs, filepath.Join(projOmp, "extensions"))
	assert.Contains(t, inv.WatchDirs, filepath.Join(projOmp, "settings.json"))
	assert.Contains(t, inv.WatchDirs, filepath.Join(userDir, "rules"))
}

// TestScanOmpPluginRegistries lists marketplace plugins from the user
// registry (~/.omp/plugins/installed_plugins.json) and the project's, ids
// and versions only (docs/marketplace.md "On-disk layout").
func TestScanOmpPluginRegistries(t *testing.T) {
	proj, home := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".omp", "plugins", "installed_plugins.json"), `{"version": 2, "plugins": {
		"code-review@official": [{"scope": "user", "installPath": "/cache/a", "version": "1.2.0", "installedAt": "x", "lastUpdated": "x"}],
		"off@official": [{"installPath": "/cache/b", "version": "1", "enabled": false}],
		"no-marketplace": [{"installPath": "/cache/c", "version": "1"}],
		"no-path@official": [{"version": "1"}],
		"unversioned@local": [{"installPath": "/cache/d"}]
	}}`)
	writeFile(t, filepath.Join(proj, ".omp", "plugins", "installed_plugins.json"), `{"version": 2, "plugins": {"team@internal": [{"installPath": "/cache/e", "version": "0.3.0"}]}}`)

	inv, err := Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	plugins := ompOnly(inv.Plugins, func(p Plugin) string { return p.Provider })
	require.Len(t, plugins, 3)
	assert.Equal(t, Plugin{Name: "code-review@official", Version: "1.2.0", Provider: providerOmp, Source: sourceOmpUser,
		FilePath: filepath.Join(home, ".omp", "plugins", "installed_plugins.json")}, plugins[0])
	assert.Equal(t, "unversioned@local", plugins[1].Name)
	assert.Equal(t, "unknown", plugins[1].Version)
	assert.Equal(t, Plugin{Name: "team@internal", Version: "0.3.0", Provider: providerOmp, Source: sourceOmpProject,
		FilePath: filepath.Join(proj, ".omp", "plugins", "installed_plugins.json")}, plugins[2])

	// An unreadable registry is skipped, not an error.
	writeFile(t, filepath.Join(home, ".omp", "plugins", "installed_plugins.json"), `{"plugins": []}`)
	inv, err = Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Len(t, ompOnly(inv.Plugins, func(p Plugin) string { return p.Provider }), 1)
}

// TestAnalyzeOmpProjectCode: a project-level omp extension or hook is an
// info finding (it runs in omp without a trust step); user-level ones and
// an inventory without them are not.
func TestAnalyzeOmpProjectCode(t *testing.T) {
	proj, home := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".omp", "agent", "extensions", "mine.ts"), "x")
	writeFile(t, filepath.Join(home, ".omp", "agent", "hooks", "pre", "bash.ts"), "x")
	inv, err := Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Empty(t, issuesWithID(Analyze(inv, AnalyzeInputs{}), "OMP_PROJECT_CODE"), "user-level code is the operator's own")

	writeFile(t, filepath.Join(proj, ".omp", "extensions", "guard.ts"), "x")
	writeFile(t, filepath.Join(proj, ".omp", "hooks", "pre", "bash.ts"), "x")
	inv, err = Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	found := issuesWithID(Analyze(inv, AnalyzeInputs{}), "OMP_PROJECT_CODE")
	require.Len(t, found, 1)
	assert.Equal(t, "info", found[0].Severity)
	assert.Contains(t, found[0].Title, "without a trust step")
	assert.Contains(t, found[0].Description, "1 extension module(s) and 1 hook module(s)")
	assert.Equal(t, []string{
		filepath.Join(proj, ".omp", "extensions", "guard.ts"),
		filepath.Join(proj, ".omp", "hooks", "pre", "bash.ts"),
	}, found[0].Affected)

	// A hook alone is enough.
	require.NoError(t, os.Remove(filepath.Join(proj, ".omp", "extensions", "guard.ts")))
	inv, err = Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Len(t, issuesWithID(Analyze(inv, AnalyzeInputs{}), "OMP_PROJECT_CODE"), 1)
}

func issuesWithID(issues []InventoryIssue, id string) []InventoryIssue {
	var out []InventoryIssue
	for _, is := range issues {
		if is.ID == id {
			out = append(out, is)
		}
	}
	return out
}

// TestOmpPluginRegistryWarningCarriesCause: an unreadable registry is
// skipped, but the warning says why, so a JSON syntax error can be told
// apart from a well-formed file without version/plugins. Not parallel: it
// swaps the default logger.
func TestOmpPluginRegistryWarningCarriesCause(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte(`{"version": 2, "plugins": {`), 0o644))
	plugins, err := readOmpPluginRegistry(bad, sourceOmpUser)
	require.NoError(t, err)
	assert.Empty(t, plugins)
	assert.Contains(t, buf.String(), "unexpected end of JSON input")

	buf.Reset()
	shape := filepath.Join(dir, "shape.json")
	require.NoError(t, os.WriteFile(shape, []byte(`{"plugins": {}}`), 0o644))
	plugins, err = readOmpPluginRegistry(shape, sourceOmpUser)
	require.NoError(t, err)
	assert.Empty(t, plugins)
	assert.Contains(t, buf.String(), "missing version or plugins")
}
