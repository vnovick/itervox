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
// a pack's MCP servers cannot be delivered — Cursor CLI with the
// repository's own .cursor/mcp.json and no local opt-in, and a required
// server variable the daemon lacks — and says nothing about them once the
// opt-in and the variable are there. omp, listed too, has a route (the
// worktree's .omp/mcp.json), so doctor raises nothing about it.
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
		return packs.CheckEnv{LookPath: func(string) (string, error) { return "/bin/x", nil }, LookupEnv: func(k string) (string, bool) { v, ok := getenv[k]; return v, ok }}
	}
	render := func() string {
		cfg, err := config.Load(wf)
		require.NoError(t, err)
		var b strings.Builder
		renderPacksCheck(&b, checkPacks(wf, cfg), cfg)
		return b.String()
	}
	text := render()
	assert.NotContains(t, text, "MCP servers are not delivered on omp", "omp has an MCP route")
	assert.Contains(t, text, "on Cursor CLI a run of this pack's profiles is refused: no MCP delivery route on cursor: the repository has its own .cursor/mcp.json")
	assert.Contains(t, text, "MCP server db needs DB_TOKEN")
	assert.NotContains(t, text, "DB_OPT", "an optional variable is not required")

	// Set but empty is set, as at run time (os.LookupEnv): no refusal.
	getenv["DB_TOKEN"] = ""
	assert.NotContains(t, render(), "DB_TOKEN")

	getenv["DB_TOKEN"] = "x"
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"packs": [{"name": "acme/mcpy", "version": "^0.1", "cursor_approve_repo_mcps": true}]}`), 0o644))
	text = render()
	// S1: the warning doctor would print, word for word.
	assert.NotContains(t, text, "on Cursor CLI a run of this pack's profiles is refused")
	assert.NotContains(t, text, "the repository has its own .cursor/mcp.json")
	assert.Contains(t, text, "cursor_approve_repo_mcps is on (local layer)")
	assert.NotContains(t, text, "DB_TOKEN")

	// A .cursor/mcp.json that is not a regular file refuses the run even
	// with the opt-in (the run's rule): doctor says so too.
	require.NoError(t, os.Remove(filepath.Join(filepath.Dir(wf), ".cursor", "mcp.json")))
	require.NoError(t, os.Mkdir(filepath.Join(filepath.Dir(wf), ".cursor", "mcp.json"), 0o755))
	assert.Contains(t, render(), ".cursor/mcp.json in the worktree is not a regular file")
}

// TestDoctorReportsPackMCPVariablesAPushDaemonRunLacks: a run of a push:
// daemon profile loses forge credentials (guardrails.PatchOutUnset), so an
// MCP server needing GITHUB_TOKEN is refused there although the daemon has
// it; doctor says so, as the run's own rule does.
func TestDoctorReportsPackMCPVariablesAPushDaemonRunLacks(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	wf := packTestProject(t)
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nguardrails:\n  enabled: true\nagent:\n  push: daemon\n---\nDo it\n"), 0o644))
	src := writeTree(t, map[string]string{
		packs.ManifestFile: strings.Replace(mcpPackManifest, `"backends": {"claude": "native", "cursor": "native", "omp": "native"}`, `"backends": {"claude": "native"}`, 1),
		"S.md":             "soul", "I.md": "instructions",
		"mcp.jsonc": `{"servers": {"gh": {"command": "gh-mcp", "env": ["GITHUB_TOKEN"]}}}`,
	})
	s, err := packs.Stage(wf, src, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": "acme/mcpy", "version": "^0.1"}]}`), 0o644))
	prev := doctorPackEnv
	t.Cleanup(func() { doctorPackEnv = prev })
	doctorPackEnv = func() packs.CheckEnv {
		return packs.CheckEnv{LookPath: func(string) (string, error) { return "/bin/x", nil }, LookupEnv: func(k string) (string, bool) { return "x", k == "GITHUB_TOKEN" }}
	}
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	var b strings.Builder
	renderPacksCheck(&b, checkPacks(wf, cfg), cfg)
	assert.Contains(t, b.String(), "MCP server gh needs GITHUB_TOKEN, which a run of mcpy.worker does not get (push: daemon removes forge and tracker credentials)")
}

// TestDoctorPackMCPFollowsTheWorkersProfileRule (C19): a project profile
// shadowing the pack profile gets no MCP servers at run time
// (orchestrator.PackDeliveredTo), so doctor predicts no refusal for it:
// no missing-variable warning, and no pack-wide delivery warning when no
// profile of the pack gets the servers.
func TestDoctorPackMCPFollowsTheWorkersProfileRule(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	wf := packTestProject(t)
	src := writeTree(t, map[string]string{
		packs.ManifestFile: mcpPackManifest,
		"S.md":             "soul", "I.md": "instructions",
		"mcp.jsonc": `{"servers": {"db": {"command": "db-mcp", "env": ["DB_TOKEN"]}}}`,
	})
	s, err := packs.Stage(wf, src, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": "acme/mcpy", "version": "^0.1"}]}`), 0o644))
	prev := doctorPackEnv
	t.Cleanup(func() { doctorPackEnv = prev })
	doctorPackEnv = func() packs.CheckEnv {
		return packs.CheckEnv{LookPath: func(string) (string, error) { return "/bin/x", nil }, LookupEnv: func(string) (string, bool) { return "", false }}
	}
	render := func() string {
		cfg, err := config.Load(wf)
		require.NoError(t, err)
		var b strings.Builder
		renderPacksCheck(&b, checkPacks(wf, cfg), cfg)
		return b.String()
	}
	require.Contains(t, render(), "MCP server db needs DB_TOKEN", "the pack profile's run is refused")

	dir := filepath.Dir(wf)
	for _, f := range []string{"s.md", "i.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644))
	}
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nagent:\n  profiles:\n    mcpy.worker:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n---\nDo it\n"), 0o644))
	text := render()
	assert.NotContains(t, text, "DB_TOKEN", "a shadowing project profile gets no MCP servers, so no refusal")
	assert.NotContains(t, text, "MCP servers are not delivered on omp", "no run of the pack gets its servers")
}
