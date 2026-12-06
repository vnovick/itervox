package packs

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestImportZipOfAToolFolderIsNotUnwrapped (C26): a zip whose only entry is
// .claude/ or .claude-plugin/ is content, not a wrapper: import reads it at
// the zip's root, the way a wrapper folder (sec-helper/) is unwrapped.
func TestImportZipOfAToolFolderIsNotUnwrapped(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"claude": {".claude/agents/x.md": "---\nname: x\ndescription: Does x.\n---\nDo x.\n"},
		"claude-plugin": {".claude-plugin/plugin.json": `{"name":"inline","version":"1.0.0",
			"mcpServers":{"db":{"command":"db-mcp","args":["--ro"]}}}`},
		"wrapped claude": {"proj/.claude/agents/x.md": "---\nname: x\ndescription: Does x.\n---\nDo x.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			zp := writeZip(t, func(w *zip.Writer) {
				for rel, c := range files {
					addZipFile(t, w, rel, c)
				}
			})
			r, err := Import(zp, ImportOptions{DaemonVersion: "dev"})
			require.NoError(t, err)
			assert.NotEmpty(t, r.Sources)
			require.NoError(t, r.Check("dev"))
		})
	}
}

// TestZipRootRule (C26): the one rule install and import share.
func TestZipRootRule(t *testing.T) {
	never := func(string) bool { return false }
	for _, tc := range []struct {
		entries []string
		unwrap  bool
	}{
		{[]string{"wrapper/"}, true},
		{[]string{".claude/"}, false},
		{[]string{".claude-plugin/"}, false},
		{[]string{".cursor/"}, false},
		{[]string{".opencode/"}, false},
		{[]string{".agents/"}, false},
		{[]string{".codex/"}, false},
		{[]string{"a/", "b/"}, false},
		{[]string{"file.md"}, false},
	} {
		dir := t.TempDir()
		for _, e := range tc.entries {
			p := filepath.Join(dir, e)
			if e[len(e)-1] == '/' {
				require.NoError(t, os.MkdirAll(p, 0o755))
			} else {
				require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
			}
		}
		root, err := zipRoot(dir, never)
		require.NoError(t, err)
		if tc.unwrap {
			assert.Equal(t, filepath.Join(dir, "wrapper"), root, tc.entries)
		} else {
			assert.Equal(t, dir, root, tc.entries)
		}
		root, err = zipRoot(dir, func(string) bool { return true })
		require.NoError(t, err)
		assert.Equal(t, dir, root, "a root isRoot accepts is never unwrapped")
	}
}
