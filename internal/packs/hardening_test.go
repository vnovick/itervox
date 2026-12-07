package packs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
)

// TestRemoveRefusesAVersionThatIsNotOne: a version that is not a semantic
// version written exactly never reaches os.RemoveAll, so `pack remove
// NAME@..`, `NAME@.`, an absolute path or a `../` path deletes nothing.
func TestRemoveRefusesAVersionThatIsNotOne(t *testing.T) {
	wf := testProject(t, "")
	installFixture(t, wf, designPackFiles())
	installFixture(t, wf, withManifest(t, `"name": "acme/secfix"`, `"name": "acme/other"`))
	packsDir := filepath.Join(filepath.Dir(wf), ".itervox", "packs")
	for _, v := range []string{"..", ".", "../..", "../../..", "/", "/etc", "1.2.0/../..", "../secfix/1.2.0", "1.2.0/", " 1.2.0", "1.2", "", `..\..`} {
		err := Remove(wf, "acme/secfix", v)
		require.Error(t, err, "%q", v)
		assert.Contains(t, err.Error(), "not a semantic version", "%q", v)
	}
	for _, name := range []string{"../acme", "acme/../x", "/acme/secfix", "acme"} {
		require.Error(t, Remove(wf, name, "1.2.0"), name)
	}
	for _, d := range []string{"acme/secfix/1.2.0", "acme/other/1.2.0"} {
		assert.DirExists(t, filepath.Join(packsDir, filepath.FromSlash(d)), "%s must survive", d)
	}
	lock, err := ReadLock(wf)
	require.NoError(t, err)
	assert.Len(t, lock.Packs, 2, "no lock entry was dropped")

	dir, err := InstallDir(wf, "acme/secfix", "1.2.0+build.7")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(packsDir, "acme", "secfix"), filepath.Dir(dir), "one level under publisher/name")
}

// TestImportRuleIDsFitThePackPrefix: rule ids are cut so "<short>.<id>"
// is at most 64 characters, stay unique after the cut, and a pack name that
// leaves no room for an id is refused instead of panicking.
func TestImportRuleIDsFitThePackPrefix(t *testing.T) {
	rulesFiles := map[string]string{
		".cursor/rules/style.mdc":                  "Prefer named exports.",
		".cursor/rules/sql.mdc":                    "Never build SQL by concatenation.",
		".cursor/rules/some-long-rule-name-a.mdc":  "A.",
		".cursor/rules/some-long-rule-name-b.mdc":  "B.",
		".cursor/rules/some-long-rule-name-ab.mdc": "AB.",
	}
	for _, n := range []int{63, 64} {
		_, err := Import(writePack(t, rulesFiles), ImportOptions{Name: "acme/" + strings.Repeat("s", n), DaemonVersion: "0.3.5"})
		require.Error(t, err, "short name of %d", n)
		assert.Contains(t, err.Error(), "leaves no room for rule ids")
	}
	for _, n := range []int{62, 50, 45, 17} {
		short := strings.Repeat("s", n)
		r := importFixture(t, rulesFiles, ImportOptions{Name: "acme/" + short})
		_, p := writeImported(t, r)
		l, err := ReadRulesLayer(p.Dir, "rules.json", short)
		require.NoError(t, err, "short name of %d", n)
		require.Len(t, l.Rules, len(rulesFiles), "short name of %d", n)
		seen := map[string]bool{}
		for _, rl := range l.Rules {
			assert.LessOrEqual(t, len(rl.ID), 64, rl.ID)
			assert.False(t, seen[strings.ToLower(rl.ID)], "duplicate %s", rl.ID)
			seen[strings.ToLower(rl.ID)] = true
		}
	}

	// Two ids that differ only past the cut, and a freeName "-2" copy, stay
	// apart: with a 50-character short name the bound is 13.
	id1, ok := fitID("some-long-rule", 13, func(string) bool { return false })
	require.True(t, ok)
	id2, ok := fitID("some-long-rule-2", 13, func(n string) bool { return n == id1 })
	require.True(t, ok)
	assert.Equal(t, "some-long-rul", id1)
	assert.Equal(t, "some-long-r-2", id2)
	// A bound of 1 still finds distinct ids.
	a, _ := fitID("style", 1, func(string) bool { return false })
	b, ok := fitID("sql", 1, func(n string) bool { return n == a })
	require.True(t, ok)
	assert.Equal(t, "s", a)
	assert.Equal(t, "2", b)
}

// TestSemverIdentifiers (semver 2.0 §9, §11): an identifier holding a
// hyphen is alphanumeric and ranks above numeric ones; a numeric
// identifier with a leading zero, or a version part too large for an int,
// is refused; large numeric identifiers compare numerically.
func TestSemverIdentifiers(t *testing.T) {
	assert.Equal(t, 1, mustVersion(t, "1.0.0--1").Compare(mustVersion(t, "1.0.0-0")), `"-1" is alphanumeric`)
	assert.Equal(t, 1, mustVersion(t, "1.0.0-a-1").Compare(mustVersion(t, "1.0.0-999")))
	assert.Equal(t, -1, mustVersion(t, "1.0.0-2").Compare(mustVersion(t, "1.0.0-10")))
	assert.Equal(t, -1, mustVersion(t, "1.0.0-99999999999999999999").Compare(mustVersion(t, "1.0.0-100000000000000000000")), "numeric past int range")
	for _, bad := range []string{"1.0.0-01", "1.0.0-rc.007", "9223372036854775808.0.0", "99999999999999999999.0.0", "1.9223372036854775807.0", "0.0.9223372036854775807"} {
		_, err := ParseVersion(bad)
		assert.Error(t, err, bad)
	}
	for _, bad := range []string{"^9223372036854775807", "~1.9223372036854775807", ">=99999999999999999999"} {
		_, err := ParseRange(bad)
		assert.Error(t, err, bad)
	}
	_, err := ParseVersion("1.0.0-0.1-x")
	assert.NoError(t, err, "a lone zero and a hyphenated identifier are fine")
}

// TestSelectVersion: one choice of an installed version; a nil range takes
// pre-releases too.
func TestSelectVersion(t *testing.T) {
	vs := []string{"1.0.0", "1.2.0", "2.0.0-rc.1", "junk"}
	r, err := ParseRange("^1")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", SelectVersion(vs, &r))
	assert.Equal(t, "2.0.0-rc.1", SelectVersion(vs, nil))
	star, err := ParseRange("*")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", SelectVersion(vs, &star), `"*" matches no pre-release`)
	assert.Empty(t, SelectVersion(nil, nil))
}

// TestConcurrentInstallsKeepEveryLockEntry: installs running at once each
// read, change and write the lock under the lock file's flock, so none
// loses another's entry.
func TestConcurrentInstallsKeepEveryLockEntry(t *testing.T) {
	wf := testProject(t, "")
	const n = 12
	staged := make([]*Staged, n)
	for i := range n {
		s, err := Stage(wf, writePack(t, withManifest(t, `"name": "acme/secfix"`, fmt.Sprintf(`"name": "acme/p%d"`, i))), "0.3.5")
		require.NoError(t, err)
		staged[i] = s
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { _, errs[i] = staged[i].Commit(wf) })
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "pack %d", i)
	}
	lock, err := ReadLock(wf)
	require.NoError(t, err)
	assert.Len(t, lock.Packs, n, "every install's lock entry is kept")

	// Removes at once too.
	for i := range n {
		wg.Go(func() { errs[i] = Remove(wf, fmt.Sprintf("acme/p%d", i), "1.2.0") })
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "remove %d", i)
	}
	lock, err = ReadLock(wf)
	require.NoError(t, err)
	assert.Empty(t, lock.Packs)
}

// TestCommitRollsBackWhenTheLockWriteFails: a version is never left
// installed without its lock entry; a directory left by an install that
// did not finish is named as such, and `pack remove` clears it.
func TestCommitRollsBackWhenTheLockWriteFails(t *testing.T) {
	wf := testProject(t, "")
	s, err := Stage(wf, writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	prev := writeLock
	t.Cleanup(func() { writeLock = prev })
	writeLock = func(string, Lock) error { return errors.New("disk full") }
	_, err = s.Commit(wf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk full")
	assert.Contains(t, err.Error(), "nothing was installed")
	dir := mustInstallDir(t, wf, "acme/secfix", "1.2.0")
	assert.NoDirExists(t, dir, "rolled back")
	writeLock = prev
	_, err = s.Commit(wf)
	require.NoError(t, err, "a retry installs")

	// An orphaned directory (no lock entry) is named as one.
	lock, err := ReadLock(wf)
	require.NoError(t, err)
	lock.Remove("acme/secfix", "1.2.0")
	require.NoError(t, WriteLock(wf, lock))
	_, err = s.Commit(wf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no entry in "+LockFile)
	require.NoError(t, Remove(wf, "acme/secfix", "1.2.0"))
	assert.NoDirExists(t, dir)
}

// TestStageRemovesStaleTempDirs: an install or update removes the
// .staging-* and .installing-* directories an interrupted command left
// behind once they are an hour old, and nothing else.
func TestStageRemovesStaleTempDirs(t *testing.T) {
	wf := testProject(t, "")
	base := filepath.Join(filepath.Dir(wf), ".itervox", "packs")
	old := time.Now().Add(-2 * time.Hour)
	mk := func(rel string, mtime time.Time) string {
		p := filepath.Join(base, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(p, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(p, "f"), []byte("x"), 0o644))
		require.NoError(t, os.Chtimes(p, mtime, mtime))
		return p
	}
	staleStaging := mk(".staging-111", old)
	freshStaging := mk(".staging-222", time.Now())
	staleInstalling := mk("acme/x/.installing-333", old)
	installed := mk("acme/x/1.0.0", old)
	other := mk("notes", old)
	s, err := Stage(wf, writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	s.Cleanup()
	assert.NoDirExists(t, staleStaging)
	assert.NoDirExists(t, staleInstalling)
	assert.DirExists(t, freshStaging, "a younger one may belong to a running command")
	assert.DirExists(t, installed)
	assert.DirExists(t, other)
}

// TestValidateDirNotesNoMCPRouteFromTheRuntimeTable: whether a backend has
// an MCP route is agent.MCPRouteFor's answer; every backend a pack may
// list has one (omp: the worktree's .omp/mcp.json), so a pack with MCP
// servers gets no "no route" note on any of them.
func TestValidateDirNotesNoMCPRouteFromTheRuntimeTable(t *testing.T) {
	p, err := ValidateDir(writePack(t, designPackFiles()), "0.3.5")
	require.NoError(t, err)
	notes := strings.Join(p.Notes, "\n")
	for _, b := range PackBackends {
		assert.NotEmpty(t, agent.MCPRouteFor(b).Kind, b)
		assert.NotContains(t, notes, "backend "+b+" has no MCP delivery route")
	}
}

// TestImportReportsWhatItCouldNotRead: malformed front matter of a command
// or a Cursor rule, and an opencode.json that cannot be read, are in the
// report instead of silently losing what they held.
func TestImportReportsWhatItCouldNotRead(t *testing.T) {
	files := map[string]string{
		".claude/commands/ship.md":  "---\ndescription: [unclosed\n---\nShip it.\n",
		".cursor/rules/style.mdc":   "---\nglobs: {bad\n---\nPrefer named exports.\n",
		".opencode/agents/a.md":     "---\ndescription: A.\n---\nDo A.\n",
		"opencode.json/placeholder": "a directory where the file should be",
	}
	r := importFixture(t, files, ImportOptions{Name: "acme/rep"})
	dropped := strings.Join(r.Dropped, "\n")
	assert.Contains(t, dropped, ".claude/commands/ship.md: front matter not read")
	assert.Contains(t, dropped, ".cursor/rules/style.mdc: front matter not read")
	assert.Contains(t, dropped, "opencode.json: ")
	assert.Contains(t, strings.Join(r.Imported, "\n"), "playbook ship", "the body is still imported")
}

// TestImportReportsAnUnreadableSkillFolder: a skill folder the import
// cannot walk is reported with the error, not as "no SKILL.md" or a short
// file count.
func TestImportReportsAnUnreadableSkillFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder whatever its mode")
	}
	src := writePack(t, map[string]string{
		".agents/skills/notes/SKILL.md":     "---\ndescription: Notes.\n---\nWrite notes.\n",
		".agents/skills/notes/ref/extra.md": "more",
		".agents/skills/other/SKILL.md":     "---\ndescription: Other.\n---\nOther.\n",
	})
	locked := filepath.Join(src, ".agents", "skills", "notes", "ref")
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	r, err := Import(src, ImportOptions{Name: "acme/skl", DaemonVersion: "0.3.5"})
	require.NoError(t, err)
	assert.Contains(t, strings.Join(r.Dropped, "\n"), ".agents/skills/notes/ref: ")
}
