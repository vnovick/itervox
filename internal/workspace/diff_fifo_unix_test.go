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
	done := make(chan error, 1)
	go func() {
		fh, err := openRegular(fifo)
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
