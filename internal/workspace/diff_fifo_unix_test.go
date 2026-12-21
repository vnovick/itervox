//go:build unix

package workspace

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestUntrackedFileOpenNeverBlocksOnFIFO: openRegular, which untrackedFile
// reads through after its type check by name, opens a FIFO without
// blocking and refuses it (an agent can swap one in after the check, and a
// plain open waits for a writer); a regular file opens.
func TestUntrackedFileOpenNeverBlocksOnFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "swapped.txt")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	checked, err := os.Lstat(fifo)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		fh, err := openRegular(fifo, checked)
		if err == nil {
			_ = fh.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != errNotRegular {
			t.Fatalf("openRegular(FIFO) = %v, want errNotRegular", err)
		}
	case <-time.After(5 * time.Second):
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("openRegular blocked on a FIFO")
	}
	if got := untrackedFile(dir, "swapped.txt"); got != (DiffFile{Path: "swapped.txt", Status: DiffUntracked}) {
		t.Fatalf("untrackedFile(FIFO) = %+v", got)
	}

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := untrackedFile(dir, "a.txt"); got.Additions != 2 || got.Binary {
		t.Fatalf("untrackedFile(regular) = %+v, want 2 lines", got)
	}
}

// TestUntrackedFileOpenRefusesASwappedFile: the file opened must be the one
// checked. A symlink to a file of the daemon's, swapped in after the check
// by name, is not followed into.
func TestUntrackedFileOpenRefusesASwappedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checked, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	daemons := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(daemons, []byte("TOKEN=1\nTOKEN=2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(daemons, path); err != nil {
		t.Fatal(err)
	}
	if fh, err := openRegular(path, checked); err != errNotRegular {
		if err == nil {
			_ = fh.Close()
		}
		t.Fatalf("openRegular(swapped symlink) = %v, want errNotRegular", err)
	}
	same, err := os.Lstat(daemons)
	if err != nil {
		t.Fatal(err)
	}
	fh, err := openRegular(daemons, same)
	if err != nil {
		t.Fatalf("control: the file checked opens: %v", err)
	}
	_ = fh.Close()
}
