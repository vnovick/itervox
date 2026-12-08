package orchestrator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestNonStringPriorityDropsLabelNotVerdict: a `priority` that is not a
// string must not make the whole verdict file unparseable — that would lose
// the reviewer's reasons and comments and turn an approve into a block.
// Each value here is one that cannot be a priority (an integer 0..3 is one,
// see TestReviewPriorityAcceptsAnyJSONValue), so the label is dropped.
func TestNonStringPriorityDropsLabelNotVerdict(t *testing.T) {
	for _, priority := range []string{`4`, `true`, `["P3"]`, `{"level":"P1"}`} {
		body := `{"verdict":"approve","reasons":["fine"],"comments":[{"path":"a.go","body":"nit","priority":` + priority + `}]}`
		workdir := t.TempDir()
		writeRawVerdictFile(t, workdir, body)
		got, err := ReadReviewVerdict(workdir, "ENG-1", "security", time.Now())
		require.NoError(t, err, body)
		require.Equal(t, ReviewVerdictApprove, got.Verdict, body)
		require.Equal(t, []string{"fine"}, got.Reasons, body)
		require.Len(t, got.Comments, 1, body)
		require.Equal(t, "nit", got.Comments[0].Body, body)
		require.Empty(t, got.Comments[0].Priority, body)
	}
}

// TestReviewPriorityAcceptsAnyJSONValue pins the decoding of each JSON
// value kind: strings normalized as before, integers 0..3 mapped to P0..P3,
// everything else unprioritised — never an error.
func TestReviewPriorityAcceptsAnyJSONValue(t *testing.T) {
	cases := map[string]string{
		`"p1"`:           "P1",
		`" P2 "`:         "P2",
		`"urgent"`:       "",
		`"3"`:            "",
		`0`:              "P0",
		`1`:              "P1",
		`2.0`:            "P2",
		`3`:              "P3",
		`4`:              "",
		`-1`:             "",
		`1.5`:            "",
		`1e400`:          "",
		`["P3"]`:         "",
		`[]`:             "",
		`{"level":"P1"}`: "",
		`true`:           "",
		`false`:          "",
		`null`:           "",
	}
	for raw, want := range cases {
		var c ReviewComment
		err := json.Unmarshal([]byte(`{"path":"a.go","line":4,"body":"b","priority":`+raw+`}`), &c)
		require.NoError(t, err, raw)
		require.Equal(t, ReviewComment{Path: "a.go", Line: 4, Body: "b", Priority: want}, c, raw)
	}
}

// TestNumericZeroPriorityIsP0: the integer form is a real priority, so an
// approve with `"priority": 0` is a block, like "P0".
func TestNumericZeroPriorityIsP0(t *testing.T) {
	workdir := t.TempDir()
	writeRawVerdictFile(t, workdir, `{"verdict":"approve","comments":[{"path":"a.go","body":"race","priority":0}]}`)
	got, err := ReadReviewVerdict(workdir, "ENG-1", "security", time.Now())
	require.NoError(t, err)
	require.Equal(t, ReviewVerdictBlock, got.Verdict)
	require.Equal(t, "P0", got.Comments[0].Priority)
	require.Equal(t, []string{p0ApproveReason}, got.Reasons)
}

// TestReviewCommentWithoutPriorityUnchanged: a comment without a priority
// decodes and re-encodes exactly as before (no `priority` key), and a
// normalized priority marshals back as its string.
func TestReviewCommentWithoutPriorityUnchanged(t *testing.T) {
	workdir := t.TempDir()
	writeRawVerdictFile(t, workdir, `{"verdict":"approve","reasons":["fine"],"comments":[{"path":"a.go","line":3,"body":"ok"}]}`)
	got, err := ReadReviewVerdict(workdir, "ENG-1", "security", time.Now())
	require.NoError(t, err)
	require.Equal(t, ReviewVerdictApprove, got.Verdict)
	require.Equal(t, []string{"fine"}, got.Reasons)
	require.Equal(t, []ReviewComment{{Path: "a.go", Line: 3, Body: "ok"}}, got.Comments)

	out, err := json.Marshal(got.Comments[0])
	require.NoError(t, err)
	require.JSONEq(t, `{"path":"a.go","line":3,"body":"ok"}`, string(out))

	var c ReviewComment
	require.NoError(t, json.Unmarshal([]byte(`{"path":"a.go","body":"n","priority":3}`), &c))
	out, err = json.Marshal(c)
	require.NoError(t, err)
	require.JSONEq(t, `{"path":"a.go","body":"n","priority":"P3"}`, string(out))

	// A malformed comment (not an object) is still an error.
	require.Error(t, json.Unmarshal([]byte(`"just text"`), &c))
}
