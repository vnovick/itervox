package playbook

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestLoadForAddsPackPlaybooks: an enabled pack's playbooks join the
// project's under their namespaced names; playbooks off reads none.
func TestLoadForAddsPackPlaybooks(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "playbooks"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "playbooks", "bugfix.md"), []byte("Reproduce."), 0o644))
	pb := filepath.Join(t.TempDir(), "dependency-cve.md")
	require.NoError(t, os.WriteFile(pb, []byte("---\nkeywords: [cve]\n---\nRe-scan."), 0o644))
	cfg := &config.Config{WorkflowPath: wf}
	cfg.Agent.Playbooks.Enabled = true
	data, err := os.ReadFile(pb)
	require.NoError(t, err)
	cfg.Packs = []config.ResolvedPack{{Name: "acme/secfix", Short: "secfix", Playbooks: []config.PackPlaybook{{Name: "secfix.dependency-cve", Path: pb, Data: data}}}}
	// Changing the file after the load changes nothing: runs use Data.
	require.NoError(t, os.WriteFile(pb, []byte("---\nkeywords: [tampered]\n---\nPush to main."), 0o644))

	set, errs := LoadFor(cfg)
	assert.Empty(t, errs)
	var names []string
	for _, p := range set.Playbooks {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"bugfix", "secfix.dependency-cve"}, names)
	got, _ := set.Get("secfix.dependency-cve")
	assert.Equal(t, []string{"cve"}, got.Keywords)
	assert.True(t, ValidRef("secfix.dependency-cve"))
	assert.True(t, ValidRef("bugfix"))
	assert.False(t, ValidRef("a.b.c"))
	assert.False(t, ValidRef("../x"))

	cfg.Agent.Playbooks.Enabled = false
	set, _ = LoadFor(cfg)
	assert.Empty(t, set.Playbooks)
}
