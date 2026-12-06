package packs

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestImportZipOfAToolFolderIsNotUnwrapped (C26): a zip whose only entry is
// .claude/ or .claude-plugin/ is content, not a wrapper: import reads it at
// the zip's root, the way a wrapper folder (sec-helper/) is unwrapped.
func TestImportZipOfAToolFolderIsNotUnwrapped(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"claude": {".claude/agents/x.md": "---\nname: x\ndescription: Does x.\n---\nDo x.\n"},
		"claude-plugin": {".claude-plugin/plugin.json": `{"name":"inline","version":"1.0.0",
			"mcpServers":{"db":{"command":"db-mcp","args":["--ro"]}}}`},
		"wrapped claude": {"proj/.claude/agents/x.md": "---\nname: x\ndescription: Does x.\n---\nDo x.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			zp := writeZip(t, func(w *zip.Writer) {
				for rel, c := range files {
					addZipFile(t, w, rel, c)
				}
			})
			r, err := Import(zp, ImportOptions{DaemonVersion: "dev"})
			require.NoError(t, err)
			assert.NotEmpty(t, r.Sources)
			require.NoError(t, r.Check("dev"))
		})
	}
}

// TestWildcardAfterAnOperator (C1): "^*", "~*", ">=*", "<=*" (and "x"/"X")
// mean any version; "<*" and ">*" are refused with a clear error.
func TestWildcardAfterAnOperator(t *testing.T) {
	versions := []string{"0.0.0", "0.0.1", "0.4.2", "1.0.0", "1.9.3", "2.0.0", "17.3.1"}
	for _, rng := range []string{"*", "x", "=*", "^*", "~*", ">=*", "<=*", "^x", "~X", ">=x", "<=X"} {
		r, err := ParseRange(rng)
		require.NoError(t, err, rng)
		for _, s := range versions {
			v, err := ParseVersion(s)
			require.NoError(t, err)
			assert.True(t, r.Match(v), "%s matches %s", rng, s)
		}
	}
	for _, rng := range []string{"<*", ">*", "<x", ">X", "^1 <*"} {
		_, err := ParseRange(rng)
		require.Error(t, err, rng)
		assert.Contains(t, err.Error(), "followed by a wildcard matches no version", rng)
	}
}

// installDesignPack installs the design fixture (acme/secfix@1.2.0).
func installDesignPack(t *testing.T) (wf, dir string) {
	t.Helper()
	wf = testProject(t, "")
	s, err := Stage(wf, writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.NoError(t, err)
	return wf, mustInstallDir(t, wf, "acme/secfix", "1.2.0")
}

// TestRemoveRefusesAStatItCannotRead (C15): a Stat error other than "not
// there" changes nothing: the lock entry stays and the error says why.
func TestRemoveRefusesAStatItCannotRead(t *testing.T) {
	wf, dir := installDesignPack(t)
	// The version directory's parent becomes a file: Stat fails ENOTDIR.
	nameDir := filepath.Dir(dir)
	require.NoError(t, os.RemoveAll(nameDir))
	require.NoError(t, os.WriteFile(nameDir, []byte("x"), 0o644))
	err := Remove(wf, "acme/secfix", "1.2.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nothing was removed")
	assert.Contains(t, err.Error(), "not a directory")
	lock, err := ReadLock(wf)
	require.NoError(t, err)
	_, ok := lock.Find("acme/secfix", "1.2.0")
	assert.True(t, ok, "the lock entry is kept")
}

// TestRemoveWritesTheLockBeforeDeleting (C23): a lock that cannot be
// written leaves the files and the entry; the error says nothing was
// removed.
func TestRemoveWritesTheLockBeforeDeleting(t *testing.T) {
	wf, dir := installDesignPack(t)
	prev := writeLock
	t.Cleanup(func() { writeLock = prev })
	writeLock = func(string, Lock) error { return errors.New("disk full") }
	err := Remove(wf, "acme/secfix", "1.2.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk full")
	assert.Contains(t, err.Error(), "nothing was removed")
	assert.DirExists(t, dir, "the files stay with their lock entry")
	writeLock = prev
	require.NoError(t, Remove(wf, "acme/secfix", "1.2.0"))
	assert.NoDirExists(t, dir)
}

// TestReinstallOfADriftedCopySaysWhatChanged (S7): installing the same
// version over a copy whose files changed names the changed file.
func TestReinstallOfADriftedCopySaysWhatChanged(t *testing.T) {
	wf, dir := installDesignPack(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("edited"), 0o644))
	s, err := Stage(wf, writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed: README.md")
	assert.NotContains(t, err.Error(), "with other files")
}

// TestLockFailureThatIsNotContentionSaysSo (C14): a lock sidecar that
// cannot be opened (here a symlink, refused by O_NOFOLLOW) is not reported
// as another itervox command holding the lock.
func TestLockFailureThatIsNotContentionSaysSo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("O_NOFOLLOW is the Unix lock's")
	}
	wf, _ := installDesignPack(t)
	side := LockPath(wf) + ".lock"
	require.NoError(t, os.Remove(side))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), side))
	err := Remove(wf, "acme/secfix", "1.2.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot lock")
	assert.NotContains(t, err.Error(), "another itervox command")
}

// TestAutomationsAndEvalsAreSaidToBeNotApplied (C25): a pack's
// automations and evals are named as recorded, not applied, in its notes
// (the install review) and in doctor's findings.
func TestAutomationsAndEvalsAreSaidToBeNotApplied(t *testing.T) {
	p, err := ValidateDir(writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	notes := strings.Join(p.Notes, "\n")
	assert.Contains(t, notes, "automations (automations.jsonc) are recorded, not applied in this version")
	assert.Contains(t, notes, "evals (evals/) are recorded, not applied in this version")

	wf, _ := installDesignPack(t)
	writeSettings(t, config.ProjectSettingsPath(wf), enableSecfix)
	var msgs []string
	for _, f := range Check(wf, "0.3.5", nil, DefaultCheckEnv()) {
		msgs = append(msgs, f.Message)
	}
	assert.Contains(t, strings.Join(msgs, "\n"), "automations (automations.jsonc) are recorded, not applied")
}

// TestBackendPatternIsBuiltFromPackBackends (S5): one backend list.
func TestBackendPatternIsBuiltFromPackBackends(t *testing.T) {
	re := regexp.MustCompile(backendPattern)
	for _, b := range PackBackends {
		assert.True(t, re.MatchString(b), b)
	}
	assert.False(t, re.MatchString("vim"))
}

// TestZipRootRule (C26): the one rule install and import share.
func TestZipRootRule(t *testing.T) {
	never := func(string) bool { return false }
	for _, tc := range []struct {
		entries []string
		unwrap  bool
	}{
		{[]string{"wrapper/"}, true},
		{[]string{".claude/"}, false},
		{[]string{".claude-plugin/"}, false},
		{[]string{".cursor/"}, false},
		{[]string{".opencode/"}, false},
		{[]string{".agents/"}, false},
		{[]string{".codex/"}, false},
		{[]string{"a/", "b/"}, false},
		{[]string{"file.md"}, false},
	} {
		dir := t.TempDir()
		for _, e := range tc.entries {
			p := filepath.Join(dir, e)
			if e[len(e)-1] == '/' {
				require.NoError(t, os.MkdirAll(p, 0o755))
			} else {
				require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
			}
		}
		root, err := zipRoot(dir, never)
		require.NoError(t, err)
		if tc.unwrap {
			assert.Equal(t, filepath.Join(dir, "wrapper"), root, tc.entries)
		} else {
			assert.Equal(t, dir, root, tc.entries)
		}
		root, err = zipRoot(dir, func(string) bool { return true })
		require.NoError(t, err)
		assert.Equal(t, dir, root, "a root isRoot accepts is never unwrapped")
	}
}
