package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/config"
)

func writeRawVerdictFile(t *testing.T, workdir, body string) {
	t.Helper()
	dir := filepath.Join(workdir, filepath.FromSlash(ReviewRelDir("ENG-1", "security")))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ReviewVerdictFileName), []byte(body), 0o644))
}

func TestNormalizeReviewPriority(t *testing.T) {
	for raw, want := range map[string]string{
		"P0": "P0", "p0": "P0", " p1 ": "P1", "P2": "P2", "p3": "P3",
		"": "", "P4": "", "high": "", "0": "", "PP0": "", "P-1": "",
	} {
		require.Equal(t, want, NormalizeReviewPriority(raw), "raw %q", raw)
	}
}

// TestReadReviewVerdictPriority: priorities are optional, normalized, and an
// invalid one drops the label without failing the verdict.
func TestReadReviewVerdictPriority(t *testing.T) {
	now := time.Now()

	t.Run("without priority parses as before", func(t *testing.T) {
		workdir := t.TempDir()
		writeRawVerdictFile(t, workdir, `{"verdict":"approve","reasons":["fine"],"comments":[{"path":"a.go","line":3,"body":"ok"}]}`)
		got, err := ReadReviewVerdict(workdir, "ENG-1", "security", now)
		require.NoError(t, err)
		require.Equal(t, ReviewVerdictApprove, got.Verdict)
		require.Equal(t, []string{"fine"}, got.Reasons)
		require.Equal(t, []ReviewComment{{Path: "a.go", Line: 3, Body: "ok"}}, got.Comments)
	})

	t.Run("odd casing and invalid values", func(t *testing.T) {
		workdir := t.TempDir()
		writeRawVerdictFile(t, workdir, `{"verdict":"block","comments":[
			{"path":"a.go","body":"x","priority":"p1"},
			{"path":"b.go","body":"y","priority":" P3 "},
			{"path":"c.go","body":"z","priority":"urgent"}]}`)
		got, err := ReadReviewVerdict(workdir, "ENG-1", "security", now)
		require.NoError(t, err)
		require.Equal(t, ReviewVerdictBlock, got.Verdict)
		require.Equal(t, "P1", got.Comments[0].Priority)
		require.Equal(t, "P3", got.Comments[1].Priority)
		require.Empty(t, got.Comments[2].Priority)
	})

	t.Run("approve with a P0 comment is a block", func(t *testing.T) {
		workdir := t.TempDir()
		writeRawVerdictFile(t, workdir, `{"verdict":"approve","reasons":["mostly fine"],"comments":[{"path":"a.go","body":"data race","priority":"p0"}]}`)
		got, err := ReadReviewVerdict(workdir, "ENG-1", "security", now)
		require.NoError(t, err)
		require.Equal(t, ReviewVerdictBlock, got.Verdict)
		require.Equal(t, []string{p0ApproveReason, "mostly fine"}, got.Reasons)
		require.Equal(t, "P0", got.Comments[0].Priority)
	})

	t.Run("approve with only P1-P3 comments stays approve", func(t *testing.T) {
		workdir := t.TempDir()
		writeRawVerdictFile(t, workdir, `{"verdict":"approve","comments":[{"path":"a.go","body":"nit","priority":"P3"},{"path":"b.go","body":"later","priority":"P1"}]}`)
		got, err := ReadReviewVerdict(workdir, "ENG-1", "security", now)
		require.NoError(t, err)
		require.Equal(t, ReviewVerdictApprove, got.Verdict)
		require.Empty(t, got.Reasons)
	})
}

// TestP0ApproveCountsAsBlockInQuorum: the quorum itself (not only the file
// reader) counts an approve carrying a P0 comment as a block, so a verdict
// assembled anywhere else still fails closed.
func TestP0ApproveCountsAsBlockInQuorum(t *testing.T) {
	vs := []ReviewVerdict{
		{Profile: "a", Verdict: ReviewVerdictApprove, Comments: []ReviewComment{{Path: "x.go", Body: "b", Priority: "p0"}}},
		{Profile: "b", Verdict: ReviewVerdictApprove, Comments: []ReviewComment{{Path: "y.go", Body: "n", Priority: "P3"}}},
	}
	out := EvaluateReviewQuorum(vs, config.ReviewQuorumAnyBlock)
	require.True(t, out.Blocked)
	require.Equal(t, 1, out.Blocks)
	require.Equal(t, 1, out.Approvals)

	// finishedVerdict (the event-loop path) records it as a block too, once.
	v := finishedVerdict("a", vs[0], nil, time.Now())
	require.Equal(t, ReviewVerdictBlock, v.Verdict)
	require.Equal(t, []string{p0ApproveReason}, v.Reasons)
	again := finishedVerdict("a", v, nil, time.Now())
	require.Equal(t, []string{p0ApproveReason}, again.Reasons, "normalizing twice must not repeat the reason")
}

// TestReviewVerdictCommentOrdersByPriority: the tracker comment lists line
// comments P0 first, unprioritised last, each with its label, keeping the
// reviewer's order within a priority.
func TestReviewVerdictCommentOrdersByPriority(t *testing.T) {
	v := ReviewVerdict{Verdict: ReviewVerdictBlock, Comments: []ReviewComment{
		{Path: "none.go", Line: 1, Body: "unranked"},
		{Path: "nit.go", Body: "nit", Priority: "P3"},
		{Path: "p1a.go", Line: 2, Body: "first p1", Priority: "P1"},
		{Path: "p0.go", Line: 9, Body: "blocker", Priority: "P0"},
		{Path: "p1b.go", Body: "second p1", Priority: "P1"},
	}}
	body := formatReviewVerdictComment("security", "", v, nil, nil)
	want := []string{
		"- **P0** `p0.go:9` blocker",
		"- **P1** `p1a.go:2` first p1",
		"- **P1** `p1b.go` second p1",
		"- **P3** `nit.go` nit",
		"- `none.go:1` unranked",
	}
	last := -1
	for _, line := range want {
		i := strings.Index(body, line)
		require.Greater(t, i, last, "line %q out of order in:\n%s", line, body)
		last = i
	}
	// The verdict's own comment slice is not reordered.
	require.Equal(t, "none.go", v.Comments[0].Path)
}
