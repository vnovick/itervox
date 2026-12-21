//go:build unix

package orchestrator

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHandoffTitleNeverBlocksOnFIFO: a FIFO at a handoff's path (an agent
// can swap one in after Handoffs lists the directory by type) does not
// block the title read, which the related-work index runs on its one
// goroutine and Run waits for: it is opened non-blocking through the
// worktree's root and titled by its name, unread.
func TestHandoffTitleNeverBlocksOnFIFO(t *testing.T) {
	worktree := t.TempDir()
	name := "2026-12-01T10-00-00.000Z_implementer.md"
	dir := filepath.Join(worktree, HandoffDirRelPath)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, name)
	require.NoError(t, syscall.Mkfifo(path, 0o644))
	root, err := os.OpenRoot(worktree)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	done := make(chan string, 1)
	go func() { done <- handoffTitle(root, name) }()
	select {
	case title := <-done:
		assert.Equal(t, name, title)
	case <-time.After(5 * time.Second):
		// Unblock the stuck open so the goroutine ends with the test.
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("the handoff title read blocked on a FIFO")
	}
}
