package issueplan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

func TestStoreUpdateLoadDelete(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "plans"))
	_, ok, err := s.Load("ENG-1")
	require.NoError(t, err)
	assert.False(t, ok)

	p, err := s.Update("ENG-1", func(p *Plan, exists bool) error {
		assert.False(t, exists)
		p.Status, p.Revision = StatusDraft, 1
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "ENG-1", p.Identifier)
	assert.Equal(t, Version, p.Version, "the returned plan carries the file format too")
	got, ok, err := s.Load("ENG-1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, Version, got.Version)
	assert.Equal(t, StatusDraft, got.Status)
	info, err := os.Stat(filepath.Join(s.Dir(), "ENG-1.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	_, err = s.Update("ENG-1", func(*Plan, bool) error { return ErrNotDraft })
	assert.ErrorIs(t, err, ErrNotDraft)
	got, _, _ = s.Load("ENG-1")
	assert.Equal(t, StatusDraft, got.Status, "a refused update saves nothing")

	require.NoError(t, s.Delete("ENG-1"))
	require.NoError(t, s.Delete("ENG-1"), "deleting nothing is fine")
	_, ok, _ = s.Load("ENG-1")
	assert.False(t, ok)
}

func TestStoreRefusesBadFiles(t *testing.T) {
	s := NewStore(t.TempDir())
	_, _, err := s.Load("../x")
	assert.ErrorIs(t, err, ErrInvalidIdentifier)
	require.NoError(t, os.WriteFile(filepath.Join(s.Dir(), "ENG-2.json"), []byte(`{"identifier":"ENG-3"}`), 0o600))
	_, _, err = s.Load("ENG-2")
	assert.ErrorContains(t, err, "another issue")
	require.NoError(t, os.WriteFile(filepath.Join(s.Dir(), "ENG-4.json"), []byte(strings.Repeat(" ", maxPlanFileBytes+1)), 0o600))
	_, _, err = s.Load("ENG-4")
	assert.ErrorContains(t, err, "larger than")
}

func TestRenderHandoff(t *testing.T) {
	now := time.Now()
	p := Plan{Identifier: "ENG-1", Revision: 2, Grounded: true, Summary: "Retry safely.", ApprovedAt: &now,
		Steps: []Step{{Title: "Add lookup", Detail: "by key", Files: []string{"a.go"}, Size: "S", Shared: true}},
		Flow:  &Flow{Nodes: []FlowNode{{ID: "a", Label: "Outbox", Status: NodeChanged}, {ID: "b", Label: "Jira", Status: NodeExternal}}, Edges: []FlowEdge{{From: "a", To: "b", Label: "post", New: true}}},
		Questions: []Question{
			{ID: "q1", Text: "Fail?", Options: []string{"yes", "no"}, Recommended: intp(0)},
			{ID: "q2", Text: "Log?", Options: []string{"a", "b"}, Recommended: intp(1)},
			{ID: "q3", Text: "Name?"},
		},
		Answers: map[string]string{"q1": "no"},
		Checks:  []string{"make verify"}, Assumptions: []string{"fits"}, Note: "small please"}
	md := RenderHandoff(p, nil)
	for _, want := range []string{"# Approved plan", "revision 2", "## Summary", "1. **Add lookup** (size S, changes shared code)",
		"Files: `a.go`", "Outbox (changed) → Jira (post) [new]", "Decision: no", "Decision: b (the planner's recommendation",
		"not decided", "## Done means", "`make verify`", "## Assumptions", "small please"} {
		assert.Contains(t, md, want)
	}
	assert.NotContains(t, md, "issue text alone")
	p.Grounded = false
	assert.Contains(t, RenderHandoff(p, nil), "issue text alone")
	p.Summary = strings.Repeat("x", maxHandoffBytes)
	assert.LessOrEqual(t, len(RenderHandoff(p, nil)), maxHandoffBytes+64)
}

func TestTempCheckoutIsThrowaway(t *testing.T) {
	repo := t.TempDir()
	run := func(args ...string) string {
		out, err := gitexec.Command(context.Background(), repo, args...).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "base")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x"), 0o600))
	run("add", "f.txt")
	run("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "f")
	head := run("rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("wip"), 0o600))

	co, cleanup, err := TempCheckout(context.Background(), repo)
	require.NoError(t, err)
	assert.True(t, co.Grounded)
	assert.Equal(t, head, co.BaseCommit)
	_, err = os.Stat(filepath.Join(co.Dir, "f.txt"))
	assert.NoError(t, err, "the checkout has the committed files")
	_, err = os.Stat(filepath.Join(co.Dir, "dirty.txt"))
	assert.True(t, os.IsNotExist(err), "and not the operator's uncommitted ones")
	require.NoError(t, os.WriteFile(filepath.Join(co.Dir, "planner-wrote.txt"), []byte("y"), 0o600))
	cleanup()
	_, err = os.Stat(co.Dir)
	assert.True(t, os.IsNotExist(err), "cleanup removes the checkout")
	assert.NotContains(t, run("worktree", "list"), co.Dir)
	_, err = os.Stat(filepath.Join(repo, "planner-wrote.txt"))
	assert.True(t, os.IsNotExist(err), "nothing reaches the operator's checkout")
	assert.Equal(t, "", run("status", "--porcelain", "--untracked-files=no"))
}

func TestTempCheckoutOutsideGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	co, cleanup, err := TempCheckout(context.Background(), dir)
	require.NoError(t, err)
	assert.False(t, co.Grounded)
	assert.Empty(t, co.BaseCommit)
	entries, err := os.ReadDir(co.Dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
	cleanup()
	_, err = os.Stat(co.Dir)
	assert.True(t, os.IsNotExist(err))
}

// TestSweepStaleCheckouts: a planner checkout left registered by a stopped
// daemon is removed; the operator's own worktrees are not.
func TestSweepStaleCheckouts(t *testing.T) {
	repo := t.TempDir()
	run := func(dir string, args ...string) {
		out, err := gitexec.Command(context.Background(), dir, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run(repo, "init", "-q")
	run(repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "base")
	mine := filepath.Join(t.TempDir(), "feature")
	run(repo, "worktree", "add", "--detach", "--quiet", mine)
	co, _, err := TempCheckout(context.Background(), repo) // cleanup never runs: a killed daemon
	require.NoError(t, err)

	assert.Equal(t, 1, SweepStaleCheckouts(context.Background(), repo))
	_, err = os.Stat(co.Dir)
	assert.True(t, os.IsNotExist(err), "the stale planner checkout is gone")
	_, err = os.Stat(mine)
	assert.NoError(t, err, "the operator's worktree stays")
	assert.Equal(t, 0, SweepStaleCheckouts(context.Background(), repo))
	assert.Equal(t, 0, SweepStaleCheckouts(context.Background(), t.TempDir()), "outside git: nothing to do")
}

// TestStoreListAndApprovedIdentifiers: List reads every plan file (and
// reports an unreadable one); ApprovedIdentifiers names the issues the
// plan gate admits.
func TestStoreListAndApprovedIdentifiers(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	plans, errs := NewStore(filepath.Join(dir, "missing")).List()
	assert.Empty(t, plans)
	assert.Empty(t, errs, "no directory: no plans")

	for _, p := range []Plan{
		{Identifier: "ENG-1", Status: StatusApproved},
		{Identifier: "ENG-2", Status: StatusDraft},
		{Identifier: "ENG-3", Status: StatusSplit, Children: []Child{{StepID: "s1", Identifier: "ENG-4"}, {StepID: "s2"}}},
	} {
		_, err := s.Update(p.Identifier, func(cur *Plan, _ bool) error { *cur = p; return nil })
		require.NoError(t, err)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ENG-9.json"), []byte("{bad"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644))

	plans, errs = s.List()
	assert.Len(t, plans, 3)
	assert.Len(t, errs, 1, "the malformed file is reported")
	var approved []string
	for _, p := range plans {
		approved = append(approved, ApprovedIdentifiers(p)...)
	}
	assert.ElementsMatch(t, []string{"ENG-1", "ENG-3", "ENG-4"}, approved)
	assert.Empty(t, ApprovedIdentifiers(Plan{Identifier: "ENG-5", Status: StatusDrafting}))
}
