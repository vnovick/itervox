package packs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValidateDirDesignPack: the design's example pack, with every file,
// validates; its hash covers every file.
func TestValidateDirDesignPack(t *testing.T) {
	dir := writePack(t, designPackFiles())
	p, err := ValidateDir(dir, "0.3.5")
	require.NoError(t, err)
	assert.Len(t, p.Files, len(designPackFiles()))
	assert.True(t, strings.HasPrefix(p.Hash, "sha256:"))
	assert.Equal(t, []MCPServer{{Name: "osv", Command: "osv-mcp", Args: []string{"--stdio"}, Env: []string{"OSV_TOKEN?"}}}, p.MCPServers)
	for _, n := range p.Notes {
		assert.NotContains(t, n, "omp", "omp is a backend this daemon runs, with an MCP route")
	}
}

func TestCleanRel(t *testing.T) {
	for _, ok := range []string{"a.md", "profiles/fixer/SOUL.md", "evals/", "./rules.json"} {
		_, err := CleanRel(ok)
		assert.NoError(t, err, ok)
	}
	for _, bad := range []string{"", "../x", "a/../../x", "a/..", "/etc/passwd", `a\b`, "C:/x", ".", "a/./.."} {
		_, err := CleanRel(bad)
		assert.Error(t, err, bad)
	}
}

// TestValidateDirRejectsBadFiles: every path and file rule of design §10.
func TestValidateDirRejectsBadFiles(t *testing.T) {
	cases := []struct {
		name string
		edit func(files map[string]string)
		want string
	}{
		{"missing soul", func(f map[string]string) { delete(f, "profiles/fixer/SOUL.md") }, "soul_file"},
		{"empty instructions", func(f map[string]string) { f["profiles/fixer/INSTRUCTIONS.md"] = "  \n" }, "the file is empty"},
		{"path escapes", func(f map[string]string) {
			f[ManifestFile] = strings.Replace(f[ManifestFile], `"rules": "rules.json"`, `"rules": "../rules.json"`, 1)
		}, "no .."},
		{"absolute path", func(f map[string]string) {
			f[ManifestFile] = strings.Replace(f[ManifestFile], `"rules": "rules.json"`, `"rules": "/etc/rules.json"`, 1)
		}, "relative to the pack"},
		{"playbook bad name", func(f map[string]string) {
			f[ManifestFile] = strings.Replace(f[ManifestFile], "playbooks/dependency-cve.md", "playbooks/Dependency CVE.md", 1)
			f["playbooks/Dependency CVE.md"] = "x"
		}, "lower-case name"},
		{"playbook bad front matter", func(f map[string]string) { f["playbooks/dependency-cve.md"] = "---\nkeywords: [\n" }, "frontmatter"},
		{"rules invalid", func(f map[string]string) {
			f["rules.json"] = `{"rules": [{"id": "x", "severity": "maybe", "text": "t"}]}`
		}, "severity"},
		{"rule id too long with prefix", func(f map[string]string) {
			f["rules.json"] = `{"rules": [{"id": "` + strings.Repeat("a", 60) + `", "severity": "must", "text": "t"}]}`
		}, "longer than 64"},
		{"skill without SKILL.md", func(f map[string]string) {
			delete(f, "skills/sarif-reading/SKILL.md")
			f["skills/sarif-reading/notes.md"] = "x"
		}, "no SKILL.md"},
		{"mcp env value", func(f map[string]string) {
			f["mcp.jsonc"] = `{ "servers": { "osv": { "command": "osv-mcp", "env": ["OSV_TOKEN=abc"] } } }`
		}, "names only"},
		{"mcp inline secret", func(f map[string]string) {
			f["mcp.jsonc"] = `{ "servers": { "osv": { "command": "osv-mcp", "token": "abc" } } }`
		}, "a secret is a $VAR reference"},
		{"mcp no command", func(f map[string]string) { f["mcp.jsonc"] = `{ "servers": { "osv": { "args": [] } } }` }, "command is required"},
		{"mcp servers a list", func(f map[string]string) { f["mcp.jsonc"] = `{ "servers": [{ "command": "osv-mcp" }] }` }, "servers must be an object"},
		{"mcp servers a string", func(f map[string]string) { f["mcp.jsonc"] = `{ "servers": "osv" }` }, "not a string"},
		{"mcp servers null", func(f map[string]string) { f["mcp.jsonc"] = `{ "servers": null }` }, "not null"},
		{"automations inline secret", func(f map[string]string) {
			f["automations.jsonc"] = `[{"id": "x", "webhook_secret": "abc"}]`
		}, "a secret is a $VAR reference"},
		{"automations wrong type", func(f map[string]string) { f["automations.jsonc"] = `[1, 2]` }, "automations"},
		{"evals not a dir", func(f map[string]string) {
			delete(f, "evals/README.md")
			f["evals"] = "x"
		}, "not a directory"},
		{"file too large", func(f map[string]string) { f["big.bin"] = strings.Repeat("x", MaxFileBytes+1) }, "larger than"},
		{"no manifest", func(f map[string]string) { delete(f, ManifestFile) }, "no " + ManifestFile},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := designPackFiles()
			c.edit(files)
			_, err := ValidateDir(writePack(t, files), "0.3.5")
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

// TestValidateDirPackSizeCap: the whole pack is bounded (10 MB).
func TestValidateDirPackSizeCap(t *testing.T) {
	files := designPackFiles()
	chunk := strings.Repeat("x", MaxFileBytes)
	for i := range MaxPackBytes/MaxFileBytes + 1 {
		files[filepath.ToSlash(filepath.Join("data", strings.Repeat("f", i+1)))] = chunk
	}
	_, err := ValidateDir(writePack(t, files), "0.3.5")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the pack is larger than")
}

// TestValidateDirSymlinks: a symlink inside the pack is read as its file; one
// leading out of the pack is refused.
func TestValidateDirSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := writePack(t, designPackFiles())
	require.NoError(t, os.Symlink("README.md", filepath.Join(dir, "READ.md")))
	_, err := ValidateDir(dir, "0.3.5")
	require.NoError(t, err)

	outside := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(outside, []byte("x"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "leak.txt")))
	_, err = ValidateDir(dir, "0.3.5")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside the pack")

	// A manifest path through a symlinked directory that leads out.
	dir2 := writePack(t, designPackFiles())
	require.NoError(t, os.RemoveAll(filepath.Join(dir2, "evals")))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir2, "evals")))
	_, err = ValidateDir(dir2, "0.3.5")
	require.Error(t, err)
}

func TestSemverRanges(t *testing.T) {
	cases := []struct {
		rng     string
		in, out []string
	}{
		{"^1.2", []string{"1.2.0", "1.9.9"}, []string{"1.1.9", "2.0.0", "2.0.0-rc.1", "1.3.0-beta"}},
		{"^0.3.5", []string{"0.3.5", "0.3.9"}, []string{"0.4.0", "0.3.4"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.4"}},
		{"~1.2.3", []string{"1.2.3", "1.2.9"}, []string{"1.3.0"}},
		{">=0.3.5", []string{"0.3.5", "1.0.0"}, []string{"0.3.4"}},
		{">=1.0 <2", []string{"1.0.0", "1.5.0"}, []string{"2.0.0", "0.9.0"}},
		{"1.2.0", []string{"1.2.0"}, []string{"1.2.1"}},
		{"1.x", []string{"1.0.0", "1.9.0"}, []string{"2.0.0"}},
		{"*", []string{"0.0.1", "9.9.9"}, []string{"1.0.0-rc.1"}},
		{"^1.0 || ^3.0", []string{"1.1.0", "3.2.0"}, []string{"2.0.0"}},
		{">=2.0.0-rc.1", []string{"2.0.0-rc.1", "2.0.0-rc.2", "2.0.0"}, []string{"2.0.0-beta", "2.1.0-rc.1"}},
		{"<=1.2", []string{"1.2.9"}, []string{"1.3.0"}},
		{">1.2", []string{"1.3.0"}, []string{"1.2.9"}},
	}
	for _, c := range cases {
		r, err := ParseRange(c.rng)
		require.NoError(t, err, c.rng)
		for _, v := range c.in {
			assert.True(t, r.Match(mustVersion(t, v)), "%s should match %s", c.rng, v)
		}
		for _, v := range c.out {
			assert.False(t, r.Match(mustVersion(t, v)), "%s should not match %s", c.rng, v)
		}
	}
	for _, bad := range []string{"", ">=", "^x.y", "1.2.3.4", "|| 1.0.0", "1.2-rc"} {
		_, err := ParseRange(bad)
		assert.Error(t, err, bad)
	}
	assert.Equal(t, -1, mustVersion(t, "1.0.0-alpha").Compare(mustVersion(t, "1.0.0-alpha.1")))
	assert.Equal(t, -1, mustVersion(t, "1.0.0-alpha.1").Compare(mustVersion(t, "1.0.0-beta")))
	assert.Equal(t, -1, mustVersion(t, "1.0.0-rc.1").Compare(mustVersion(t, "1.0.0")))
	assert.Equal(t, 0, mustVersion(t, "v1.0.0+build").Compare(mustVersion(t, "1.0.0")))
}

func mustVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	require.NoError(t, err, s)
	return v
}
