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

// starterSource writes a starter pack name@version and returns its folder.
func starterSource(t *testing.T, name, version string) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "p")
	require.NoError(t, packs.New(src, name))
	setStarterVersion(t, src, version)
	return src
}

func setStarterVersion(t *testing.T, src, version string) {
	t.Helper()
	manifest := filepath.Join(src, packs.ManifestFile)
	raw, err := os.ReadFile(manifest)
	require.NoError(t, err)
	edited := strings.Replace(string(raw), `"version": "0.1.0"`, `"version": "`+version+`"`, 1)
	if version != "0.1.0" {
		require.NotEqual(t, string(raw), edited, "the starter manifest's version line changed")
	}
	require.NoError(t, os.WriteFile(manifest, []byte(edited), 0o644))
}

// packCLITest sets the daemon version and makes install need no terminal.
func packCLITest(t *testing.T) string {
	t.Helper()
	packs.SetDaemonVersion("0.3.5")
	prevTTY := packStdinIsTerminal
	t.Cleanup(func() { packStdinIsTerminal = prevTTY })
	packStdinIsTerminal = func() bool { return false }
	return packTestProject(t)
}

func installSource(t *testing.T, wf, src string) {
	t.Helper()
	code, _, errOut := runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
}

// TestPackRemoveRefusesAPathVersion: `pack remove NAME@..` (or `@.`, an
// absolute path, a ../ path) deletes nothing.
func TestPackRemoveRefusesAPathVersion(t *testing.T) {
	wf := packCLITest(t)
	installSource(t, wf, starterSource(t, "acme/one", "0.1.0"))
	for _, v := range []string{"..", ".", "../..", "/tmp", "0.1.0/../..", "../one/0.1.0"} {
		code, _, errOut := runPackCmd(t, "", "remove", "acme/one@"+v, "--workflow", wf)
		assert.Equal(t, 1, code, v)
		assert.Contains(t, errOut, "not a semantic version", v)
	}
	assert.DirExists(t, mustPackInstallDir(t, wf, "acme/one", "0.1.0"))
	assert.DirExists(t, filepath.Join(filepath.Dir(wf), ".itervox", "packs"))
}

// TestPackCommandsFailClosedOnUnreadableSettings: when the packs settings
// do not read, remove deletes nothing (it cannot tell what is enabled),
// update installs nothing past the range (it cannot read it), and list
// says it cannot tell what is enabled.
func TestPackCommandsFailClosedOnUnreadableSettings(t *testing.T) {
	wf := packCLITest(t)
	src := starterSource(t, "acme/one", "0.1.0")
	installSource(t, wf, src)
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	setStarterVersion(t, src, "1.0.0") // a new major, outside ^0.1.0
	good, err := os.ReadFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{ "packs": [ `), 0o644))

	code, _, errOut = runPackCmd(t, "", "remove", "acme/one@0.1.0", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "cannot tell whether acme/one@0.1.0 is enabled, so nothing was removed")
	assert.DirExists(t, mustPackInstallDir(t, wf, "acme/one", "0.1.0"))

	code, _, errOut = runPackCmd(t, "", "update", "acme/one", "--yes", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "cannot read the range acme/one is enabled with, so nothing was updated")
	assert.NoDirExists(t, mustPackInstallDir(t, wf, "acme/one", "1.0.0"))

	code, out, errOut := runPackCmd(t, "", "list", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "cannot tell which packs are enabled")
	assert.Contains(t, out, "acme/one@0.1.0\tinstalled? (the packs settings did not read)")

	// With the settings readable again, update refuses the new major.
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), good, 0o644))
	code, _, errOut = runPackCmd(t, "", "update", "acme/one", "--yes", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "outside the enabled range")
}

// TestPackDisableLocalOfTheLastPackDisablesIt: the local layer gets an
// explicit empty list, so the project's list does not apply again.
func TestPackDisableLocalOfTheLastPackDisablesIt(t *testing.T) {
	wf := packCLITest(t)
	for _, n := range []string{"acme/one", "acme/two"} {
		installSource(t, wf, starterSource(t, n, "0.1.0"))
	}
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)

	code, out, errOut := runPackCmd(t, "", "disable", "acme/one", "--local", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Disabled acme/one")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.Packs, "the project's list no longer applies")
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, []any{}, local["packs"], "an explicit empty list")

	// local [one] over project [one, two]: disabling one locally leaves
	// nothing enabled (removing the key would bring back one and two).
	code, _, errOut = runPackCmd(t, "", "enable", "acme/two", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"packs": [{"name": "acme/one", "version": "^0.1"}]}`), 0o644))
	code, _, errOut = runPackCmd(t, "", "disable", "acme/one", "--local", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	cfg, err = config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.Packs)

	// The same holds for the project layer over WORKFLOW.md's own list.
	require.NoError(t, os.Remove(config.LocalSettingsPath(wf)))
	code, _, errOut = runPackCmd(t, "", "disable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runPackCmd(t, "", "disable", "acme/two", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, []any{}, project["packs"])
}

// TestPackEnableReportsAFailedRestore: a refused change whose undo failed
// is reported as such, never as "not made".
func TestPackEnableReportsAFailedRestore(t *testing.T) {
	wf := packCLITest(t)
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nworkspace:\n  worktree: true\nguardrails:\n  enabled: false\n---\nDo it\n"), 0o644))
	installSource(t, wf, starterSource(t, "acme/one", "0.1.0"))
	prev := packRestoreSettings
	t.Cleanup(func() { packRestoreSettings = prev })
	packRestoreSettings = func(string, []byte, bool) error { return errors.New("read-only file system") }
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "restoring "+config.ProjectSettingsPath(wf)+" failed: read-only file system; the file still holds the change")
	assert.NotContains(t, errOut, "so it was not made")
}

// TestPackEnableWithoutRangeFindsAPreRelease: a pack installed only as a
// pre-release is installed; enable picks "^<pre-release>", which selects it.
func TestPackEnableWithoutRangeFindsAPreRelease(t *testing.T) {
	wf := packCLITest(t)
	installSource(t, wf, starterSource(t, "acme/one", "2.0.0-rc.1"))
	code, out, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Enabled acme/one (^2.0.0-rc.1)")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.Len(t, cfg.Packs, 1)
	assert.Equal(t, "2.0.0-rc.1", cfg.Packs[0].Version)
}

// TestPackEnableDisableReadTrimmedNames: an entry whose name has spaces
// around it loads as that pack, and enable/disable read it the same way.
func TestPackEnableDisableReadTrimmedNames(t *testing.T) {
	wf := packCLITest(t)
	installSource(t, wf, starterSource(t, "acme/one", "0.1.0"))
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": " acme/one ", "version": "^0.1"}]}`), 0o644))
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one@~0.1.0", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	entries, _, err := config.ReadPackEntries(wf)
	require.NoError(t, err)
	require.Len(t, entries, 1, "the entry was replaced, not listed twice")
	assert.Equal(t, "~0.1.0", entries[0].Version)

	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"packs": [{"name": "acme/one\t", "version": "^0.1"}]}`), 0o644))
	code, _, errOut = runPackCmd(t, "", "disable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	entries, _, err = config.ReadPackEntries(wf)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// TestDoctorPackBackendIsTheDispatchResolvers: doctor checks the backend
// the dispatch resolver picks for a pack profile, not the profile's own
// backend field: a shadowing profile whose command runs claude (a listed
// backend) is fine whatever backend it asks for (the request is refused at
// dispatch), and one whose command runs opencode is not.
func TestDoctorPackBackendIsTheDispatchResolvers(t *testing.T) {
	wf := packCLITest(t)
	front := func(agent string) {
		require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: memory\nworkspace:\n  worktree: true\nagent:\n"+agent+"  profiles:\n    one.worker:\n__PROFILE__      soul_file: s.md\n      instructions_file: i.md\n---\nDo it\n"), 0o644))
	}
	for _, f := range []string{"s.md", "i.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(wf), f), []byte("x"), 0o644))
	}
	installSource(t, wf, starterSource(t, "acme/one", "0.1.0"))
	code, _, errOut := runPackCmd(t, "", "enable", "acme/one", "--workflow", wf)
	require.Equal(t, 0, code, errOut)
	check := func(agent, profile string) string {
		t.Helper()
		front(agent)
		raw, err := os.ReadFile(wf)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(wf, []byte(strings.Replace(string(raw), "__PROFILE__", profile, 1)), 0o644))
		cfg, err := config.Load(wf)
		require.NoError(t, err)
		var b strings.Builder
		renderPacksCheck(&b, checkPackBackends(cfg), cfg)
		return b.String()
	}
	assert.NotContains(t, check("", "      command: claude\n      backend: opencode\n"), "does not support",
		"the command runs claude, which the pack lists; the opencode request is refused at dispatch")
	assert.Contains(t, check("", "      command: opencode\n"), "profile one.worker runs on backend opencode, which the pack does not support")
	assert.NotContains(t, check("", "      command: codex --full-auto\n"), "does not support")
}
