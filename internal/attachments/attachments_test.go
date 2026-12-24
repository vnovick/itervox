package attachments

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pngBytes is the start of a PNG file: enough for content sniffing.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{1}, 64)...)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(filepath.Join(t.TempDir(), "attachments"))
}

func TestStageChecksTypeFromTheBytes(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Stage("Screen Shot.png", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	assert.Equal(t, TypePNG, a.Type)
	assert.Equal(t, "Screen Shot.png", a.Name)
	assert.Equal(t, int64(len(pngBytes)), a.Size)
	assert.True(t, ValidID(a.ID))
	assert.Len(t, a.SHA256, 64)

	// A PNG named .txt keeps its bytes' type, with the right extension.
	a, err = s.Stage("notes.txt", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	assert.Equal(t, "notes.txt.png", a.Name)

	// Text is any UTF-8 text, whatever it is named; text named like an
	// image gets .txt so nothing opens it as one.
	a, err = s.Stage("log.png", strings.NewReader("panic: boom\n\tat main.go:12\n"))
	require.NoError(t, err)
	assert.Equal(t, TypeText, a.Type)
	assert.Equal(t, "log.png.txt", a.Name)
	a, err = s.Stage("page.html", strings.NewReader("<html><script>alert(1)</script></html>"))
	require.NoError(t, err)
	assert.Equal(t, TypeText, a.Type, "HTML is kept as plain text, never rendered")

	_, err = s.Stage("x.bin", bytes.NewReader([]byte{0, 1, 2, 3, 0xff, 0xfe, 0}))
	assert.ErrorIs(t, err, ErrType)
	_, err = s.Stage("bad.txt", bytes.NewReader([]byte("caf\xe9 not utf-8")))
	assert.ErrorIs(t, err, ErrType)
	_, err = s.Stage("empty.txt", strings.NewReader(""))
	assert.ErrorIs(t, err, ErrEmpty)
	_, err = s.Stage("big.txt", strings.NewReader(strings.Repeat("a", MaxBytes+1)))
	assert.ErrorIs(t, err, ErrTooLarge)
}

func TestCleanName(t *testing.T) {
	cases := []struct{ in, typ, want string }{
		{"../../etc/passwd", TypeText, "passwd.txt"},
		{`C:\Users\me\shot.png`, TypePNG, "shot.png"},
		{".env", TypeText, "env.txt"},
		{"", TypePNG, "attachment.png"},
		{"", TypeText, "attachment.txt"},
		{"a\x00b\nc.md", TypeText, "ab c.md"},
		{"photo.JPG", TypeJPEG, "photo.JPG"},
		{"spec.pdf", TypePDF, "spec.pdf"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, cleanName(c.in, c.typ), c.in)
	}
	long := strings.Repeat("é", 200) + ".md"
	got := cleanName(long, TypeText)
	assert.LessOrEqual(t, len(got), maxNameBytes)
	assert.True(t, strings.HasSuffix(got, ".md"))
}

func TestClaimMovesUploadsIntoTheIssue(t *testing.T) {
	s := newTestStore(t)
	a1, err := s.Stage("shot.png", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	a2, err := s.Stage("shot.png", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	a3, err := s.Stage("notes.md", strings.NewReader("# notes\n"))
	require.NoError(t, err)

	require.NoError(t, s.CheckStaged("ENG-1", []string{a1.ID, a2.ID, a3.ID}))
	got, err := s.Claim("ENG-1", []string{a1.ID, a2.ID, a3.ID, a1.ID})
	require.NoError(t, err)
	require.Len(t, got, 3, "a repeated id is claimed once")
	assert.Equal(t, "shot.png", got[0].File)
	assert.Equal(t, "shot-2.png", got[1].File, "file names are unique within the issue")
	assert.Equal(t, "notes.md", got[2].File)

	list, err := s.List("ENG-1")
	require.NoError(t, err)
	assert.Len(t, list, 3)
	_, err = s.Staged(a1.ID)
	assert.ErrorIs(t, err, ErrUnknown, "a claimed upload leaves staging")

	// A retried request returns what it claimed before.
	again, err := s.Claim("ENG-1", []string{a3.ID})
	require.NoError(t, err)
	assert.Equal(t, got[2], again[0])

	f, err := s.Get("ENG-1", a3.ID)
	require.NoError(t, err)
	data, err := s.Read(f)
	require.NoError(t, err)
	assert.Equal(t, "# notes\n", string(data))
}

func TestClaimRefusesUnknownUploadsBeforeMovingAnything(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Stage("shot.png", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	missing := "0123456789abcdef"
	assert.ErrorIs(t, s.CheckStaged("ENG-1", []string{a.ID, missing}), ErrUnknown)
	_, err = s.Claim("ENG-1", []string{a.ID, missing})
	assert.ErrorIs(t, err, ErrUnknown)
	_, err = s.Staged(a.ID)
	assert.NoError(t, err, "the known upload is still claimable")
	list, _ := s.List("ENG-1")
	assert.Empty(t, list)

	_, err = s.Claim("../x", []string{a.ID})
	assert.ErrorIs(t, err, ErrInvalidIdentifier)
	_, err = s.Claim("ENG-1", []string{"../../x"})
	assert.ErrorIs(t, err, ErrInvalidID)
	assert.ErrorIs(t, s.CheckStaged("ENG-1", make([]string, MaxPerRequest+1)), ErrTooMany)
}

func TestClaimKeepsTheIssueWithinItsBounds(t *testing.T) {
	s := newTestStore(t)
	var ids []string
	for range MaxIssueFiles + 1 {
		a, err := s.Stage("n.txt", strings.NewReader("x"))
		require.NoError(t, err)
		ids = append(ids, a.ID)
	}
	_, err := s.Claim("ENG-1", ids[:MaxPerRequest])
	require.NoError(t, err)
	_, err = s.Claim("ENG-1", ids[MaxPerRequest:2*MaxPerRequest])
	require.NoError(t, err)
	_, err = s.Claim("ENG-1", ids[2*MaxPerRequest:])
	assert.ErrorIs(t, err, ErrIssueFull)
}

func TestGitHubIdentifierIsADirectory(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Stage("n.txt", strings.NewReader("x"))
	require.NoError(t, err)
	got, err := s.Claim("#12", []string{a.ID})
	require.NoError(t, err)
	files, err := s.Files("#12")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, got[0].File, files[0].File)
	assert.FileExists(t, files[0].Path)
}

func TestStagingExpiresAndIsBounded(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	a, err := s.Stage("n.txt", strings.NewReader("x"))
	require.NoError(t, err)
	old := now.Add(-StagingTTL - time.Minute)
	for _, ext := range []string{".bin", ".json"} {
		require.NoError(t, os.Chtimes(filepath.Join(s.stagingDir(), a.ID+ext), old, old))
	}
	s.SweepStaging()
	_, err = s.Staged(a.ID)
	assert.ErrorIs(t, err, ErrUnknown)

	require.NoError(t, s.Discard("0123456789abcdef"), "an unknown upload is not an error")
	b, err := s.Stage("n.txt", strings.NewReader("x"))
	require.NoError(t, err)
	require.NoError(t, s.Discard(b.ID))
	_, err = s.Staged(b.ID)
	assert.ErrorIs(t, err, ErrUnknown)
}

func TestReadRefusesAFileChangedOnDisk(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Stage("n.txt", strings.NewReader("original"))
	require.NoError(t, err)
	_, err = s.Claim("ENG-1", []string{a.ID})
	require.NoError(t, err)
	f, err := s.Get("ENG-1", a.ID)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.Path, []byte("tampered"), 0o600))
	_, err = s.Read(f)
	assert.ErrorContains(t, err, "changed on disk")
}

func TestDeliverWritesIntoTheWorktreeOnly(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Stage("shot.png", bytes.NewReader(pngBytes))
	require.NoError(t, err)
	_, err = s.Claim("ENG-1", []string{a.ID})
	require.NoError(t, err)
	files, err := s.Files("ENG-1")
	require.NoError(t, err)

	wt := t.TempDir()
	got, err := s.Deliver(wt, files)
	require.NoError(t, err)
	assert.Equal(t, []string{".itervox/attachments/shot.png"}, got)
	data, err := os.ReadFile(filepath.Join(wt, ".itervox", "attachments", "shot.png"))
	require.NoError(t, err)
	assert.Equal(t, pngBytes, data)
	// Again: the file is there, nothing to do.
	got, err = s.Deliver(wt, files)
	require.NoError(t, err)
	assert.Len(t, got, 1)

	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	// An agent pointed the folder outside its worktree: refused.
	outside := t.TempDir()
	wt2 := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(wt2, ".itervox"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(wt2, ".itervox", "attachments")))
	_, err = s.Deliver(wt2, files)
	require.Error(t, err)
	entries, _ := os.ReadDir(outside)
	assert.Empty(t, entries, "nothing was written through the symlink")

	// A symlink at the file's own path is replaced, not written through.
	wt3 := t.TempDir()
	target := filepath.Join(outside, "victim")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(wt3, ".itervox", "attachments"), 0o755))
	require.NoError(t, os.Symlink(target, filepath.Join(wt3, ".itervox", "attachments", "shot.png")))
	_, err = s.Deliver(wt3, files)
	require.NoError(t, err)
	victim, _ := os.ReadFile(target)
	assert.Equal(t, "keep", string(victim))
	info, err := os.Lstat(filepath.Join(wt3, ".itervox", "attachments", "shot.png"))
	require.NoError(t, err)
	assert.True(t, info.Mode().IsRegular())
}

func TestHumanSize(t *testing.T) {
	assert.Equal(t, "512 bytes", HumanSize(512))
	assert.Equal(t, "340 KB", HumanSize(340*1024))
	assert.Equal(t, "2.5 MB", HumanSize(5<<19))
	assert.Equal(t, "shot.png (image/png, 2 KB)", Attachment{Name: "shot.png", Type: TypePNG, Size: 2048}.Describe())
	assert.True(t, errors.Is(ErrUnknown, ErrUnknown))
}
