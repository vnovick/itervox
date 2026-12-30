package planreply

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func questions() []Question {
	zero := 0
	return []Question{
		{ID: "q1", Text: "Fail after how many tries?", Options: []string{"three tries", "five tries"}, Recommended: &zero},
		{ID: "q2", Text: "Which queue?", Options: []string{"main", "slow"}},
		{ID: "q3", Text: "Anything else?"},
	}
}

// The questions are numbered, their options lettered with the planner's
// pick marked, and the reply instructions follow, in either style.
func TestRenderNumbersQuestionsAndLettersOptions(t *testing.T) {
	md := Render("The planner has 3 questions", questions(), Markdown)
	for _, want := range []string{"The planner has 3 questions", "**Q1.** Fail after how many tries?",
		"- A. three tries (recommended)", "- B. five tries", "**Q2.** Which queue?", "**Q3.** Anything else?", HowToReply} {
		assert.Contains(t, md, want)
	}
	assert.Contains(t, Render("x", questions(), Slack), "*Q2.* Which queue?")
	assert.NotContains(t, Render("x", questions(), Slack), "**Q2.**")
}

// A reply picks options by letter, number or text, answers in own words
// with "other", and sends every other line to the planner as a message.
func TestParseReadsAnswersAndTheMessage(t *testing.T) {
	answers, message := Parse(questions(), "Q1: B\nq2 - 1\nQ3: other — keep the old flag\nAlso, keep it small.")
	assert.Equal(t, map[string]string{"q1": "five tries", "q2": "main", "q3": "keep the old flag"}, answers)
	assert.Equal(t, "Also, keep it small.", message)

	answers, message = Parse(questions(), "Q2: Slow\nQ1. a)\nQ3: just ship it")
	assert.Equal(t, map[string]string{"q1": "three tries", "q2": "slow", "q3": "just ship it"}, answers)
	assert.Empty(t, message)

	answers, message = Parse(questions(), "Looks fine, but split the second step.")
	assert.Nil(t, answers, "plain text is a message")
	assert.Equal(t, "Looks fine, but split the second step.", message)

	answers, message = Parse(questions(), "Q9: A\nQ1:\nQ2: C")
	assert.Equal(t, map[string]string{"q2": "C"}, answers, "an option the question lacks is own words")
	assert.Equal(t, "Q9: A\nQ1:", message, "a question it does not have, or no answer, stays in the message")

	answers, _ = Parse(questions(), strings.Join([]string{"Q1–A", "Q2—other: slow lane"}, "\r\n"))
	assert.Equal(t, map[string]string{"q1": "three tries", "q2": "slow lane"}, answers)

	// A Slack reply box has one line: answers separated by ";".
	answers, message = Parse(questions(), "Q1: B; Q2: other — the slow lane; keep it small;")
	assert.Equal(t, map[string]string{"q1": "five tries", "q2": "the slow lane"}, answers)
	assert.Equal(t, "keep it small", message)
	answers, message = Parse(questions(), "Looks right; ship it")
	assert.Nil(t, answers)
	assert.Equal(t, "Looks right; ship it", message, "a message line is kept as written")
}

// TestParseBoundsWhatItReturns: answers and the message are cut to the
// plan's limits at a character boundary.
func TestParseBoundsWhatItReturns(t *testing.T) {
	long := strings.Repeat("é", MaxAnswerBytes) // two bytes each
	answers, message := Parse(questions(), "Q3: "+long+"\n"+strings.Repeat("ü", MaxMessageBytes))
	assert.Len(t, answers["q3"], MaxAnswerBytes)
	assert.True(t, utf8.ValidString(answers["q3"]))
	assert.Len(t, message, MaxMessageBytes)
	assert.True(t, utf8.ValidString(message))
}
