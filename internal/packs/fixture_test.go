package packs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// designManifest is the manifest example of docs/design/packs.md §3, with
// files for every path it names.
const designManifest = `{
  "$schema": "https://itervox.dev/schema/pack.schema.json",
  "schema": 1,
  "name": "acme/secfix",            // publisher/name: lowercase [a-z0-9-]
  "version": "1.2.0",               // semver
  "title": "Security fixer",
  "description": "Fixes dependency CVEs and re-scans to prove it.",
  "authors": ["Acme <packs@acme.dev>"],
  "license": "Apache-2.0",          // SPDX id
  "itervox": ">=0.3.5",             // compatible daemon versions
  "backends": {
    "claude":   "native",
    "codex":    "native",
    "cursor":   "native",
    "opencode": "native",
    "omp":      "native"
  },
  "provides": {
    "profiles": {
      "fixer": {
        "soul_file": "profiles/fixer/SOUL.md",
        "instructions_file": "profiles/fixer/INSTRUCTIONS.md",
        "backend": "claude",
        "models": {
          "claude": "sonnet",
          "codex": "gpt-5-codex",
          "cursor": "auto",
          "opencode": "anthropic/claude-sonnet"
        },
        "args": { "codex": ["-c", "model_reasoning_effort=\"high\""] },
        "verify": [
          { "name": "rescan", "run": "osv-scanner scan --recursive ." },
          { "name": "tests",  "run": "make test", "timeout_ms": 600000 }
        ],
        "require_evidence": ["rescan", "tests"],
        "skills": ["sarif-reading"]
      },
      "reviewer": {
        "soul_file": "profiles/reviewer/SOUL.md",
        "instructions_file": "profiles/reviewer/INSTRUCTIONS.md"
      }
    },
    "reviewer_chain": ["reviewer"],
    "playbooks": ["playbooks/dependency-cve.md"],
    "rules": "rules.json",
    "skills": ["skills/sarif-reading"],
    "mcp": "mcp.jsonc",
    "automations": "automations.jsonc",
    "evals": "evals/"
  },
  "requires": {
    "tools": ["semgrep", "osv-scanner"],
    "env": ["SNYK_TOKEN?"],
    "tracker": ["github", "linear", "local"]
  },
  "permissions": {
    "isolation": "process",
    "egress": "allowlist",
    "egress_allow": ["registry.npmjs.org", "pypi.org", "api.osv.dev"],
    "egress_defaults": true,
    "push": "daemon",
    "permission_mode": "sandbox",
    "lanes": { "human": [".github/**", "**/auth/**"] },
    "allowed_actions": ["comment", "move_state"]
  }
}
`

// designPackFiles are the files of the design example pack.
func designPackFiles() map[string]string {
	return map[string]string{
		ManifestFile:                        designManifest,
		"profiles/fixer/SOUL.md":            "You fix dependency CVEs.",
		"profiles/fixer/INSTRUCTIONS.md":    "Upgrade, re-scan, prove it.",
		"profiles/reviewer/SOUL.md":         "You review security fixes.",
		"profiles/reviewer/INSTRUCTIONS.md": "Check the re-scan evidence.",
		"playbooks/dependency-cve.md":       "---\ndescription: Fix a CVE.\nkeywords: [cve, vulnerability]\nrequire_evidence: [rescan]\n---\nUpgrade the package, then re-scan.\n",
		"rules.json":                        `{"rules": [{"id": "no-downgrade", "severity": "must", "text": "Never downgrade a dependency.", "scope": {"profiles": ["fixer"]}}]}`,
		"skills/sarif-reading/SKILL.md":     "---\nname: sarif-reading\ndescription: Read SARIF.\n---\nRead the SARIF file.\n",
		"mcp.jsonc":                         `{ "servers": { "osv": { "command": "osv-mcp", "args": ["--stdio"], "env": ["OSV_TOKEN?"] } } }`,
		"automations.jsonc":                 `[]`,
		"evals/README.md":                   "Eval scenarios.",
		"README.md":                         "# acme/secfix",
		"LICENSE":                           "Apache-2.0",
	}
}

// writePack writes files into a new directory and returns it.
func writePack(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, files)
	return dir
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
}

// withManifest returns the design pack files with the manifest edited by
// replacing old with new (old must occur).
func withManifest(t *testing.T, old, new string) map[string]string {
	t.Helper()
	files := designPackFiles()
	require.Contains(t, files[ManifestFile], old)
	files[ManifestFile] = strings.Replace(files[ManifestFile], old, new, 1)
	return files
}

// testProject writes a minimal schema-2 WORKFLOW.md (memory tracker,
// worktree mode: pack profiles default to isolation: process, which
// directory mode refuses) and returns its path.
func testProject(t *testing.T, frontExtra string) string {
	t.Helper()
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nworkspace:\n  worktree: true\n"+frontExtra+"---\nDo {{ issue.title }}\n"), 0o644))
	return wf
}

// writeSettings writes a settings layer file of a project.
func writeSettings(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// installFixture stages and commits the files as a pack of the project.
func installFixture(t *testing.T, wf string, files map[string]string) LockEntry {
	t.Helper()
	s, err := Stage(wf, writePack(t, files), "0.3.5")
	require.NoError(t, err)
	defer s.Cleanup()
	e, err := s.Commit(wf)
	require.NoError(t, err)
	return e
}

// mustInstallDir is InstallDir for a name and version a test knows are valid.
func mustInstallDir(t *testing.T, wf, name, version string) string {
	t.Helper()
	dir, err := InstallDir(wf, name, version)
	require.NoError(t, err)
	return dir
}
