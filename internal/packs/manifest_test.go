package packs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestParseManifestDesignExample: the manifest of design §3 parses, every
// field lands where it belongs.
func TestParseManifestDesignExample(t *testing.T) {
	m, err := ParseManifest([]byte(designManifest), "0.3.5")
	require.NoError(t, err)
	assert.Equal(t, 1, m.Schema)
	assert.Equal(t, "acme/secfix", m.Name)
	assert.Equal(t, "secfix", m.Short())
	assert.Equal(t, "1.2.0", m.Version)
	assert.Equal(t, "Security fixer", m.Title)
	assert.Equal(t, "Fixes dependency CVEs and re-scans to prove it.", m.Description)
	assert.Equal(t, []string{"Acme <packs@acme.dev>"}, m.Authors)
	assert.Equal(t, "Apache-2.0", m.License)
	assert.Equal(t, ">=0.3.5", m.Itervox)
	assert.Len(t, m.Backends, 5)
	assert.Equal(t, SupportNative, m.Backends["omp"])
	fixer := m.Provides.Profiles["fixer"]
	assert.Equal(t, "profiles/fixer/SOUL.md", fixer.SoulFile)
	assert.Equal(t, "claude", fixer.Backend)
	assert.Equal(t, "gpt-5-codex", fixer.Models["codex"])
	assert.Equal(t, []string{"-c", `model_reasoning_effort="high"`}, fixer.Args["codex"])
	assert.Equal(t, []config.VerifyCheck{
		{Name: "rescan", Run: "osv-scanner scan --recursive .", TimeoutMs: config.DefaultVerifyTimeoutMs},
		{Name: "tests", Run: "make test", TimeoutMs: 600000},
	}, m.VerifyChecks("fixer"))
	assert.Equal(t, []string{"rescan", "tests"}, fixer.RequireEvidence)
	assert.Equal(t, []string{"sarif-reading"}, fixer.Skills)
	assert.Equal(t, []string{"reviewer"}, m.Provides.ReviewerChain)
	assert.Equal(t, []string{"playbooks/dependency-cve.md"}, m.Provides.Playbooks)
	assert.Equal(t, "rules.json", m.Provides.Rules)
	assert.Equal(t, []string{"skills/sarif-reading"}, m.Provides.Skills)
	assert.Equal(t, "mcp.jsonc", m.Provides.MCP)
	assert.Equal(t, "automations.jsonc", m.Provides.Automations)
	assert.Equal(t, "evals/", m.Provides.Evals)
	assert.Equal(t, []string{"semgrep", "osv-scanner"}, m.Requires.Tools)
	assert.Equal(t, []string{"SNYK_TOKEN?"}, m.Requires.Env)
	assert.Equal(t, []string{"github", "linear", "local"}, m.Requires.Tracker)
	p := m.Permissions
	assert.Equal(t, "process", p.Isolation)
	assert.Equal(t, "allowlist", p.Egress)
	assert.Equal(t, []string{"registry.npmjs.org", "pypi.org", "api.osv.dev"}, p.EgressAllow)
	require.NotNil(t, p.EgressDefaults)
	assert.True(t, *p.EgressDefaults)
	assert.Equal(t, "daemon", p.Push)
	assert.Equal(t, "sandbox", p.PermissionMode)
	assert.Equal(t, []string{".github/**", "**/auth/**"}, p.Lanes.Human)
	assert.Equal(t, []string{"comment", "move_state"}, p.AllowedActions)
}

// TestParseManifestRejects: every manifest rule of design §2/§3/§9/§10
// that needs no files refuses a manifest that breaks it.
func TestParseManifestRejects(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"unknown top key", `"title":`, `"titel": "x", "title":`, `unknown key "titel"`},
		{"schema 2", `"schema": 1`, `"schema": 2`, "schema must be 1"},
		{"schema missing", `"schema": 1,`, ``, `"schema" is required`},
		{"name without publisher", `"name": "acme/secfix"`, `"name": "secfix"`, "does not match"},
		{"uppercase name", `"name": "acme/secfix"`, `"name": "Acme/secfix"`, "does not match"},
		{"version not semver", `"version": "1.2.0"`, `"version": "1.2"`, "not a semantic version"},
		{"license not SPDX", `"license": "Apache-2.0"`, `"license": "Apache 2.0 or later"`, "not an SPDX expression"},
		{"license missing", `"license": "Apache-2.0",`, ``, `"license" is required`},
		{"itervox range bad", `"itervox": ">=0.3.5"`, `"itervox": ">=zero"`, "itervox:"},
		{"daemon too old", `"itervox": ">=0.3.5"`, `"itervox": ">=9.0.0"`, "incompatible daemon version"},
		{"unknown backend", `"claude":   "native"`, `"claude": "native", "gemini": "native"`, `key "gemini"`},
		{"bad support level", `"codex":    "native"`, `"codex": "partial"`, "not one of native, inlined"},
		{"no backends", "\"claude\":   \"native\",\n    \"codex\":    \"native\",\n    \"cursor\":   \"native\",\n    \"opencode\": \"native\",\n    \"omp\":      \"native\"", "", "name at least one supported backend"},
		{"inline prompt", `"soul_file": "profiles/reviewer/SOUL.md",`, `"prompt": "be nice", "soul_file": "profiles/reviewer/SOUL.md",`, "inline prompts are rejected"},
		{"inline soul", `"soul_file": "profiles/reviewer/SOUL.md",`, `"soul": "be nice", "soul_file": "profiles/reviewer/SOUL.md",`, "inline prompts are rejected"},
		{"profile without soul", `"soul_file": "profiles/reviewer/SOUL.md",`, ``, `"soul_file" is required`},
		{"profile backend unlisted", "\"claude\":   \"native\",\n", "", `backend: "claude" is not listed in backends`},
		{"unknown profile key", `"backend": "claude",`, `"backend": "claude", "x": 1,`, `unknown key "x"`},
		{"models backend unlisted", "\"opencode\": \"native\",\n", "", "models.opencode: the backend is not listed"},
		{"skills not provided", `"skills": ["sarif-reading"]`, `"skills": ["other"]`, "not one of provides.skills"},
		{"reviewer chain unknown", `"reviewer_chain": ["reviewer"]`, `"reviewer_chain": ["nobody"]`, "not one of provides.profiles"},
		{"verify ci reserved", `{ "name": "rescan",`, `{ "name": "ci",`, "reserved"},
		{"verify no run", `"run": "make test", "timeout_ms": 600000`, `"timeout_ms": 600000`, `"run" is required`},
		{"verify timeout zero", `"timeout_ms": 600000`, `"timeout_ms": 0`, "below the minimum"},
		{"require_evidence bad", `"require_evidence": ["rescan", "tests"]`, `"require_evidence": ["Re Scan"]`, "does not match"},
		{"env value", `"env": ["SNYK_TOKEN?"]`, `"env": ["SNYK_TOKEN=abc"]`, "does not match"},
		{"tracker unknown", `"tracker": ["github", "linear", "local"]`, `"tracker": ["jira"]`, "not one of"},
		{"isolation unknown", `"isolation": "process"`, `"isolation": "vm"`, "not one of none, process"},
		{"push unknown", `"push": "daemon"`, `"push": "nobody"`, "not one of agent, daemon"},
		{"permission mode unknown", `"permission_mode": "sandbox"`, `"permission_mode": "yolo"`, "not one of bypass, sandbox"},
		{"egress host bad", `"pypi.org"`, `"https://pypi.org/"`, "not a host"},
		{"egress allow without allowlist", `"egress": "allowlist"`, `"egress": "off"`, "needs egress: allowlist"},
		{"egress allowlist without process isolation", `"isolation": "process"`, `"isolation": "none"`, `permissions.egress "allowlist" needs isolation: process`},
		{"egress wildcard on a top-level domain", `"pypi.org"`, `"*.org"`, "permissions.egress_allow[1]"},
		{"lane exclusion", `"lanes": { "human": [".github/**"`, `"lanes": { "human": ["!.github/**"`, "cannot exclude"},
		{"unknown action", `"allowed_actions": ["comment", "move_state"]`, `"allowed_actions": ["deploy"]`, "deploy not supported"},
		{"inline secret", `"title": "Security fixer",`, `"title": "Security fixer", "x_api_key": "abc",`, `x_api_key: a secret is a $VAR reference`},
		{"secret key holding a reference", `"title": "Security fixer",`, `"title": "Security fixer", "x_api_key": "$X_KEY",`, `unknown key "x_api_key"`},
		{"credential in a string", `"description": "Fixes dependency CVEs and re-scans to prove it."`, `"description": "token ghp_0123456789abcdefghijABCDEFGHIJ0123456789"`, "looks like a credential"},
		{"hooks refused", `"title":`, `"hooks": {"pre_push": "x"}, "title":`, `unknown key "hooks"`},
		{"float schema", `"schema": 1`, `"schema": 1.5`, "whole number"},
		{"not jsonc", `"schema": 1,`, `"schema": 1,,`, ManifestFile},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := withManifest(t, c.old, c.new)
			_, err := ParseManifest([]byte(files[ManifestFile]), "0.3.5")
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

// TestParseManifestRejectsArgsForUnlistedBackend: args on a backend the
// pack does not list is refused by the args check itself. The fixer's
// models name every backend but omp, so args on omp with omp unlisted
// reaches it (a codex case would be answered by the models check, which
// runs first).
func TestParseManifestRejectsArgsForUnlistedBackend(t *testing.T) {
	files := withManifest(t, `"args": { "codex":`, `"args": { "omp":`)
	src := files[ManifestFile]
	unlisted := strings.Replace(src, "\"opencode\": \"native\",\n    \"omp\":      \"native\"\n  },", "\"opencode\": \"native\"\n  },", 1)
	require.NotEqual(t, src, unlisted, "the fixture's backends block changed")
	_, err := ParseManifest([]byte(unlisted), "0.3.5")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provides.profiles.fixer.args.omp: the backend is not listed in backends")
	_, err = ParseManifest([]byte(src), "0.3.5")
	assert.NoError(t, err, "args on a listed backend is accepted")
}

// TestParseManifestSecretKeyNeedsEnvReference: a key naming a secret holds a
// $VAR reference only (design §10) — checked on the generic value, before
// the shape, so the message is about the secret.
func TestParseManifestSecretKeyNeedsEnvReference(t *testing.T) {
	// S8: through ParseManifest itself, so the order is what is tested.
	files := withManifest(t, `"title": "Security fixer",`, `"title": "Security fixer", "api_token": "s3cr3tvalue",`)
	_, err := ParseManifest([]byte(files[ManifestFile]), "0.3.5")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_token: a secret is a $VAR reference")
	assert.NotContains(t, err.Error(), "unknown key")
	assert.NotContains(t, err.Error(), "s3cr3tvalue")

	err = checkSecrets(map[string]any{"servers": map[string]any{"x": map[string]any{"api_key": "s3cr3tvalue"}}}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "servers.x.api_key: a secret is a $VAR reference")
	assert.NotContains(t, err.Error(), "s3cr3tvalue")
	assert.NoError(t, checkSecrets(map[string]any{"api_key": "$OSV_TOKEN"}, ""))
}

// TestParseManifestDevDaemonSkipsVersionCheck: a development build has no
// version to check the range against.
func TestParseManifestDevDaemonSkipsVersionCheck(t *testing.T) {
	files := withManifest(t, `"itervox": ">=0.3.5"`, `"itervox": ">=9.0.0"`)
	_, err := ParseManifest([]byte(files[ManifestFile]), "dev")
	assert.NoError(t, err)
	_, err = ParseManifest([]byte(files[ManifestFile]), "9.0.0-rc.1")
	assert.NoError(t, err, "a pre-release of 9.0.0 is checked as 9.0.0")
}

func TestValidateLicense(t *testing.T) {
	for _, ok := range []string{"MIT", "Apache-2.0", "MIT OR Apache-2.0", "(MIT AND BSD-3-Clause)", "GPL-2.0-or-later WITH Classpath-exception-2.0", "LicenseRef-acme"} {
		assert.NoError(t, validateLicense(ok), ok)
	}
	for _, bad := range []string{"", "MIT OR", "AND MIT", "(MIT", "MIT)", "MIT Apache-2.0", "MIT/Apache"} {
		assert.Error(t, validateLicense(bad), bad)
	}
}
