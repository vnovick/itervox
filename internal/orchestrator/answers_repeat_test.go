package orchestrator

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/memory"
)

// repeatedAnswerLessons are the repeated-answer lessons in the memory files.
func repeatedAnswerLessons(f *lessonFixture) []memory.Entry {
	var out []memory.Entry
	for _, file := range f.store.List() {
		for _, e := range file.Entries {
			if e.Lesson != nil && e.Lesson.Trigger == memory.TriggerRepeatedAnswer {
				out = append(out, e)
			}
		}
	}
	return out
}

// answer logs a person's (or an agent's) answer to question on identifier.
func answerOn(f *lessonFixture, identifier, question, answer, via string) {
	f.o.recordAnswer(&InputRequiredEntry{Identifier: identifier, Context: agent.InputRequiredSentinel + "\n" + question}, answer, via)
	f.o.answersWg.Wait()
}

// feedKinds drains the off-loop feed events waiting for the loop.
func feedKinds(o *Orchestrator) []string {
	var out []string
	for {
		select {
		case ev := <-o.events:
			if ev.Type == EventFeedRecorded && ev.feed != nil {
				out = append(out, ev.feed.Kind+":"+ev.feed.Payload.Outcome)
			}
		default:
			return out
		}
	}
}

// TestRepeatedAnswerProposesAMemoryEntry (docs/design/manager.md §5): the
// same question answered the same way on three issues proposes one memory
// entry, through the lesson approval flow (proposed, never used until
// approved), with the issues as evidence and a lesson_proposed feed event;
// a fourth answer bumps it instead of adding another.
func TestRepeatedAnswerProposesAMemoryEntry(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	f.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	q := "Should invoice totals round half-up to the cent?"
	answerOn(f, "ENG-1", q, "Round invoice totals half-up to the cent.", "dashboard")
	answerOn(f, "ENG-4", q, "Round invoice totals half-up to the cent.", "slack")
	assert.Empty(t, repeatedAnswerLessons(f), "two issues are not a repeat yet")

	answerOn(f, "ENG-9", q, "Round invoice totals half-up to the cent.", "tracker")
	got := repeatedAnswerLessons(f)
	require.Len(t, got, 1)
	e := got[0]
	assert.Equal(t, memory.StatusProposed, e.Status, "nothing reaches a prompt before an approval")
	assert.Equal(t, "When an agent asks “Should invoice totals round half-up to the cent?”: Round invoice totals half-up to the cent.", e.Text)
	assert.Equal(t, 3, e.Lesson.Evidence)
	assert.Contains(t, e.Lesson.Situation, "ENG-1, ENG-4, ENG-9")
	assert.Equal(t, "ENG-9", e.Source.Issue)
	assert.Equal(t, []string{"lesson_proposed:proposed"}, feedKinds(f.o))

	answerOn(f, "ENG-12", q, "Round invoice totals half-up to the cent.", "dashboard")
	got = repeatedAnswerLessons(f)
	require.Len(t, got, 1, "a repeat bumps the proposal instead of adding another")
	assert.Greater(t, got[0].Lesson.Evidence, 3)
	assert.Empty(t, feedKinds(f.o), "a bump is not a new proposal")
}

// TestRepeatedAnswerKeepsNegation (#382): answers that differ by a "not"
// are opposite answers: neither side reaches three.
func TestRepeatedAnswerKeepsNegation(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	f.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	q := "Should invoice totals round to the cent?"
	answerOn(f, "ENG-1", q, "Round invoice totals to the cent.", "dashboard")
	answerOn(f, "ENG-4", q, "Do not round invoice totals to the cent.", "dashboard")
	answerOn(f, "ENG-9", q, "Round invoice totals to the cent.", "dashboard")
	assert.Empty(t, repeatedAnswerLessons(f))
}

// TestRepeatedAnswerCountsOnlyPeople: an agent's answer (provide_input,
// via "agent") is logged but is no evidence, and lessons off proposes
// nothing at all.
func TestRepeatedAnswerCountsOnlyPeople(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	f.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	q := "Which port does the API listen on?"
	answerOn(f, "ENG-1", q, "The API listens on port 8080.", "agent")
	answerOn(f, "ENG-4", q, "The API listens on port 8080.", "dashboard")
	answerOn(f, "ENG-9", q, "The API listens on port 8080.", "dashboard")
	assert.Empty(t, repeatedAnswerLessons(f), "the agent's answer does not count")

	off := newLessonFixture(t, &agenttest.FakeRunner{})
	off.cfg.Memory.Lessons.Enabled = false
	off.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	for _, id := range []string{"ENG-1", "ENG-4", "ENG-9"} {
		answerOn(off, id, q, "The API listens on port 8080.", "dashboard")
	}
	assert.Empty(t, repeatedAnswerLessons(off), "lessons off: nothing is proposed")
}
