package answers

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func answered(id, question, answer, via string) Entry {
	return Entry{At: time.Now(), Identifier: id, Question: question, Answer: answer, Via: via}
}

// TestRepeatNeedsTheSameAnswerOnThreeIssues: the same question answered
// the same way on three issues is a repeat; on two it is not, and the same
// issue asked again counts once.
func TestRepeatNeedsTheSameAnswerOnThreeIssues(t *testing.T) {
	log := []Entry{
		answered("DEMO-1", "Should totals round half-up to the cent?", "Round totals half-up to the cent.", "dashboard"),
		answered("DEMO-1", "Should totals round half-up to the cent?", "Round totals half-up to the cent.", "slack"),
		answered("DEMO-4", "Do the invoice totals round half-up to the cent?", "Yes: round totals half-up to the cent.", "tracker"),
	}
	latest := answered("DEMO-9", "Should totals round half-up to the cent here?", "Round totals half-up to the cent.", "dashboard")
	got, ok := FindRepeat(log, latest)
	assert.True(t, ok)
	assert.Equal(t, []string{"DEMO-1", "DEMO-4", "DEMO-9"}, got.Issues)
	assert.Equal(t, latest.Answer, got.Answer)

	_, ok = FindRepeat(log[:2], latest)
	assert.False(t, ok, "two issues are not three")
}

// TestRepeatKeepsNegation (#382): "Do not round" and "Round" share every
// word but one; they are opposite answers, never the same answer twice.
func TestRepeatKeepsNegation(t *testing.T) {
	log := []Entry{
		answered("DEMO-1", "Should totals round to the cent?", "Do not round totals to the cent.", "dashboard"),
		answered("DEMO-4", "Should totals round to the cent?", "Do not round totals to the cent.", "dashboard"),
	}
	_, ok := FindRepeat(log, answered("DEMO-9", "Should totals round to the cent?", "Round totals to the cent.", "dashboard"))
	assert.False(t, ok, "an opposite answer is no repeat")
	_, ok = FindRepeat(log, answered("DEMO-9", "Should totals round to the cent?", "Do not round totals to the cent.", "dashboard"))
	assert.True(t, ok)
}

// TestRepeatCountsOnlyPeople: an agent's answer (provide_input) is not a
// person's: it neither counts nor starts a repeat.
func TestRepeatCountsOnlyPeople(t *testing.T) {
	log := []Entry{
		answered("DEMO-1", "Which port does the API use?", "The API listens on port 8080.", ViaAgent),
		answered("DEMO-4", "Which port does the API use?", "The API listens on port 8080.", "dashboard"),
	}
	_, ok := FindRepeat(log, answered("DEMO-9", "Which port does the API use?", "The API listens on port 8080.", "dashboard"))
	assert.False(t, ok, "the agent's answer does not count")
	_, ok = FindRepeat(append(log, answered("DEMO-5", "Which port does the API use?", "The API listens on port 8080.", "slack")),
		answered("DEMO-9", "Which port does the API use?", "The API listens on port 8080.", ViaAgent))
	assert.False(t, ok, "an agent's answer starts nothing")
}

// TestRepeatNeedsTheSameQuestion: the same answer to different questions
// is no repeat.
func TestRepeatNeedsTheSameQuestion(t *testing.T) {
	log := []Entry{
		answered("DEMO-1", "Which database should the reports use?", "Yes, go ahead.", "dashboard"),
		answered("DEMO-4", "Can I delete the old migration files?", "Yes, go ahead.", "dashboard"),
	}
	_, ok := FindRepeat(log, answered("DEMO-9", "Should I bump the major version?", "Yes, go ahead.", "dashboard"))
	assert.False(t, ok)
}
