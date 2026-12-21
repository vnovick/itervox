package orchestrator

import (
	"os"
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
// through the event loop) is logged as the agent's (answers.ViaAgent) and
// is no evidence, and lessons off proposes nothing at all.
func TestRepeatedAnswerCountsOnlyPeople(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	f.o.SetAnswersLog(log)
	q := "Which port does the API listen on?"
	f.state.InputRequiredIssues["ENG-1"] = &InputRequiredEntry{IssueID: "id1", Identifier: "ENG-1",
		Context: agent.InputRequiredSentinel + "\n" + q, SessionID: "s1"}
	require.NoError(t, f.o.ProvideAgentInput("ENG-1", "The API listens on port 8080."))
	f.state = f.o.handleEvent(t.Context(), f.state, <-f.o.events)
	f.o.answersWg.Wait()
	logged, err := log.Read()
	require.NoError(t, err)
	require.Len(t, logged, 1)
	assert.Equal(t, answers.ViaAgent, logged[0].Via, "an agent's provide_input is logged as the agent's")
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

// failuresRecorded drains the failure records waiting for the loop.
func failuresRecorded(o *Orchestrator) []FailureRecord {
	var out []FailureRecord
	for {
		select {
		case ev := <-o.events:
			if ev.Type == EventFailureRecorded && ev.Failure != nil {
				out = append(out, *ev.Failure)
			}
		default:
			return out
		}
	}
}

// TestAnswersGoroutineFailuresAreRecorded: what goes wrong on the answers
// goroutine reaches the failure ring as well as the log: an answer the log
// could not take, a log repeat detection could not read, and a repeated
// answer the memory store could not propose.
func TestAnswersGoroutineFailuresAreRecorded(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	logs := captureSlog(t)
	notADir := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notADir, nil, 0o600))
	f.o.SetAnswersLog(answers.New(filepath.Join(notADir, answers.FileName)))
	answerOn(f, "ENG-1", "Which port?", "8080", "dashboard")
	got := failuresRecorded(f.o)
	require.Len(t, got, 1, "an answer the log could not take")
	assert.Equal(t, []string{"persist", "answers", "ENG-1"}, []string{string(got[0].Kind), got[0].Source, got[0].Identifier})
	assert.Contains(t, got[0].Message, "answered question not logged")

	f.o.proposeRepeatedAnswer(answers.New(t.TempDir()), answers.Entry{Identifier: "ENG-2", Question: "Which port?", Answer: "8080", Via: "dashboard"}, nil)
	got = failuresRecorded(f.o)
	require.Len(t, got, 1, "a log that could not be read")
	assert.Equal(t, []string{"persist", "answers", "ENG-2"}, []string{string(got[0].Kind), got[0].Source, got[0].Identifier})
	assert.Contains(t, got[0].Message, "repeated answers not checked")
	assert.Contains(t, logs.String(), "repeated answers not checked", "logged, not only recorded")

	f.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	require.NoError(t, os.MkdirAll(filepath.Dir(os.Getenv(memory.UserMemoryEnv)), 0o755))
	require.NoError(t, os.WriteFile(os.Getenv(memory.UserMemoryEnv), []byte("<<<<<<< HEAD\n{}\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(filepath.Dir(f.wf), ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(f.wf), ".itervox", "memory.json"), []byte("<<<<<<< HEAD\n{}\n"), 0o600))
	for _, id := range []string{"ENG-1", "ENG-4", "ENG-9"} {
		answerOn(f, id, "Which port does the API listen on?", "The API listens on port 8080.", "dashboard")
	}
	got = failuresRecorded(f.o)
	require.Len(t, got, 1, "a repeated answer the memory store could not propose")
	assert.Equal(t, []string{"persist", "lessons", "ENG-9"}, []string{string(got[0].Kind), got[0].Source, got[0].Identifier})
	assert.Contains(t, got[0].Message, "repeated answer not proposed as memory")
}

// TestRepeatedAnswerFollowsTheLessonsAutoApproval: a repeated answer is
// proposed the way every lesson is (lessonProposeOptions): with
// memory.lessons.auto_approve on for its scope, it is approved at once.
func TestRepeatedAnswerFollowsTheLessonsAutoApproval(t *testing.T) {
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	f.cfg.Memory.Lessons.AutoApprovePrivate = true
	f.o.SetAnswersLog(answers.New(filepath.Join(t.TempDir(), answers.FileName)))
	for _, id := range []string{"ENG-1", "ENG-4", "ENG-9"} {
		answerOn(f, id, "Which port does the API listen on?", "The API listens on port 8080.", "dashboard")
	}
	got := repeatedAnswerLessons(f)
	require.Len(t, got, 1)
	assert.Equal(t, memory.StatusActive, got[0].Status)
	assert.Equal(t, []string{"lesson_proposed:approved"}, feedKinds(f.o))
}
