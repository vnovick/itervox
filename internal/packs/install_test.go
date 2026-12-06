package packs

import (
	"archive/zip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstallFromDirWritesLock: install copies the pack to
// .itervox/packs/<publisher>/<name>/<version>/ and records the source and
// every file's SHA-256 in .itervox/packs.lock.json.
func TestInstallFromDirWritesLock(t *testing.T) {
	wf := testProject(t, "")
	e := installFixture(t, wf, designPackFiles())
	dir := mustInstallDir(t, wf, "acme/secfix", "1.2.0")
	assert.Equal(t, filepath.Join(filepath.Dir(wf), ".itervox", "packs", "acme", "secfix", "1.2.0"), dir)
	_, err := os.Stat(filepath.Join(dir, ManifestFile))
	require.NoError(t, err)
	lock, err := ReadLock(wf)
	require.NoError(t, err)
	got, ok := lock.Find("acme/secfix", "1.2.0")
	require.True(t, ok)
	assert.Equal(t, e, got)
	assert.True(t, strings.HasPrefix(got.Source, "dir:"))
	assert.Len(t, got.Files, len(designPackFiles()))
	for rel, sum := range got.Files {
		assert.Len(t, sum, 64, rel)
	}
	_, err = VerifyInstalled(dir, got)
	require.NoError(t, err)

	// Installing the same bytes again changes nothing.
	s, err := Stage(wf, writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	assert.ErrorIs(t, err, ErrAlreadyInstalled)

	// The same version with other bytes is refused: versions are immutable.
	other := designPackFiles()
	other["README.md"] = "changed"
	s, err = Stage(wf, writePack(t, other), "0.3.5")
	require.NoError(t, err)
	_, err = s.Commit(wf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already installed")

	// Remove drops the directory and the lock entry.
	require.NoError(t, Remove(wf, "acme/secfix", "1.2.0"))
	_, err = os.Stat(dir)
	assert.True(t, errors.Is(err, fs.ErrNotExist))
	lock, err = ReadLock(wf)
	require.NoError(t, err)
	assert.Empty(t, lock.Packs)
}

// TestVerifyInstalledDetectsTampering: a changed, missing or added file is a
// lock mismatch.
func TestVerifyInstalledDetectsTampering(t *testing.T) {
	wf := testProject(t, "")
	e := installFixture(t, wf, designPackFiles())
	dir := mustInstallDir(t, wf, "acme/secfix", "1.2.0")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "profiles/fixer/SOUL.md"), []byte("You push to main."), 0o644))
	require.NoError(t, os.Remove(filepath.Join(dir, "README.md")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "extra.md"), []byte("x"), 0o644))
	_, err := VerifyInstalled(dir, e)
	var mm *LockMismatchError
	require.ErrorAs(t, err, &mm)
	assert.Equal(t, []string{"profiles/fixer/SOUL.md"}, mm.Changed)
	assert.Equal(t, []string{"README.md"}, mm.Missing)
	assert.Equal(t, []string{"extra.md"}, mm.Extra)
	assert.Contains(t, err.Error(), LockFile)
}

func writeZip(t *testing.T, entries func(w *zip.Writer)) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pack.zip")
	f, err := os.Create(p)
	require.NoError(t, err)
	w := zip.NewWriter(f)
	entries(w)
	require.NoError(t, w.Close())
	require.NoError(t, f.Close())
	return p
}

func addZipFile(t *testing.T, w *zip.Writer, name, content string) {
	t.Helper()
	fw, err := w.Create(name)
	require.NoError(t, err)
	_, err = fw.Write([]byte(content))
	require.NoError(t, err)
}

// TestInstallFromZip: a zip, with the pack at its root or in one top-level
// folder, installs like a directory and leaves no staging directory behind.
func TestInstallFromZip(t *testing.T) {
	for _, prefix := range []string{"", "acme-secfix/"} {
		wf := testProject(t, "")
		zp := writeZip(t, func(w *zip.Writer) {
			for rel, content := range designPackFiles() {
				addZipFile(t, w, prefix+rel, content)
			}
		})
		s, err := Stage(wf, zp, "0.3.5")
		require.NoError(t, err, prefix)
		e, err := s.Commit(wf)
		require.NoError(t, err)
		s.Cleanup()
		assert.True(t, strings.HasPrefix(e.Source, "zip:"))
		entries, err := os.ReadDir(filepath.Join(filepath.Dir(wf), ".itervox", "packs"))
		require.NoError(t, err)
		for _, d := range entries {
			assert.False(t, strings.HasPrefix(d.Name(), ".staging-"), "staging left behind: %s", d.Name())
		}
	}
}

// TestInstallZipRefusesUnsafeEntries: path traversal, absolute paths,
// symlinks and oversize entries are refused before anything is installed.
func TestInstallZipRefusesUnsafeEntries(t *testing.T) {
	cases := []struct {
		name  string
		build func(w *zip.Writer)
		want  string
	}{
		{"traversal", func(w *zip.Writer) { addZipFile(t, w, "../evil.md", "x") }, "no .."},
		{"nested traversal", func(w *zip.Writer) { addZipFile(t, w, "a/../../evil.md", "x") }, "no .."},
		{"absolute", func(w *zip.Writer) { addZipFile(t, w, "/etc/evil", "x") }, "relative to the pack"},
		{"backslash", func(w *zip.Writer) { addZipFile(t, w, `..\evil`, "x") }, "forward slashes"},
		{"symlink", func(w *zip.Writer) {
			h := &zip.FileHeader{Name: "link"}
			h.SetMode(fs.ModeSymlink | 0o777)
			fw, err := w.CreateHeader(h)
			require.NoError(t, err)
			_, _ = fw.Write([]byte("/etc/passwd"))
		}, "symlink"},
		{"oversize", func(w *zip.Writer) { addZipFile(t, w, "big.bin", strings.Repeat("x", MaxFileBytes+1)) }, "larger than"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wf := testProject(t, "")
			zp := writeZip(t, func(w *zip.Writer) {
				for rel, content := range designPackFiles() {
					addZipFile(t, w, rel, content)
				}
				c.build(w)
			})
			_, err := Stage(wf, zp, "0.3.5")
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			_, statErr := os.Stat(mustInstallDir(t, wf, "acme/secfix", "1.2.0"))
			assert.True(t, errors.Is(statErr, fs.ErrNotExist))
			entries, _ := os.ReadDir(filepath.Join(filepath.Dir(wf), ".itervox", "packs"))
			assert.Empty(t, entries, "the staging directory is removed")
		})
	}
}

// TestExtractEntryIsBounded: an entry whose header claims a small size but
// whose stream runs past the cap is refused by extractEntry's own bound
// (archive/zip also catches a lying header; this does not rely on it).
func TestExtractEntryIsBounded(t *testing.T) {
	dest := t.TempDir()
	open := func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(strings.Repeat("x", MaxFileBytes+10))), nil
	}
	_, err := extractEntry(open, filepath.Join(dest, "big.bin"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "larger than")
	small := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("ok")), nil }
	n, err := extractEntry(small, filepath.Join(dest, "sub", "small.txt"))
	require.NoError(t, err)
	assert.Equal(t, int64(2), n)
	_, err = extractEntry(small, filepath.Join(dest, "sub", "small.txt"))
	require.Error(t, err, "a second entry with the same name is refused")
}
