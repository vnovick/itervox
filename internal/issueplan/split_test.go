package issueplan

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeKeepsOnlyEarlierDependencies(t *testing.T) {
	c := Normalize(Content{Steps: []Step{
		{ID: "a", Title: "A", DependsOn: []string{"b", "a"}}, // forward and self: dropped
		{ID: "b", Title: "B", DependsOn: []string{"a", "a", "zz"}},
		{ID: "a", Title: "C", DependsOn: []string{"a", "b"}}, // duplicate id: renamed, deps to the first a
	}})
	require.Len(t, c.Steps, 3)
	assert.Empty(t, c.Steps[0].DependsOn)
	assert.Equal(t, []string{"a"}, c.Steps[1].DependsOn)
	assert.Equal(t, []string{"a", "b"}, c.Steps[2].DependsOn)
	assert.NotEqual(t, "a", c.Steps[2].ID)
}

func TestSplitPlan(t *testing.T) {
	p := Plan{Identifier: "ENG-1", Summary: "Retry safely.",
		Steps: []Step{
			{ID: "s1", Title: "Lookup", Detail: "by key", Files: []string{"a.go"}},
			{ID: "s2", Title: "Write key"},
			{ID: "s3", Title: "Test", DependsOn: []string{"s1", "s2"}},
		},
		Questions: []Question{{ID: "q1", Text: "Fail?", Options: []string{"yes", "no"}, Recommended: intp(1)}},
		Answers:   map[string]string{"q1": "yes"},
		Checks:    []string{"make verify"}}
	subs := SplitPlan(p, "Fix retries")
	require.Len(t, subs, 3)
	assert.Equal(t, "", subs[0].BlockerStepID)
	assert.Equal(t, "", subs[1].BlockerStepID, "independent steps run in parallel")
	assert.Equal(t, "s2", subs[2].BlockerStepID, "the last dependency in step order is the tracker blocker")
	assert.Equal(t, "Test", subs[2].Title)
	b := subs[2].Body
	for _, want := range []string{"Step 3 of 3 of ENG-1 (Fix retries)", "Do this step only", "## Depends on", "- Step 1: Lookup", "- Step 2: Write key",
		"## The whole change", "Retry safely.", "3. Test ← this issue", "Fail? yes", "`make verify`"} {
		assert.Contains(t, b, want)
	}
	assert.Contains(t, subs[0].Body, "- `a.go`")
	assert.Contains(t, subs[0].Body, "by key")
	assert.NotContains(t, subs[0].Body, "## Depends on")

	p.Steps[0].Detail = strings.Repeat("x", maxSubIssueBody)
	assert.LessOrEqual(t, len(SplitPlan(p, "")[0].Body), maxSubIssueBody+16)
}
