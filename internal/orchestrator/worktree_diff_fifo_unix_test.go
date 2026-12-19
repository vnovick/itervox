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
// goroutine and Run waits for: it is opened non-blocking and titled by
// its name, unread.
func TestHandoffTitleNeverBlocksOnFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2026-12-01T10-00-00.000Z_implementer.md")
	require.NoError(t, syscall.Mkfifo(path, 0o644))
	done := make(chan string, 1)
	go func() { done <- handoffTitle(path, "fallback") }()
	select {
	case title := <-done:
		assert.Equal(t, "fallback", title)
	case <-time.After(5 * time.Second):
		// Unblock the stuck open so the goroutine ends with the test.
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("the handoff title read blocked on a FIFO")
	}
}
