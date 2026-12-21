package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/packs"
)

// packTestProject writes a minimal project in worktree mode: pack
// profiles default to isolation: process, which directory mode refuses.
func packTestProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nworkspace:\n  worktree: true\n---\nDo {{ issue.title }}\n"), 0o644))
	return wf
}

// mustPackInstallDir is packs.InstallDir for a valid name and version.
func mustPackInstallDir(t *testing.T, wf, name, version string) string {
	t.Helper()
	dir, err := packs.InstallDir(wf, name, version)
	require.NoError(t, err)
	return dir
}

func runPackCmd(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := packCmd(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestPackCLILifecycle: new → validate → install (review, --yes without a
// terminal) → list → enable → the pack profile loads → disable → remove.
func TestPackCLILifecycle(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prevTTY, prevLook := packStdinIsTerminal, packLookPath
	t.Cleanup(func() { packStdinIsTerminal, packLookPath = prevTTY, prevLook })
	packStdinIsTerminal = func() bool { return false }
	packLookPath = func(string) (string, error) { return "", errors.New("not found") }

	wf := packTestProject(t)
	src := filepath.Join(t.TempDir(), "mypack")
	code, out, errOut := runPackCmd(t, "", "new", src, "--name", "acme/starter")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Wrote a starter pack acme/starter")

	code, out, errOut = runPackCmd(t, "", "validate", src)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "acme/starter@0.1.0 is valid")

	// Without a terminal, install needs --yes, and installs nothing.
	code, out, errOut = runPackCmd(t, "", "install", src, "--workflow", wf)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "--yes is required without a terminal")
	assert.Contains(t, out, "Permissions envelope")
	assert.Contains(t, out, "isolation: process")
	assert.Contains(t, out, "push: daemon")
	_, err := os.Stat(mustPackInstallDir(t, wf, "acme/starter", "0.1.0"))
	assert.True(t, errors.Is(err, os.ErrNotExist))

	// At a terminal, "n" declines.
	packStdinIsTerminal = func() bool { return true }
	code, out, _ = runPackCmd(t, "n\n", "install", src, "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "Not installed.")

	code, out, errOut = runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Installed acme/starter@0.1.0")
	gi, err := os.ReadFile(filepath.Join(filepath.Dir(wf), ".itervox", ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(gi), "!/packs.lock.json")

	code, out, _ = runPackCmd(t, "", "list", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "acme/starter@0.1.0\tinstalled")

	code, out, errOut = runPackCmd(t, "", "enable", "acme/starter", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Enabled acme/starter (^0.1.0)")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	prof, ok := cfg.Agent.Profiles["starter.worker"]
	require.True(t, ok)
	assert.Equal(t, "acme/starter@0.1.0", prof.Pack)

	code, out, _ = runPackCmd(t, "", "list", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "enabled (^0.1.0)")

	// An enabled version is not removed.
	code, _, errOut = runPackCmd(t, "", "remove", "acme/starter@0.1.0", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "disable acme/starter")

	code, _, errOut = runPackCmd(t, "", "disable", "acme/starter", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.Packs)

	code, out, errOut = runPackCmd(t, "", "remove", "acme/starter@0.1.0", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Removed acme/starter@0.1.0")
}

// TestPackEnableIsUndoneWhenTheWorkflowDoesNotLoad: enabling a pack whose
// envelope the project loosens leaves the settings file as it was.
func TestPackEnableIsUndoneWhenTheWorkflowDoesNotLoad(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prevTTY := packStdinIsTerminal
	t.Cleanup(func() { packStdinIsTerminal = prevTTY })
	packStdinIsTerminal = func() bool { return false }
	wf := packTestProject(t)
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nworkspace:\n  worktree: true\nguardrails:\n  enabled: false\n---\nDo it\n"), 0o644))
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	code, _, errOut := runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runPackCmd(t, "", "enable", "acme/starter", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "does not load with this change")
	assert.Contains(t, errOut, "guardrails.enabled")
	_, err := os.Stat(config.ProjectSettingsPath(wf))
	assert.True(t, errors.Is(err, os.ErrNotExist), "the settings file it created is removed again")
}

// TestDoctorReportsPackLockMismatch: doctor names a pack whose files no
// longer match the lock, and fails.
func TestDoctorReportsPackLockMismatch(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	wf := packTestProject(t)
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	s, err := packs.Stage(wf, src, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": "acme/starter", "version": "^0.1"}]}`), 0o644))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, checkPacks(wf, cfg), "a clean pack has nothing to report")

	soul := filepath.Join(mustPackInstallDir(t, wf, "acme/starter", "0.1.0"), "profiles", "worker", "SOUL.md")
	require.NoError(t, os.WriteFile(soul, []byte("changed"), 0o644))
	_, err = config.Load(wf)
	require.Error(t, err, "the daemon refuses the pack")
	findings := checkPacks(wf, nil)
	require.True(t, packs.HasErrors(findings))
	var b strings.Builder
	renderPacksCheck(&b, findings, nil)
	assert.Contains(t, b.String(), "ERROR: acme/starter: lock mismatch")
	assert.Contains(t, b.String(), "profiles/worker/SOUL.md")
	assert.Equal(t, 1, doctorExitCode(DoctorReport{SchemaPassed: true, Packs: findings}))
}

// TestDoctorShowsOverrideAndMissingTools: an override_permissions loosening,
// a missing tool and an unlisted backend are reported.
func TestDoctorShowsOverrideAndMissingTools(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prev := doctorPackEnv
	t.Cleanup(func() { doctorPackEnv = prev })
	doctorPackEnv = func() packs.CheckEnv {
		return packs.CheckEnv{LookPath: func(string) (string, error) { return "", errors.New("no") }, LookupEnv: func(string) (string, bool) { return "", false }}
	}
	wf := packTestProject(t)
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nagent:\n  profiles:\n    starter.worker:\n      command: opencode\n      soul_file: s.md\n      instructions_file: i.md\n      isolation: none\n---\nDo it\n"), 0o644))
	for _, f := range []string{"s.md", "i.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(wf), f), []byte("x"), 0o644))
	}
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	manifest := filepath.Join(src, packs.ManifestFile)
	raw, err := os.ReadFile(manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifest, []byte(strings.Replace(string(raw), `"tools": []`, `"tools": ["semgrep"]`, 1)), 0o644))
	s, err := packs.Stage(wf, src, "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"packs": [{"name": "acme/starter", "version": "^0.1", "override_permissions": true}]}`), 0o644))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	findings := checkPacks(wf, cfg)
	var b strings.Builder
	renderPacksCheck(&b, findings, cfg)
	text := b.String()
	assert.Contains(t, text, "enabled: acme/starter@0.1.0 (override_permissions)")
	assert.Contains(t, text, `required tool "semgrep" is not on PATH`)
	assert.Contains(t, text, "loosened envelope (override_permissions, local layer): starter.worker: isolation:")
	assert.Contains(t, text, "profile starter.worker runs on backend opencode, which the pack does not support")
	assert.False(t, packs.HasErrors(findings))
}

// TestPackProfilesStayOutOfWorkflow: a dashboard save never writes a pack
// profile into WORKFLOW.md, and a pack profile cannot be edited there.
func TestPackProfilesStayOutOfWorkflow(t *testing.T) {
	profiles := map[string]config.AgentProfile{
		"coder":        {Command: "claude"},
		"secfix.fixer": {Command: "claude", Pack: "acme/secfix@1.2.0"},
	}
	entries := profilesToEntries(profiles)
	assert.Contains(t, entries, "coder")
	assert.NotContains(t, entries, "secfix.fixer")
	assert.Nil(t, profilesToEntries(map[string]config.AgentProfile{"secfix.fixer": profiles["secfix.fixer"]}))

	err := refusePackProfileEdit(profiles, "secfix.fixer", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "comes from the pack acme/secfix@1.2.0")
	assert.NoError(t, refusePackProfileEdit(profiles, "coder", ""))
	assert.Error(t, refusePackProfileEdit(profiles, "renamed", "secfix.fixer"), "renaming a pack profile is an edit")
}

// TestInitGitignoreCarvesOutPacks: init / init --update keep installed packs
// and their lock committable.
func TestInitGitignoreCarvesOutPacks(t *testing.T) {
	project := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(project, ".gitignore"), []byte(".itervox/\n"), 0o644))
	require.NoError(t, patchRootGitignoreForAgents(project))
	gi, err := os.ReadFile(filepath.Join(project, ".gitignore"))
	require.NoError(t, err)
	lines := strings.Split(string(gi), "\n")
	for _, want := range []string{"!.itervox/packs/", "!.itervox/packs/**", "!.itervox/packs.lock.json"} {
		assert.Contains(t, lines, want)
	}
	itervoxDir := filepath.Join(project, ".itervox")
	require.NoError(t, ensureItervoxGitignore(itervoxDir))
	inner, err := os.ReadFile(filepath.Join(itervoxDir, ".gitignore"))
	require.NoError(t, err)
	innerLines := strings.Split(string(inner), "\n")
	assert.Contains(t, innerLines, "!/packs.lock.json")
	assert.Greater(t, indexOf(innerLines, "!/packs.lock.json"), indexOf(innerLines, "/*.json"), "the negation follows /*.json")
	assert.Contains(t, innerLines, "/packs/.staging-*/")
}

func indexOf(lines []string, s string) int {
	for i, l := range lines {
		if l == s {
			return i
		}
	}
	return -1
}

// TestPackInstallReviewShowsWhatThePackAsksFor: the install review lists
// the envelope, the exact verify commands, the MCP servers and the tools
// (with whether each is on PATH).
func TestPackInstallReviewShowsWhatThePackAsksFor(t *testing.T) {
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	manifest := filepath.Join(src, packs.ManifestFile)
	raw, err := os.ReadFile(manifest)
	require.NoError(t, err)
	text := strings.NewReplacer(
		`"instructions_file": "profiles/worker/INSTRUCTIONS.md"`, `"instructions_file": "profiles/worker/INSTRUCTIONS.md", "verify": [{"name": "tests", "run": "make test"}]`,
		`"rules": "rules.json"`, `"rules": "rules.json", "mcp": "mcp.jsonc"`,
		`"tools": []`, `"tools": ["semgrep", "git"]`,
	).Replace(string(raw))
	require.NoError(t, os.WriteFile(manifest, []byte(text), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "mcp.jsonc"), []byte(`{"servers": {"osv": {"command": "osv-mcp", "args": ["--stdio"], "env": ["OSV_TOKEN?"]}}}`), 0o644))
	p, err := packs.ValidateDir(src, "0.3.5")
	require.NoError(t, err)
	review := renderPackReview(p, func(name string) (string, error) {
		if name == "git" {
			return "/usr/bin/git", nil
		}
		return "", errors.New("no")
	})
	for _, want := range []string{
		"Pack acme/starter@0.1.0",
		"Permissions envelope", "isolation: process", "push: daemon", "permission_mode: sandbox",
		"starter.worker", "verify tests: make test (timeout 600000 ms)",
		"MCP servers:", "osv: osv-mcp --stdio (env: OSV_TOKEN?)",
		"tool semgrep (NOT on PATH)", "tool git (found)",
	} {
		assert.Contains(t, review, want)
	}
}

// TestPackEnableLocalStartsFromTheProjectList: a local packs list replaces
// the project's whole, so the first local edit starts from the project's
// list instead of dropping its packs.
func TestPackEnableLocalStartsFromTheProjectList(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prevTTY := packStdinIsTerminal
	t.Cleanup(func() { packStdinIsTerminal = prevTTY })
	packStdinIsTerminal = func() bool { return false }
	wf := packTestProject(t)
	for _, name := range []string{"acme/one", "acme/two"} {
		src := filepath.Join(t.TempDir(), "p")
		require.NoError(t, packs.New(src, name))
		code, _, errOut := runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
		require.Equal(t, 0, code, errOut)
	}
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	code, out, errOut := runPackCmd(t, "", "enable", "acme/two", "--local", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "starting from the project's")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	var names []string
	for _, p := range cfg.Packs {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"acme/one", "acme/two"}, names, "the project's pack stays enabled")
	assert.Equal(t, config.LayerLocal, cfg.PacksLayer)
}
