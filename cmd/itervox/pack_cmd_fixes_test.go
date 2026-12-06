package main

import (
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

// installStarter installs a starter pack acme/starter@0.1.0 into a new
// project and returns its WORKFLOW.md.
func installStarter(t *testing.T) string {
	t.Helper()
	packs.SetDaemonVersion("0.3.5")
	prevTTY := packStdinIsTerminal
	t.Cleanup(func() { packStdinIsTerminal = prevTTY })
	packStdinIsTerminal = func() bool { return false }
	wf := packTestProject(t)
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	code, _, errOut := runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	return wf
}

// TestPackInstallReviewSaysAutomationsAreNotApplied (C25): the install
// review says a pack's automations are recorded, not applied.
func TestPackInstallReviewSaysAutomationsAreNotApplied(t *testing.T) {
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, "acme/starter"))
	manifest := filepath.Join(src, packs.ManifestFile)
	raw, err := os.ReadFile(manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifest, []byte(strings.Replace(string(raw), `"rules": "rules.json"`, `"rules": "rules.json", "automations": "automations.jsonc"`, 1)), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "automations.jsonc"), []byte(`[]`), 0o644))
	p, err := packs.ValidateDir(src, "0.3.5")
	require.NoError(t, err)
	review := renderPackReview(p, func(string) (string, error) { return "/bin/x", nil })
	assert.Contains(t, review, "note: automations (automations.jsonc) are recorded, not applied in this version")
}

// TestPackRemoveRefusesWhenTheEntryRangeDoesNotParse (C2): remove cannot
// tell whether a range it cannot parse enables the version, so it removes
// nothing and says why.
func TestPackRemoveRefusesWhenTheEntryRangeDoesNotParse(t *testing.T) {
	wf := installStarter(t)
	require.NoError(t, config.SetSettings(config.ProjectSettingsPath(wf), config.SettingAssignment{
		Key: "packs", Value: []any{map[string]any{"name": "acme/starter", "version": "^1.x.y"}},
	}))
	code, _, errOut := runPackCmd(t, "", "remove", "acme/starter@0.1.0", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "nothing was removed")
	assert.Contains(t, errOut, `"^1.x.y" does not parse`)
	assert.DirExists(t, mustPackInstallDir(t, wf, "acme/starter", "0.1.0"))
}

// TestPackEnableRefusesWhenTheWorkflowCannotBeChecked (C24): a --workflow
// that does not exist writes no settings file and reports the failure.
func TestPackEnableRefusesWhenTheWorkflowCannotBeChecked(t *testing.T) {
	wf := installStarter(t)
	missing := filepath.Join(filepath.Dir(wf), "NOPE.md")
	code, out, errOut := runPackCmd(t, "", "enable", "acme/starter@^0.1.0", "--workflow", missing)
	assert.Equal(t, 1, code)
	assert.NotContains(t, out, "Enabled")
	assert.Contains(t, errOut, "cannot check the change")
	_, err := os.Stat(config.ProjectSettingsPath(missing))
	assert.True(t, errors.Is(err, os.ErrNotExist), "no settings file was written")

	code, _, errOut = runPackCmd(t, "", "disable", "acme/starter", "--workflow", missing)
	assert.Equal(t, 1, code)
	assert.NotEmpty(t, errOut)
}
