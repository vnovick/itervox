//go:build unix

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/server"
)

// TestResearchUnreadableHandoffIsRetryable: a handoff the listing shows
// that cannot be read (here its directory lost its search bit; too many
// open files or an I/O error behave the same) is unavailable, a retry, and
// logged: never "no item with that id" for an item the project holds.
func TestResearchUnreadableHandoffIsRetryable(t *testing.T) {
	f := newResearchCorpusFixture(t)
	token := f.grant(t, "ENG-1", "manager", config.AgentActionResearch)
	name := "2026-12-02T10-00-00.000Z_implementer.md"
	hd := filepath.Join(f.worktrees["ENG-4"], ".itervox", "handoff")
	if err := os.Chmod(hd, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hd, 0o755) })
	if _, err := os.Lstat(filepath.Join(hd, name)); err == nil {
		t.Skip("file permissions do not apply to this user (root or CAP_DAC_OVERRIDE)")
	}
	rec := f.post(t, "read-work", "ENG-1", token, map[string]any{"id": "handoff:ENG-4/" + name})
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "source_unavailable")
	assert.NotContains(t, rec.Body.String(), server.ResearchUntrusted)
}
