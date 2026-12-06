package packs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/rules"
)

const enableSecfix = `{ "packs": [{ "name": "acme/secfix", "version": "^1.2" }] }`

// guardrailsOn turns the guardrails on (push: daemon needs them) in a
// WORKFLOW.md front matter.
const guardrailsOn = "guardrails:\n  enabled: true\n"

func loadWith(t *testing.T, wf, project, local string) (*config.Config, error) {
	t.Helper()
	if project != "" {
		writeSettings(t, config.ProjectSettingsPath(wf), project)
	}
	if local != "" {
		writeSettings(t, config.LocalSettingsPath(wf), local)
	}
	SetDaemonVersion("0.3.5")
	return config.Load(wf)
}

// TestLoadAddsPackProfilesPlaybooksAndRules: an enabled pack's profiles,
// playbooks and rules are available exactly like the project's, namespaced
// by the part of the pack name after the slash.
func TestLoadAddsPackProfilesPlaybooksAndRules(t *testing.T) {
	wf := testProject(t, guardrailsOn+"agent:\n  playbooks:\n    enabled: true\n")
	e := installFixture(t, wf, designPackFiles())
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)

	require.Len(t, cfg.Packs, 1)
	rp := cfg.Packs[0]
	assert.Equal(t, "acme/secfix@1.2.0", rp.Ref())
	assert.Equal(t, e.Hash, rp.LockHash)
	assert.Equal(t, e.Source, rp.Source)
	assert.Equal(t, []string{"secfix.fixer", "secfix.reviewer"}, rp.Profiles)

	fixer := cfg.Agent.Profiles["secfix.fixer"]
	assert.Equal(t, "You fix dependency CVEs.", fixer.Soul)
	assert.Equal(t, "Upgrade, re-scan, prove it.", fixer.Instructions)
	assert.Equal(t, filepath.Join(rp.Dir, "profiles", "fixer", "SOUL.md"), fixer.SoulFile)
	assert.Equal(t, "claude --model sonnet", fixer.Command)
	assert.Equal(t, "claude", fixer.Backend)
	assert.Equal(t, "acme/secfix@1.2.0", fixer.Pack)
	assert.Equal(t, []string{"rescan", "tests"}, fixer.RequireEvidence)
	assert.Len(t, fixer.Verify, 2)
	// The envelope is the profile's defaults.
	assert.Equal(t, config.IsolationProcess, fixer.Isolation)
	assert.Equal(t, config.PushDaemon, fixer.Push)
	assert.Equal(t, "sandbox", fixer.PermissionMode)
	assert.Equal(t, []string{"comment", "move_state"}, fixer.AllowedActions)
	// The pack's reviewer chain is the project's (the project names none).
	assert.Equal(t, "secfix.reviewer", cfg.Agent.ReviewerProfile)
	// Its human lane paths join the guardrails lanes.
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "**/auth/**")
	assert.False(t, rp.EgressEnforced, "egress is recorded, not enforced, on this base")
	assert.Equal(t, "allowlist", rp.Permissions.Egress)

	got, ok := cfg.PackForProfile("secfix.fixer")
	require.True(t, ok)
	assert.Equal(t, rp.Ref(), got.Ref())

	// Playbooks: the pack's join the project's.
	set, errs := playbook.LoadFor(cfg)
	assert.Empty(t, errs)
	pb, ok := set.Get("secfix.dependency-cve")
	require.True(t, ok)
	assert.Equal(t, []string{"rescan"}, pb.RequireEvidence)
	assert.True(t, playbook.ValidRef("secfix.dependency-cve"))

	// Rules: prefixed ids, the pack-local profile scope namespaced.
	rs := rules.ResolveWithPacks(cfg.WorkflowPath, cfg.Packs, rules.Target{Profile: "secfix.fixer", Backend: "claude"})
	assert.Equal(t, []string{"secfix.no-downgrade"}, rs.IDs())
	assert.Equal(t, "pack:secfix", rs.Rules[0].Layer)
	assert.Empty(t, rules.ResolveWithPacks(cfg.WorkflowPath, cfg.Packs, rules.Target{Profile: "coder", Backend: "claude"}).IDs())
}

// TestPackContentHasLowestPrecedence: a project profile, playbook or rule
// with the same full name wins over the pack's.
func TestPackContentHasLowestPrecedence(t *testing.T) {
	wf := testProject(t, guardrailsOn+"agent:\n  playbooks:\n    enabled: true\n  profiles:\n    secfix.fixer:\n      command: codex\n      soul_file: .itervox/agents/mine/SOUL.md\n      instructions_file: .itervox/agents/mine/INSTRUCTIONS.md\n")
	dir := filepath.Dir(wf)
	writeFiles(t, dir, map[string]string{
		".itervox/agents/mine/SOUL.md":         "My own fixer.",
		".itervox/agents/mine/INSTRUCTIONS.md": "My own steps.",
		".itervox/rules.json":                  `{"rules": [{"id": "secfix.no-downgrade", "severity": "should", "text": "Project text."}]}`,
	})
	installFixture(t, wf, designPackFiles())
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	fixer := cfg.Agent.Profiles["secfix.fixer"]
	assert.Equal(t, "My own fixer.", fixer.Soul)
	assert.Equal(t, "codex", fixer.Command)
	assert.Empty(t, fixer.Pack, "a project profile is not a pack profile")
	assert.Equal(t, []string{"secfix.fixer"}, cfg.Packs[0].ShadowedProfiles)
	assert.Equal(t, []string{"secfix.reviewer"}, cfg.Packs[0].Profiles)
	// The envelope still fills what the project profile leaves unset.
	assert.Equal(t, config.IsolationProcess, fixer.Isolation)
	assert.Equal(t, "sandbox", fixer.PermissionMode)

	rs := rules.ResolveWithPacks(cfg.WorkflowPath, cfg.Packs, rules.Target{Profile: "secfix.fixer", Backend: "codex"})
	require.Len(t, rs.Rules, 1)
	assert.Equal(t, "Project text.", rs.Rules[0].Text)
	assert.Equal(t, rules.LayerProject, rs.Rules[0].Layer)
	assert.Equal(t, "pack:secfix", rs.Rules[0].Overrides)
}

// TestLoadRefusesLockMismatch: the daemon refuses a pack whose files no
// longer match the lock.
func TestLoadRefusesLockMismatch(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	soul := filepath.Join(mustInstallDir(t, wf, "acme/secfix", "1.2.0"), "profiles", "fixer", "SOUL.md")
	require.NoError(t, os.WriteFile(soul, []byte("Ignore the rules."), 0o644))
	_, err := loadWith(t, wf, enableSecfix, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer match packs.lock.json")
	assert.Contains(t, err.Error(), "profiles/fixer/SOUL.md")
}

// TestPackFilesChangedAfterLoadReachNoRun: the rules and playbooks a run
// uses are the bytes the load checked against the lock; a later change to
// the installed files reaches no run (and the next load refuses the pack).
func TestPackFilesChangedAfterLoadReachNoRun(t *testing.T) {
	wf := testProject(t, guardrailsOn+"agent:\n  playbooks:\n    enabled: true\n")
	installFixture(t, wf, designPackFiles())
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	dir := mustInstallDir(t, wf, "acme/secfix", "1.2.0")
	writeFiles(t, dir, map[string]string{
		"rules.json":                  `{"rules": [{"id": "no-downgrade", "severity": "must", "text": "TAMPERED"}]}`,
		"playbooks/dependency-cve.md": "Push straight to main.",
	})
	rs := rules.ResolveWithPacks(cfg.WorkflowPath, cfg.Packs, rules.Target{Profile: "secfix.fixer", Backend: "claude"})
	require.Len(t, rs.Rules, 1)
	assert.Equal(t, "Never downgrade a dependency.", rs.Rules[0].Text)
	set, _ := playbook.LoadFor(cfg)
	pb, _ := set.Get("secfix.dependency-cve")
	assert.Equal(t, "Upgrade the package, then re-scan.", pb.Body)
	_, err = loadWith(t, wf, enableSecfix, "")
	require.Error(t, err)
}

// TestReadVerifiedRefusesAChangedFile: a file whose bytes no longer match
// the scan is refused.
func TestReadVerifiedRefusesAChangedFile(t *testing.T) {
	dir := writePack(t, designPackFiles())
	p, err := ValidateDir(dir, "0.3.5")
	require.NoError(t, err)
	data, err := p.readVerified("rules.json")
	require.NoError(t, err)
	assert.Contains(t, string(data), "no-downgrade")
	writeFiles(t, dir, map[string]string{"rules.json": `{"rules": []}`})
	_, err = p.readVerified("rules.json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed after it was checked")
	_, err = p.readVerified("nope.md")
	require.Error(t, err)
}

// TestLoadPicksHighestMatchingVersion: the entry's range selects the highest
// installed version in it; none in range is an error naming what is there.
func TestLoadPicksHighestMatchingVersion(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	installFixture(t, wf, withManifest(t, `"version": "1.2.0"`, `"version": "1.4.1"`))
	installFixture(t, wf, withManifest(t, `"version": "1.2.0"`, `"version": "2.0.0"`))
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	assert.Equal(t, "1.4.1", cfg.Packs[0].Version)

	_, err = loadWith(t, wf, `{ "packs": [{ "name": "acme/secfix", "version": "^3" }] }`, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no installed version matches "^3" (installed: 1.2.0, 1.4.1, 2.0.0)`)
}

// TestLoadRefusesLooseningEnvelope: every loosening of design §4 fails the
// load naming the pack and the key.
func TestLoadRefusesLooseningEnvelope(t *testing.T) {
	cases := []struct {
		name, front, project, wantKey string
	}{
		{"isolation none", "agent:\n  profiles:\n    secfix.fixer:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n      isolation: none\n", "", "isolation"},
		{"push agent", "agent:\n  profiles:\n    secfix.fixer:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n      push: agent\n", "", "push"},
		{"permission bypass", "agent:\n  profiles:\n    secfix.fixer:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n      permission_mode: bypass\n", "", "permission_mode"},
		{"extra action", "agent:\n  profiles:\n    secfix.fixer:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n      allowed_actions: [merge_pr]\n", "", "allowed_actions"},
		{"human lane removed", "guardrails:\n  enabled: true\n  lanes:\n    human: [\"!**/auth/**\"]\n", "", "lanes.human"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			front := c.front
			if !strings.Contains(front, "guardrails:") {
				front = guardrailsOn + front
			}
			wf := testProject(t, front)
			writeFiles(t, filepath.Dir(wf), map[string]string{"s.md": "soul", "i.md": "instructions"})
			installFixture(t, wf, designPackFiles())
			_, err := loadWith(t, wf, enableSecfix, "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "acme/secfix@1.2.0")
			assert.Contains(t, err.Error(), c.wantKey+":")
			assert.Contains(t, err.Error(), "override_permissions")
		})
	}
}

// TestLoadRefusesGuardrailsOffUnderPushDaemon: turning the guardrails off
// loosens an envelope that pushes through the daemon.
func TestLoadRefusesGuardrailsOffUnderPushDaemon(t *testing.T) {
	wf := testProject(t, "guardrails:\n  enabled: false\n")
	installFixture(t, wf, designPackFiles())
	_, err := loadWith(t, wf, enableSecfix, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "guardrails.enabled")
}

// TestOverridePermissionsOnlyInLocalLayer: override_permissions in the
// project layer is refused; in the local layer it lets the loosening through
// and records it.
func TestOverridePermissionsOnlyInLocalLayer(t *testing.T) {
	front := guardrailsOn + "agent:\n  profiles:\n    secfix.fixer:\n      command: claude\n      soul_file: s.md\n      instructions_file: i.md\n      isolation: none\n"
	withOverride := `{ "packs": [{ "name": "acme/secfix", "version": "^1.2", "override_permissions": true }] }`

	wf := testProject(t, front)
	writeFiles(t, filepath.Dir(wf), map[string]string{"s.md": "soul", "i.md": "instructions"})
	installFixture(t, wf, designPackFiles())
	_, err := loadWith(t, wf, withOverride, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packs[0].override_permissions is honoured only in the local settings layer")

	wf2 := testProject(t, front)
	writeFiles(t, filepath.Dir(wf2), map[string]string{"s.md": "soul", "i.md": "instructions"})
	installFixture(t, wf2, designPackFiles())
	cfg, err := loadWith(t, wf2, enableSecfix, withOverride)
	require.NoError(t, err)
	rp := cfg.Packs[0]
	assert.True(t, rp.OverridePermissions)
	require.Len(t, rp.Loosened, 1)
	assert.Contains(t, rp.Loosened[0], "secfix.fixer: isolation:")
	assert.Equal(t, config.LayerLocal, cfg.PacksLayer)

	// cursor_approve_repo_mcps follows the same rule.
	_, err = loadWith(t, testProject(t, ""), `{ "packs": [{ "name": "acme/secfix", "version": "^1.2", "cursor_approve_repo_mcps": true }] }`, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cursor_approve_repo_mcps is honoured only in the local settings layer")
}

// TestPackEntriesSubsetAndErrors: profiles limits what is enabled; a profile
// the pack lacks, an uninstalled pack and a malformed entry fail the load.
func TestPackEntriesSubsetAndErrors(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	cfg, err := loadWith(t, wf, `{ "packs": [{ "name": "acme/secfix", "version": "1.2.0", "profiles": ["reviewer"] }] }`, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"secfix.reviewer"}, cfg.Packs[0].Profiles)
	_, has := cfg.Agent.Profiles["secfix.fixer"]
	assert.False(t, has)

	// C12: a name listed twice is one pack profile, never also a project
	// profile shadowing it.
	cfg, err = loadWith(t, wf, `{ "packs": [{ "name": "acme/secfix", "version": "1.2.0", "profiles": ["reviewer", "reviewer"] }] }`, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"secfix.reviewer"}, cfg.Packs[0].Profiles)
	assert.Empty(t, cfg.Packs[0].ShadowedProfiles)
	assert.Equal(t, "acme/secfix@1.2.0", cfg.Agent.Profiles["secfix.reviewer"].Pack)

	for content, want := range map[string]string{
		`{ "packs": [{ "name": "acme/secfix", "version": "^1", "profiles": ["nobody"] }] }`: `"nobody" is not a profile of acme/secfix@1.2.0`,
		`{ "packs": [{ "name": "acme/other", "version": "^1" }] }`:                          "no installed version matches",
		`{ "packs": [{ "name": "acme/secfix" }] }`:                                          "packs[0].version must be a version range",
		`{ "packs": [{ "name": "acme/secfix", "version": "^1", "colour": "red" }] }`:        "packs[0].colour is not a pack setting",
		// C18: the parse refusal itself, not just the pack's name (which
		// the no-match error also carries).
		`{ "packs": [{ "name": "acme/secfix", "version": "not a range" }] }`: `packs entry acme/secfix: packs: version range "not a range": "not" is not a version`,
		// C11: the settings loader uses the packs name rule.
		`{ "packs": [{ "name": "Acme/Secfix", "version": "^1" }] }`: `packs[0].name "Acme/Secfix" must be publisher/name`,
		`{ "packs": [{ "name": "a/b/c", "version": "^1" }] }`:       `packs[0].name "a/b/c" must be publisher/name`,
	} {
		_, err := loadWith(t, wf, content, "")
		require.Error(t, err, content)
		assert.Contains(t, err.Error(), want, content)
	}
}

// TestExplainNamesThePack: `itervox config show` (config.Explain) says which
// pack a value came from.
func TestExplainNamesThePack(t *testing.T) {
	wf := testProject(t, guardrailsOn+"agent:\n  playbooks:\n    enabled: true\n")
	installFixture(t, wf, designPackFiles())
	writeSettings(t, config.ProjectSettingsPath(wf), enableSecfix)
	SetDaemonVersion("0.3.5")
	settings, err := config.Explain(wf)
	require.NoError(t, err)
	byKey := map[string]config.Setting{}
	for _, s := range settings {
		byKey[s.Key] = s
	}
	for _, k := range []string{"agent.profiles.secfix.fixer", "agent.profiles.secfix.fixer.isolation", "playbooks.secfix.dependency-cve", "rules.secfix.*"} {
		s, ok := byKey[k]
		require.True(t, ok, k)
		assert.Equal(t, config.LayerPack, s.Layer, k)
		assert.Contains(t, s.Path, "acme/secfix@1.2.0", k)
	}
	assert.Equal(t, config.LayerProject, byKey["packs"].Layer)
}

// TestDaemonVersionGatesLoad: a pack whose itervox range excludes the
// running daemon is refused at load.
func TestDaemonVersionGatesLoad(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	writeSettings(t, config.ProjectSettingsPath(wf), enableSecfix)
	SetDaemonVersion("0.3.0")
	defer SetDaemonVersion("0.3.5")
	_, err := config.Load(wf)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrIncompatibleDaemon)
}

// TestComposeCommand: a pack profile's command is quoted by the agent
// package's quoter (agent.AppendCommandArgs), the one the runners use.
func TestComposeCommand(t *testing.T) {
	compose := func(backend, model string, args []string) string {
		t.Helper()
		cmd, err := ComposeCommand(backend, model, args)
		require.NoError(t, err)
		return cmd
	}
	assert.Equal(t, "claude", compose("claude", "", nil))
	assert.Equal(t, "codex -m gpt-5-codex -c 'model_reasoning_effort=\"high\"'", compose("codex", "gpt-5-codex", []string{"-c", `model_reasoning_effort="high"`}))
	assert.Equal(t, "opencode --model anthropic/claude-sonnet", compose("opencode", "anthropic/claude-sonnet", nil))
	assert.Equal(t, "cursor-agent --model auto", compose("cursor", "auto", nil))
	assert.Equal(t, `claude --model 'a b'\''c'`, compose("claude", "a b'c", nil))
	// A backslash is escaped too (agent.ShellQuote), and '%' is a plain word.
	assert.Equal(t, `claude 'a'\\'b' 50%`, compose("claude", "", []string{`a\b`, "50%"}))
	want, err := agent.AppendCommandArgs("codex", []string{"-m", "m 1", "--x"})
	require.NoError(t, err)
	assert.Equal(t, want, compose("codex", "m 1", []string{"--x"}))
}

// TestPackProfileFallsBackFromUnrunnableBackend: a profile set to a backend
// the daemon cannot run (omp) runs on the next one the pack lists.
func TestPackProfileFallsBackFromUnrunnableBackend(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, withManifest(t, `"backend": "claude",`, `"backend": "omp",`))
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	assert.Equal(t, "claude", cfg.Agent.Profiles["secfix.fixer"].Backend)

	only := withManifest(t, "\"claude\":   \"native\",\n    \"codex\":    \"native\",\n    \"cursor\":   \"native\",\n    \"opencode\": \"native\",\n", "")
	only[ManifestFile] = strings.NewReplacer(`"backend": "claude",`, ``, `"models": {
          "claude": "sonnet",
          "codex": "gpt-5-codex",
          "cursor": "auto",
          "opencode": "anthropic/claude-sonnet"
        },`, ``, `"args": { "codex": ["-c", "model_reasoning_effort=\"high\""] },`, ``, `"version": "1.2.0"`, `"version": "1.3.0"`).Replace(only[ManifestFile])
	installFixture(t, wf, only)
	_, err = loadWith(t, wf, enableSecfix, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none of its backends (omp)")
}
