package packs

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

func noTools() CheckEnv {
	return CheckEnv{LookPath: func(string) (string, error) { return "", errors.New("no") }, LookupEnv: func(string) (string, bool) { return "", false }}
}

func findingTexts(fs []Finding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.Severity + ": " + f.Pack + ": " + f.Message + "\n")
	}
	return b.String()
}

// TestCheckReportsIncompatibleDaemonAndUninstalled: doctor's packs section
// works from the settings files alone (the load fails) and names an
// incompatible daemon version and a pack with no installed version.
func TestCheckReportsIncompatibleDaemonAndUninstalled(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	writeSettings(t, config.ProjectSettingsPath(wf), `{ "packs": [{ "name": "acme/secfix", "version": "^1.2" }, { "name": "acme/other", "version": "^1" }] }`)
	fs := Check(wf, "0.3.0", nil, noTools())
	require.True(t, HasErrors(fs))
	text := findingTexts(fs)
	assert.Contains(t, text, "error: acme/secfix: packs: itervox-pack.jsonc: incompatible daemon version: the pack needs itervox >=0.3.5, this is 0.3.0")
	assert.Contains(t, text, "error: acme/other: packs: pack acme/other: no installed version matches")
}

// TestCheckReportsToolsEnvTrackerAndNotes: missing tools and required
// variables and a tracker the pack does not list are reported, none as an
// error; the envelope's egress allowlist is reported as enforced, and omp
// (a backend this daemon runs) gets no note.
func TestCheckReportsToolsEnvTrackerAndNotes(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	files := withManifest(t, `"env": ["SNYK_TOKEN?"]`, `"env": ["SNYK_TOKEN?", "OSV_KEY"]`)
	files[ManifestFile] = strings.Replace(files[ManifestFile], `"tracker": ["github", "linear", "local"]`, `"tracker": ["linear"]`, 1)
	installFixture(t, wf, files)
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	cfg.Tracker.Kind = "github" // as a GitHub project would load
	fs := Check(wf, "0.3.5", cfg, noTools())
	assert.False(t, HasErrors(fs))
	text := findingTexts(fs)
	for _, want := range []string{
		`warning: acme/secfix@1.2.0: required tool "semgrep" is not on PATH`,
		`warning: acme/secfix@1.2.0: required tool "osv-scanner" is not on PATH`,
		"warning: acme/secfix@1.2.0: required environment variable OSV_KEY is not set",
		"warning: acme/secfix@1.2.0: the project's tracker is github; the pack works with linear",
		`info: acme/secfix@1.2.0: egress "allowlist" is enforced: the pack's profiles run sandboxed (isolation: process) with egress: allowlist, reaching only the hosts in its egress_allow, plus the default model API and package registry hosts`,
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "cannot run it yet")
	assert.NotContains(t, text, "not enforced")
	assert.NotContains(t, text, "SNYK_TOKEN", "an optional variable is not required")
}

// TestPacksSharingANamespaceAreRefused: two enabled packs whose names end in
// the same part would namespace their profiles alike.
func TestPacksSharingANamespaceAreRefused(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, designPackFiles())
	installFixture(t, wf, withManifest(t, `"name": "acme/secfix"`, `"name": "other/secfix"`))
	_, err := loadWith(t, wf, `{ "packs": [{ "name": "acme/secfix", "version": "^1" }, { "name": "other/secfix", "version": "^1" }] }`, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `share the namespace "secfix"`)
}

// TestCreateIssueActionNeedsAProjectProfile: a pack profile never gets
// create_issue (it needs a create_issue_state a manifest cannot set), so the
// workflow still passes dispatch validation.
func TestCreateIssueActionNeedsAProjectProfile(t *testing.T) {
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, withManifest(t, `"allowed_actions": ["comment", "move_state"]`, `"allowed_actions": ["comment", "create_issue"]`))
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"comment"}, cfg.Agent.Profiles["secfix.fixer"].AllowedActions)
	require.NoError(t, config.ValidateAgentProfiles(cfg.Agent.Profiles))
}

// TestSecondOpinionLaneJoinsAndIsACeiling: the envelope's second_opinion
// paths join guardrails.lanes.second_opinion, and a project that excludes
// one loosens the envelope.
func TestSecondOpinionLaneJoinsAndIsACeiling(t *testing.T) {
	files := withManifest(t, `"lanes": { "human": [".github/**", "**/auth/**"] }`, `"lanes": { "human": [".github/**"], "second_opinion": ["db/migrations/**"] }`)
	wf := testProject(t, guardrailsOn)
	installFixture(t, wf, files)
	cfg, err := loadWith(t, wf, enableSecfix, "")
	require.NoError(t, err)
	assert.Contains(t, cfg.Guardrails.Lanes.SecondOpinion, "db/migrations/**")
	assert.Equal(t, []string{"db/migrations/**"}, cfg.Packs[0].Permissions.LanesSecondOpinion)

	wf2 := testProject(t, "guardrails:\n  enabled: true\n  lanes:\n    second_opinion: [\"!db/migrations/**\"]\n")
	installFixture(t, wf2, files)
	_, err = loadWith(t, wf2, enableSecfix, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lanes.second_opinion:")
}
