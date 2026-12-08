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

	"github.com/vnovick/itervox/internal/config"
)

// TestPolicyFingerprintNeverBlocksOnFIFO: a FIFO at a governing path that
// is normally absent (.referee.yml) does not block the fingerprint, which
// startRun computes on the event loop; it is recorded as not a file, so its
// creation still shows as a change.
func TestPolicyFingerprintNeverBlocksOnFIFO(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("prompt"), 0o644))
	o := &Orchestrator{cfg: &config.Config{WorkflowPath: wf}}
	start := o.runPolicyFingerprint("")
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, ".referee.yml"), 0o644))

	done := make(chan policyFingerprint, 1)
	go func() { done <- o.runPolicyFingerprint("") }()
	select {
	case fp := <-done:
		assert.Equal(t, policyNotAFile, fp.files[".referee.yml"])
		assert.Equal(t, []string{".referee.yml"}, policyChanges(start, fp))
	case <-time.After(5 * time.Second):
		// Unblock the stuck open so the goroutine ends with the test.
		if w, err := os.OpenFile(filepath.Join(dir, ".referee.yml"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("the fingerprint blocked on a FIFO at .referee.yml")
	}
}
