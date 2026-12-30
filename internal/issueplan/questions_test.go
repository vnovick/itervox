package issueplan

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// The prompt asks for at most the question limit (agent.plan_max_questions,
// #411); with 0 it asks for none, in a first draft and in a conversation.
func TestPromptAsksAtMostTheQuestionLimit(t *testing.T) {
	two, zero := 2, 0
	base := Request{Identifier: "ENG-1", Title: "Fix retries"}
	assert.Contains(t, BuildPrompt(base), "(0 to 3)", "no limit given: the default")

	r := base
	r.QuestionLimit = &two
	assert.Contains(t, BuildPrompt(r), "(0 to 2)")

	r.QuestionLimit = &zero
	p := BuildPrompt(r)
	assert.NotContains(t, p, "(0 to")
	assert.Contains(t, p, "ask none and leave the list empty")
	assert.Contains(t, p, `"questions": [],`)

	prev := Content{Summary: "Do it.", Steps: []Step{{ID: "s1", Title: "Add lookup"}}}
	r.Previous, r.Rounds = &prev, []Round{{Revision: 1, Message: "smaller, please"}}
	p = BuildPrompt(r)
	assert.Contains(t, p, "Ask no questions: list each decision that is still open under assumptions.")
	assert.NotContains(t, p, "Ask new questions only")
	r.QuestionLimit = &two
	assert.Contains(t, BuildPrompt(r), "Ask new questions only about decisions that are still open.")
}

const threeQuestions = `{"summary":"Do it.","steps":[{"id":"s1","title":"Add lookup"}],
"questions":[{"id":"q1","text":"Fail?","options":["yes","no"],"recommended":1},
{"id":"q2","text":"Retry how often?","options":["once","three times"]},
{"id":"q3","text":"Which queue?","options":["a","b"],"recommended":0}],
"assumptions":["the outbox exists"]}`

// A planner that asks past the limit has the extra questions listed first
// under assumptions, with the option it recommended; with 0 the plan asks
// nothing and can be approved without a round of questions.
func TestDraftMovesQuestionsPastTheLimitToAssumptions(t *testing.T) {
	run := func(limit *int) Content {
		t.Helper()
		r := &planRunner{res: agent.TurnResult{ResultText: threeQuestions}}
		c, _, err := Draft(context.Background(), DraftInput{Runner: r, Profile: config.AgentProfile{Command: "claude"},
			Request: Request{Identifier: "ENG-1", QuestionLimit: limit}, Dir: t.TempDir()})
		require.NoError(t, err)
		return c
	}
	assert.Len(t, run(nil).Questions, 3, "no limit given: every question")

	one := 1
	c := run(&one)
	require.Len(t, c.Questions, 1)
	assert.Equal(t, "q1", c.Questions[0].ID)
	assert.Equal(t, []string{
		"Not asked (question limit): Retry how often? Options: once; three times.",
		"Not asked (question limit): Which queue? Assumed: a.",
		"the outbox exists",
	}, c.Assumptions)

	zero := 0
	c = run(&zero)
	assert.Empty(t, c.Questions)
	assert.Len(t, c.Assumptions, 4)
	var p Plan
	p.Apply(c)
	assert.Empty(t, p.Questions, "the saved plan asks nothing")
	assert.Len(t, p.Assumptions, 4)
}
