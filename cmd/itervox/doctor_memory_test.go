package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDoctorReportsUnsetEmbeddingsKey: itervox doctor prints the warning
// for a hybrid-search embeddings api_key naming an unset variable, and
// nothing when the key resolved. It runs the doctor checks on a real
// WORKFLOW.md, so the line that fills the report from the loaded config is
// covered, not only the renderer.
func TestDoctorReportsUnsetEmbeddingsKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ITERVOX_API_TOKEN", "")
	t.Setenv("ITERVOX_TEST_DOCTOR_EMBED_KEY", "")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\n---\nPrompt.\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"), []byte(`{
  "tracker": {"kind": "local"},
  "memory": {"search": "hybrid", "embeddings": {
    "endpoint": "http://127.0.0.1:1/v1/embeddings",
    "api_key": "$ITERVOX_TEST_DOCTOR_EMBED_KEY"
  }}
}`), 0o644))

	report, _ := runDoctorChecks(wf, nil)
	assert.Contains(t, report, "WARNING: memory.embeddings.api_key names $ITERVOX_TEST_DOCTOR_EMBED_KEY, which is not set")

	t.Setenv("ITERVOX_TEST_DOCTOR_EMBED_KEY", "k")
	report, _ = runDoctorChecks(wf, nil)
	assert.NotContains(t, report, "memory.embeddings.api_key")
}
