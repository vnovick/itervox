package issueplan

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func intp(i int) *int { return &i }

func TestNormalizeBoundsAndRepairs(t *testing.T) {
	var steps []Step
	for i := 0; i < MaxSteps+3; i++ {
		steps = append(steps, Step{ID: "s1", Title: "  do   a  thing ", Size: "m",
			Files: []string{"./a/b.go", "../escape.go", "/abs/x.go", "a/b.go", "dir/"}})
	}
	c := Normalize(Content{
		Summary: "  sum  ",
		Steps:   append([]Step{{Title: "   "}}, steps...),
		Flow: &Flow{
			Nodes: []FlowNode{{ID: "a", Label: "A", Status: "NEW"}, {ID: "a", Label: "A2", Status: "weird"}, {ID: "b", Label: "B", Status: "external"}, {ID: "x", Label: " "}},
			Edges: []FlowEdge{{From: "a", To: "b", Label: "go", New: true}, {From: "a", To: "b"}, {From: "a", To: "zzz"}, {From: "b", To: "b"}},
		},
		Questions: []Question{
			{ID: "q", Text: "Pick?", Options: []string{"x", "y"}, Recommended: intp(1)},
			{ID: "q", Text: "Again?", Options: []string{"x"}, Recommended: intp(5)},
			{Text: ""},
		},
		Checks: []string{"make verify", "  "},
	})
	assert.Equal(t, "sum", c.Summary)
	require.Len(t, c.Steps, MaxSteps, "an empty title is dropped and the rest cut to the bound")
	assert.Equal(t, "s1", c.Steps[0].ID)
	assert.Equal(t, "s2", c.Steps[1].ID[:2], "duplicate ids are made unique")
	assert.NotEqual(t, c.Steps[0].ID, c.Steps[1].ID)
	assert.Equal(t, "do a thing", c.Steps[0].Title)
	assert.Equal(t, "M", c.Steps[0].Size)
	assert.Equal(t, []string{"a/b.go", "dir/"}, c.Steps[0].Files, "paths leaving the repository are dropped, duplicates merged")

	require.NotNil(t, c.Flow)
	require.Len(t, c.Flow.Nodes, 3, "the blank label is dropped")
	assert.Equal(t, NodeNew, c.Flow.Nodes[0].Status)
	assert.Equal(t, NodeUnchanged, c.Flow.Nodes[1].Status, "an unknown status becomes unchanged")
	assert.NotEqual(t, c.Flow.Nodes[0].ID, c.Flow.Nodes[1].ID)
	require.Len(t, c.Flow.Edges, 1, "duplicates, self-loops and unknown ends are dropped")
	assert.Equal(t, FlowEdge{From: c.Flow.Nodes[0].ID, To: c.Flow.Nodes[2].ID, Label: "go", New: true}, c.Flow.Edges[0])

	require.Len(t, c.Questions, 2)
	require.NotNil(t, c.Questions[0].Recommended)
	assert.Equal(t, 1, *c.Questions[0].Recommended)
	assert.Nil(t, c.Questions[1].Recommended, "a recommendation outside the options is dropped")
	assert.NotEqual(t, c.Questions[0].ID, c.Questions[1].ID)
	assert.Equal(t, []string{"make verify"}, c.Checks)
}

func TestNormalizeRedactsSecrets(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A1b2C3d4", 5)
	c := Normalize(Content{Summary: "token " + secret, Steps: []Step{{Title: "use " + secret}}})
	assert.NotContains(t, c.Summary, secret)
	assert.NotContains(t, c.Steps[0].Title, secret)
}

func TestNormalizeEmptyFlowIsNil(t *testing.T) {
	assert.Nil(t, Normalize(Content{Flow: &Flow{Nodes: []FlowNode{{Label: " "}}}}).Flow)
}

func TestValidIdentifier(t *testing.T) {
	for _, ok := range []string{"ENG-1", "kan_19", "a.b", "X", "#12"} {
		assert.True(t, ValidIdentifier(ok), ok)
	}
	for _, bad := range []string{"", "../x", "a/b", "-x", "a..b", strings.Repeat("a", 65), "a b", "#", "#1a", "##1"} {
		assert.False(t, ValidIdentifier(bad), bad)
	}
}

func TestNormalizeAnswersKeepsKnownQuestions(t *testing.T) {
	p := Plan{Questions: []Question{{ID: "q1", Text: "?"}, {ID: "q2", Text: "?"}}}
	got := NormalizeAnswers(p, map[string]string{"q1": "  yes  please ", "zz": "x", "q2": " "})
	assert.Equal(t, map[string]string{"q1": "yes  please"}, got, "trimmed, kept as typed")
	assert.Nil(t, NormalizeAnswers(p, map[string]string{"zz": "x"}))
}

// An answer in the operator's own words keeps its lines, is redacted and
// is cut to MaxAnswerBytes.
func TestNormalizeAnswersKeepsTheOperatorsOwnWords(t *testing.T) {
	p := Plan{Questions: []Question{{ID: "q1", Text: "?"}}}
	token := "ghp_" + strings.Repeat("a", 36)
	got := NormalizeAnswers(p, map[string]string{"q1": "Neither:\r\n- keep the old API  \n- token " + token + "\n" + strings.Repeat("x", MaxAnswerBytes)})
	assert.True(t, strings.HasPrefix(got["q1"], "Neither:\n- keep the old API\n- token "), got["q1"])
	assert.NotContains(t, got["q1"], token)
	assert.LessOrEqual(t, len(got["q1"]), MaxAnswerBytes)
}

func TestCutKeepsRunes(t *testing.T) {
	assert.Equal(t, "é", Cut("éé", 3))
	assert.Equal(t, "", Cut("é", 1))
}
