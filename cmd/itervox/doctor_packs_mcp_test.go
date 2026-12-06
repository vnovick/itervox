package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/packs"
)

const mcpPackManifest = `{
  "schema": 1, "name": "acme/mcpy", "version": "0.1.0", "license": "MIT", "itervox": ">=0.1.0",
  "backends": {"claude": "native", "cursor": "native", "omp": "native"},
  "provides": {
    "profiles": {"worker": {"soul_file": "S.md", "instructions_file": "I.md"}},
    "mcp": "mcp.jsonc"
  }
}`

// TestDoctorReportsPackMCPDelivery (packs §5.3): doctor names every place
// a pack's MCP servers cannot be delivered — a listed backend with no route
// (omp), Cursor CLI with the repository's own .cursor/mcp.json and no
// local opt-in, and a required server variable the daemon lacks — and says
// nothing about them once the opt-in and the variable are there.
func TestDoctorReportsPackMCPDelivery(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	wf := packTestProject(t)
	src := writeTree(t, map[string]string{
		packs.ManifestFile: mcpPackManifest,
		"S.md":             "soul", "I.md": "instructions",
		"mcp.jsonc": `{"servers": {"db": {"command": "db-mcp", "env": ["DB_TOKEN", "DB_OPT?"]}}}`,
	})
	s, err := packs.Stage(wf, src, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(filepath.Dir(wf), ".cursor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(wf), ".cursor", "mcp.json"), []byte(`{"mcpServers": {}}`), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": "acme/mcpy", "version": "^0.1"}]}`), 0o644))

	getenv := map[string]string{}
	prev := doctorPackEnv
	t.Cleanup(func() { doctorPackEnv = prev })
	doctorPackEnv = func() packs.CheckEnv {
		return packs.CheckEnv{LookPath: func(string) (string, error) { return "/bin/x", nil }, Getenv: func(k string) string { return getenv[k] }}
	}
	render := func() string {
		cfg, err := config.Load(wf)
		require.NoError(t, err)
		var b strings.Builder
		renderPacksCheck(&b, checkPacks(wf, cfg), cfg)
		return b.String()
	}
	text := render()
	assert.Contains(t, text, "WARNING: acme/mcpy@0.1.0: MCP servers are not delivered on omp (this build has no omp runner")
	assert.Contains(t, text, "the repository has its own .cursor/mcp.json: on Cursor CLI this pack's profiles are refused")
	assert.Contains(t, text, "MCP server db needs DB_TOKEN")
	assert.NotContains(t, text, "DB_OPT", "an optional variable is not required")

	getenv["DB_TOKEN"] = "x"
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"packs": [{"name": "acme/mcpy", "version": "^0.1", "cursor_approve_repo_mcps": true}]}`), 0o644))
	text = render()
	assert.NotContains(t, text, "the repository has its own .cursor/mcp.json: on Cursor CLI")
	assert.Contains(t, text, "cursor_approve_repo_mcps is on (local layer)")
	assert.NotContains(t, text, "DB_TOKEN")
}
