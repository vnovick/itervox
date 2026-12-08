package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/packs"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
	return dir
}

// TestPackImportCLI (packs §9): --dry-run prints the report, validates and
// writes nothing; with --out the converted pack is written, validates and
// installs.
func TestPackImportCLI(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prevTTY, prevLook := packStdinIsTerminal, packLookPath
	t.Cleanup(func() { packStdinIsTerminal, packLookPath = prevTTY, prevLook })
	packStdinIsTerminal = func() bool { return false }
	packLookPath = func(string) (string, error) { return "", errors.New("not found") }

	src := writeTree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name": "helper", "version": "2.0.0", "description": "Helps."}`,
		"agents/fixer.md":            "---\nname: fixer\ndescription: Fixes.\n---\nFix it.\n",
		"hooks/hooks.json":           "{}",
	})
	out := filepath.Join(t.TempDir(), "converted")

	code, stdout, stderr := runPackCmd(t, "", "import", src, "--out", out, "--dry-run")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "Imported imported/helper@2.0.0 from: claude-plugin")
	assert.Contains(t, stdout, "Dropped (not in the pack):")
	assert.Contains(t, stdout, "hooks")
	assert.Contains(t, stdout, "Dry run: imported/helper@2.0.0 validates; nothing was written.")
	_, err := os.Stat(out)
	assert.True(t, errors.Is(err, os.ErrNotExist), "--dry-run writes nothing")

	code, _, stderr = runPackCmd(t, "", "import", src)
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "--out DIR is required")

	code, stdout, stderr = runPackCmd(t, "", "import", src, "--out", out, "--name", "acme/helper", "--version", "2.1.0")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "Wrote acme/helper@2.1.0 to "+out)

	code, stdout, stderr = runPackCmd(t, "", "validate", out)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "acme/helper@2.1.0 is valid")
	wf := packTestProject(t)
	code, _, stderr = runPackCmd(t, "", "install", out, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, stderr)
}

// setPackVersion rewrites a starter pack's manifest version.
func setPackVersion(t *testing.T, dir, from, to string) {
	t.Helper()
	p := filepath.Join(dir, packs.ManifestFile)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.Contains(t, string(data), `"version": "`+from+`"`)
	require.NoError(t, os.WriteFile(p, []byte(strings.Replace(string(data), `"version": "`+from+`"`, `"version": "`+to+`"`, 1)), 0o644))
}

// TestPackUpdateCLI: update installs a newer version from the source the
// lock records (old version kept, lock rewritten), says "up to date" when
// there is none, and refuses a version outside the enabled range.
func TestPackUpdateCLI(t *testing.T) {
	packs.SetDaemonVersion("0.3.5")
	prevTTY, prevLook := packStdinIsTerminal, packLookPath
	t.Cleanup(func() { packStdinIsTerminal, packLookPath = prevTTY, prevLook })
	packStdinIsTerminal = func() bool { return false }
	packLookPath = func(string) (string, error) { return "", errors.New("not found") }

	wf := packTestProject(t)
	src := filepath.Join(t.TempDir(), "starter")
	code, _, stderr := runPackCmd(t, "", "new", src, "--name", "acme/starter")
	require.Equal(t, 0, code, stderr)
	code, _, stderr = runPackCmd(t, "", "install", src, "--yes", "--workflow", wf)
	require.Equal(t, 0, code, stderr)

	code, stdout, stderr := runPackCmd(t, "", "update", "acme/starter", "--workflow", wf)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "acme/starter is up to date")

	code, _, stderr = runPackCmd(t, "", "enable", "acme/starter@^0.1", "--workflow", wf)
	require.Equal(t, 0, code, stderr)
	setPackVersion(t, src, "0.1.0", "0.1.1")
	code, _, stderr = runPackCmd(t, "", "update", "acme/starter", "--workflow", wf)
	assert.Equal(t, 2, code, "without a terminal --yes is required")
	assert.Contains(t, stderr, "--yes is required")
	code, stdout, stderr = runPackCmd(t, "", "update", "acme/starter", "--yes", "--workflow", wf)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "Update acme/starter 0.1.0 → 0.1.1")
	assert.Contains(t, stdout, "Installed acme/starter@0.1.1")
	lock, err := packs.ReadLock(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"0.1.0", "0.1.1"}, lock.Versions("acme/starter"))

	setPackVersion(t, src, "0.1.1", "1.0.0")
	code, _, stderr = runPackCmd(t, "", "update", "acme/starter", "--yes", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "outside the enabled range")
	assert.Contains(t, stderr, "acme/starter ^0.1")
	lock, err = packs.ReadLock(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"0.1.0", "0.1.1"}, lock.Versions("acme/starter"), "nothing installed")

	code, _, stderr = runPackCmd(t, "", "update", "acme/missing", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "acme/missing is not installed")
}
