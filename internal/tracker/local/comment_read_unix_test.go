//go:build unix

package local

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCommentFoldersHoldOnlyRegularFilesForReading: a FIFO in a comment
// folder is never opened (a read would block the tracker, the event loop's
// reads included), and a symlinked comment file is not followed out of the
// folder: neither is served.
func TestCommentFoldersHoldOnlyRegularFilesForReading(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n")
	folder := filepath.Join(dir, "ITX-1.comments")
	writeRaw(t, filepath.Join(folder, "20261009T120000.000Z-alex-aaaaaa.md"), "Real.\n")
	require.NoError(t, syscall.Mkfifo(filepath.Join(folder, "20261009T120100.000Z-x-bbbbbb.md"), 0o644))
	outside := filepath.Join(t.TempDir(), "secret.md")
	require.NoError(t, os.WriteFile(outside, []byte("Outside the folder.\n"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, "20261009T120200.000Z-y-cccccc.md")))

	done := make(chan []string, 1)
	go func() {
		is, err := tr.FetchIssueDetail(ctx, "ITX-1")
		require.NoError(t, err)
		var bodies []string
		for _, c := range is.Comments {
			bodies = append(bodies, c.Body)
		}
		done <- bodies
	}()
	select {
	case bodies := <-done:
		assert.Equal(t, []string{"Real."}, bodies)
	case <-time.After(5 * time.Second):
		t.Fatal("reading the issue blocked on the FIFO")
	}
}
