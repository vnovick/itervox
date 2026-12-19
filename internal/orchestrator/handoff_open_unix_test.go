//go:build unix

package orchestrator

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withinDeadline runs fn and fails the test when it has not returned after
// d. unblock then tries to free whatever fn is stuck in (a FIFO renamed
// away cannot be freed: its goroutine is left blocked).
func withinDeadline(t *testing.T, d time.Duration, what string, unblock func(), fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		unblock()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatalf("%s blocked", what)
	}
}

// openFIFOWriter opens a FIFO for writing without blocking, which frees a
// reader stuck opening it.
func openFIFOWriter(path string) {
	if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		_ = w.Close()
	}
}

// TestHandoffReadsNeverBlockOnAFIFO: the agent owns its worktree and can put
// a FIFO where a handoff, or the handoff directory, was listed; opening one
// for reading waits for a writer forever. Every handoff open is
// non-blocking and checked on the opened file, so the listing's titles and
// OpenHandoff return at once, also while a handoff keeps being swapped for
// a FIFO.
func TestHandoffReadsNeverBlockOnAFIFO(t *testing.T) {
	o, wt := handoffFixture(t)
	hd := filepath.Join(wt, ".itervox", "handoff")
	require.NoError(t, os.MkdirAll(hd, 0o755))
	fifo := filepath.Join(hd, "fifo.md")
	require.NoError(t, syscall.Mkfifo(fifo, 0o644))
	root, err := os.OpenRoot(wt)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	withinDeadline(t, 5*time.Second, "a handoff title read", func() { openFIFOWriter(fifo) }, func() {
		assert.Equal(t, "fifo.md", handoffTitle(root, "fifo.md"))
	})
	withinDeadline(t, 5*time.Second, "OpenHandoff", func() { openFIFOWriter(fifo) }, func() {
		_, err := OpenHandoff(wt, "fifo.md")
		assert.ErrorIs(t, err, fs.ErrNotExist)
	})
	require.NoError(t, os.Remove(fifo))

	// The directory swapped for a FIFO.
	require.NoError(t, os.Remove(hd))
	require.NoError(t, syscall.Mkfifo(hd, 0o644))
	withinDeadline(t, 5*time.Second, "the handoff listing", func() { openFIFOWriter(hd) }, func() {
		assert.Empty(t, o.Handoffs("ENG-1"))
		_, err := OpenHandoff(wt, "fifo.md")
		assert.ErrorIs(t, err, fs.ErrNotExist)
	})
	require.NoError(t, os.Remove(hd))
	require.NoError(t, os.MkdirAll(hd, 0o755))

	// A handoff swapped for a FIFO and back while it is read.
	name := filepath.Join(hd, "2026-12-01T10-00-00.000Z_implementer.md")
	regular, pipe := filepath.Join(wt, "regular.md"), filepath.Join(wt, "pipe.md")
	var stop atomic.Bool
	swapped := make(chan struct{})
	go func() {
		defer close(swapped)
		for !stop.Load() {
			_ = os.WriteFile(regular, []byte("# Notes\n"), 0o644)
			_ = os.Rename(regular, name)
			_ = syscall.Mkfifo(pipe, 0o644)
			_ = os.Rename(pipe, name)
		}
	}()
	defer func() {
		stop.Store(true)
		<-swapped
	}()
	for range 500 {
		withinDeadline(t, 3*time.Second, "a read during a FIFO swap", func() {
			stop.Store(true)
			openFIFOWriter(name)
		}, func() {
			if f, err := OpenHandoff(wt, filepath.Base(name)); err == nil {
				_ = f.Close()
			}
			_ = o.Handoffs("ENG-1")
		})
	}
}
