package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// TestDoctorWarnsWhenRelatedWorkEmbeddingsCannotWork: with related work on
// and memory.search hybrid, itervox doctor warns when no embeddings
// endpoint is set (related work then matches by words alone) and when the
// api_key names an unset variable, whether memory is on or not; with both
// features on it says so once; with search bm25 it says nothing. The
// warning never changes the exit code.
func TestDoctorWarnsWhenRelatedWorkEmbeddingsCannotWork(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ITERVOX_API_TOKEN", "")
	t.Setenv("ITERVOX_TEST_DOCTOR_RELATED_KEY", "")
	t.Setenv("ITERVOX_TEST_DOCTOR_RELATED_SET_KEY", "k")
	doctor := func(memoryOn bool, search, embeddings string) (string, int) {
		t.Helper()
		dir := t.TempDir()
		wf := filepath.Join(dir, "WORKFLOW.md")
		require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\n---\nPrompt.\n"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
		settings := `{
  "tracker": {"kind": "local"},
  "related": {"enabled": true},
  "memory": {"enabled": ` + strconv.FormatBool(memoryOn) + `, "search": "` + search + `"` + embeddings + `}
}`
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"), []byte(settings), 0o644))
		report, code := runDoctorChecks(wf, nil)
		require.Contains(t, report, "schema: OK", "the workflow loads")
		return report, code
	}
	const endpoint = `, "embeddings": {"endpoint": "http://127.0.0.1:1/v1/embeddings"`
	const unsetKey = endpoint + `, "api_key": "$ITERVOX_TEST_DOCTOR_RELATED_KEY"}`
	const setKey = endpoint + `, "api_key": "$ITERVOX_TEST_DOCTOR_RELATED_SET_KEY"}`
	warnings := func(report string) []string {
		var out []string
		for line := range strings.SplitSeq(report, "\n") {
			if strings.HasPrefix(line, "WARNING: memory.") {
				out = append(out, line)
			}
		}
		return out
	}

	report, code := doctor(false, "hybrid", "")
	assert.Equal(t, []string{"WARNING: memory.search is hybrid but memory.embeddings.endpoint is not set: related work matches issues by words alone"},
		warnings(report), "no endpoint, memory off")
	_, clean := doctor(false, "hybrid", setKey)
	assert.Equal(t, clean, code, "the warning never changes the exit code")

	report, code = doctor(false, "hybrid", unsetKey)
	assert.Equal(t, []string{"WARNING: memory.embeddings.api_key names $ITERVOX_TEST_DOCTOR_RELATED_KEY, which is not set: " +
		"embeddings requests carry no key, and related work falls back to words alone if the server needs one"},
		warnings(report), "an unset key, memory off")
	assert.Equal(t, clean, code)

	report, _ = doctor(true, "hybrid", unsetKey)
	got := warnings(report)
	require.Len(t, got, 1, "memory and related work on: said once\n%s", report)
	assert.Contains(t, got[0], "$ITERVOX_TEST_DOCTOR_RELATED_KEY")
	assert.Contains(t, got[0], "memory search and related work fall back to words alone")

	report, _ = doctor(true, "hybrid", "")
	assert.Equal(t, []string{"WARNING: memory.search is hybrid but memory.embeddings.endpoint is not set: related work and memory search match by words alone"},
		warnings(report), "no endpoint, both on: one line")

	for _, embeddings := range []string{"", unsetKey} {
		report, _ = doctor(true, "bm25", embeddings)
		assert.Empty(t, warnings(report), "search bm25 uses no embeddings: %q", embeddings)
	}
	report, _ = doctor(false, "hybrid", setKey)
	assert.Empty(t, warnings(report), "the key resolved")
}
