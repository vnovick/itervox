package orchestrator

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// handoffFixture is an orchestrator whose workspace root holds ENG-1's
// worktree (no git needed to list or read handoffs), and that worktree.
func handoffFixture(t *testing.T) (*Orchestrator, string) {
	t.Helper()
	cfg := automationBaseCfg()
	cfg.Workspace.Root = t.TempDir()
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, workspace.NewManager(cfg))
	wt := filepath.Join(cfg.Workspace.Root, "ENG-1")
	require.NoError(t, os.MkdirAll(wt, 0o755))
	return o, wt
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

// TestHandoffsStayInsideTheWorktree: the handoff listing and OpenHandoff
// read only real files in the worktree's own handoff directory. A
// .itervox/handoff or .itervox that is a symlink (an agent can plant one to
// reach another issue's worktree, or a directory its sandbox hides) lists
// nothing and opens nothing, and a handoff that is a symlink is neither
// listed nor opened.
func TestHandoffsStayInsideTheWorktree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	o, wt := handoffFixture(t)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	writeFile(t, filepath.Join(outside, "private.md"), "# Private\nsecret text\n")
	writeFile(t, filepath.Join(outside, "handoff", "private.md"), "# Private\nsecret text\n")
	notFound := func(name string) {
		t.Helper()
		f, err := OpenHandoff(wt, name)
		if f != nil {
			_ = f.Close()
		}
		assert.ErrorIs(t, err, fs.ErrNotExist, name)
	}

	require.NoError(t, os.MkdirAll(filepath.Join(wt, ".itervox"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(wt, ".itervox", "handoff")))
	assert.Empty(t, o.Handoffs("ENG-1"), "a linked handoff directory lists nothing")
	notFound("private.md")

	require.NoError(t, os.RemoveAll(filepath.Join(wt, ".itervox")))
	require.NoError(t, os.Symlink(outside, filepath.Join(wt, ".itervox")))
	assert.Empty(t, o.Handoffs("ENG-1"), "a linked .itervox lists nothing")
	notFound("private.md")

	require.NoError(t, os.Remove(filepath.Join(wt, ".itervox")))
	hd := filepath.Join(wt, ".itervox", "handoff")
	writeFile(t, filepath.Join(hd, "2026-12-01T10-00-00.000Z_implementer.md"), "# CSV notes\nThe writer quotes every field.\n")
	writeFile(t, filepath.Join(wt, "notes.md"), "# Worktree notes\n")
	require.NoError(t, os.Symlink(filepath.Join("..", "..", "notes.md"), filepath.Join(hd, "linked.md")))
	refs := o.Handoffs("ENG-1")
	require.Len(t, refs, 1, "a linked handoff is not listed")
	assert.Equal(t, HandoffRef{Path: ".itervox/handoff/2026-12-01T10-00-00.000Z_implementer.md", Title: "CSV notes"}, refs[0])
	notFound("linked.md")
	notFound("missing.md")
	notFound("../notes.md")
	f, err := OpenHandoff(wt, "2026-12-01T10-00-00.000Z_implementer.md")
	require.NoError(t, err)
	data, err := io.ReadAll(f)
	require.NoError(t, f.Close())
	require.NoError(t, err)
	assert.Equal(t, "# CSV notes\nThe writer quotes every field.\n", string(data))
}

// TestHandoffNameRoundTrip: ParseHandoffName reads back what
// handoffPathFor writes (a finished run's name and a partial one), so
// research's "written …" and recency follow any change to the name.
func TestHandoffNameRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 4, 5, 123e6, time.UTC)
	name := filepath.Base(handoffPathFor(handoffRunTimestamp(at), "code reviewer"))
	for _, n := range []string{name, strings.TrimSuffix(name, ".md") + ".partial.md"} {
		got, role := ParseHandoffName(n)
		assert.True(t, at.Equal(got), n)
		assert.Equal(t, "code-reviewer", role, n)
	}
	got, role := ParseHandoffName("notes.md")
	assert.True(t, got.IsZero())
	assert.Empty(t, role)
	got, role = ParseHandoffName("yesterday_implementer.md")
	assert.True(t, got.IsZero())
	assert.Equal(t, "implementer", role)
}
