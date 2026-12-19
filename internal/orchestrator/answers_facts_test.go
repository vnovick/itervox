package orchestrator

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/memory"
)

// Answers the manager keeps citing (docs/design/manager.md §5), end to end
// through recordAnswer: the answers log, the signal on the answers
// goroutine, and the brief or memory proposal it makes.

const (
	factQuestion = "Should invoice totals round half-up to the cent?"
	factAnswer   = "Round invoice totals half-up to the cent."
	factDraft    = "Yes: round invoice totals half-up to the cent, as decided on DEMO-9."
)

// Agents word the same question differently on each issue, so the
// repeated-answer check (which groups questions) stays out of these tests.
var draftQuestions = []string{
	"Which rounding do the invoice totals use?",
	"How are cents handled on the export page?",
	"Do the line items keep fractions of a cent?",
	"What precision should the PDF summary show?",
	"Is banker's rounding expected for refunds?",
}

// newFactFixture is a lesson fixture (memory and lessons on) with project
// briefs on and an answers log.
func newFactFixture(t *testing.T) (*lessonFixture, *answers.Log, knowledge.Store) {
	t.Helper()
	f := newLessonFixture(t, &agenttest.FakeRunner{})
	f.cfg.Knowledge = knowledgeOnCfg()
	l := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	f.o.SetAnswersLog(l)
	return f, l, knowledge.Store{WorkflowPath: f.wf}
}

// personAnswers logs a person's own answer (no draft) on issue and returns
// the answer's id in the log.
func personAnswers(t *testing.T, f *lessonFixture, l *answers.Log, issue, project, question, answer string) string {
	t.Helper()
	f.o.recordAnswer(&InputRequiredEntry{Identifier: issue, Context: agent.InputRequiredSentinel + "\n" + question, ProjectSlug: project}, answer, "dashboard")
	f.o.answersWg.Wait()
	entries, err := l.Read()
	require.NoError(t, err)
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Identifier == issue && entries[i].Answer == answer {
			return answers.EntryID(entries[i])
		}
	}
	t.Fatalf("%s's answer is not in the log", issue)
	return ""
}

// sendsDraft logs the answer sent on issue to a question that had the
// manager's draft citing sources: sent is what the person sent, via how.
func sendsDraft(f *lessonFixture, issue, project, question, sent, via string, sources ...string) {
	f.o.recordAnswer(&InputRequiredEntry{
		Identifier: issue, Context: agent.InputRequiredSentinel + "\n" + question, ProjectSlug: project,
		Suggestion: &InputSuggestion{Text: factDraft, Sources: sources, DraftedBy: "manager"},
	}, sent, via)
	f.o.answersWg.Wait()
}

// feedEvents drains the feed events waiting for the loop.
func feedEvents(o *Orchestrator) []FeedEvent {
	var out []FeedEvent
	for {
		select {
		case ev := <-o.events:
			if ev.Type == EventFeedRecorded && ev.feed != nil {
				out = append(out, *ev.feed)
			}
		default:
			return out
		}
	}
}

func lessonsWithTrigger(f *lessonFixture, trigger memory.LessonTrigger) []memory.Entry {
	var out []memory.Entry
	for _, file := range f.store.List() {
		for _, e := range file.Entries {
			if e.Lesson != nil && e.Lesson.Trigger == trigger {
				out = append(out, e)
			}
		}
	}
	return out
}

// TestManagerFactOnThreeIssuesProposesABriefSection: drafts on three issues
// of a project that cite the same earlier answer, sent as they were or
// edited, propose one brief section citing that answer, with one
// brief_proposed feed event that carries no text; two issues propose
// nothing, and nothing is written to the brief.
func TestManagerFactOnThreeIssuesProposesABriefSection(t *testing.T) {
	f, l, store := newFactFixture(t)
	id := personAnswers(t, f, l, "DEMO-9", "checkout", factQuestion, factAnswer)
	cite := answers.SourcePrefix + id
	sendsDraft(f, "DEMO-12", "checkout", draftQuestions[0], factDraft, "slack", "issue:DEMO-9", cite)
	sendsDraft(f, "DEMO-15", "checkout", draftQuestions[1], factDraft+" Thanks.", "dashboard", cite)
	p, err := store.Proposal("checkout")
	require.NoError(t, err)
	assert.Nil(t, p, "two issues are not three")
	assert.Empty(t, feedEvents(f.o))

	sendsDraft(f, "DEMO-20", "checkout", draftQuestions[2], factDraft, "tracker", cite)
	p, err = store.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, knowledge.ReasonFacts, p.Reason)
	assert.Contains(t, p.Brief, knowledge.FactsHeading)
	assert.Contains(t, p.Brief, "- When an agent asks “"+factQuestion+"”: "+factAnswer, "the cited answer, not the drafts")
	assert.Contains(t, p.Brief, "kind=answer id="+id)
	assert.Contains(t, p.Brief, "issues=DEMO-12,DEMO-15,DEMO-20")
	brief, err := store.Brief("checkout")
	require.NoError(t, err)
	assert.Empty(t, brief, "nothing is written to the brief before an approval")
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerManagerFact), "a brief applies: no memory entry")

	evs := feedEvents(f.o)
	require.Len(t, evs, 1)
	ev := evs[0]
	assert.Equal(t, FeedBriefProposed, ev.Kind)
	assert.Equal(t, "DEMO-20", ev.Identifier)
	assert.Equal(t, FeedPayload{Outcome: knowledge.FactProposed, Kind: knowledge.CitationKindAnswer, Project: "checkout"}, ev.Payload)
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "cent", "never the text")

	// A fourth issue adds nothing new, and fires no event.
	sendsDraft(f, "DEMO-21", "checkout", draftQuestions[3], factDraft, "slack", cite)
	assert.Empty(t, feedEvents(f.o))
	again, _ := store.Proposal("checkout")
	assert.Equal(t, p.Brief, again.Brief)
}

// TestManagerFactCountsOnlyDraftsPeopleSent: a person's own answer over the
// draft and an agent's answer do not count, and the same issue twice counts
// once.
func TestManagerFactCountsOnlyDraftsPeopleSent(t *testing.T) {
	f, l, store := newFactFixture(t)
	cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", "checkout", factQuestion, factAnswer)
	sendsDraft(f, "DEMO-12", "checkout", draftQuestions[0], factDraft, "dashboard", cite)
	sendsDraft(f, "DEMO-12", "checkout", draftQuestions[1], factDraft, "slack", cite)
	sendsDraft(f, "DEMO-15", "checkout", draftQuestions[2], "Ask finance before rounding anything.", "dashboard", cite)
	sendsDraft(f, "DEMO-16", "checkout", draftQuestions[3], factDraft, answers.ViaAgent, cite)
	sendsDraft(f, "DEMO-20", "checkout", draftQuestions[4], factDraft, "dashboard", cite)
	p, err := store.Proposal("checkout")
	require.NoError(t, err)
	assert.Nil(t, p, "DEMO-12 (twice) and DEMO-20 are two issues: the own answer and the agent's do not count")
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerManagerFact))
	assert.Empty(t, feedEvents(f.o))

	sendsDraft(f, "DEMO-22", "checkout", draftQuestions[0], factDraft+" Noted.", "slack", cite)
	p, err = store.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, p, "a third issue that sent the draft, edited")
}

// TestManagerFactWithoutABriefProposesMemory: issues with no tracker
// project (GitHub, local, a Linear issue outside a project), no one
// project with three of them, or briefs off: the answer is proposed as a
// memory entry through the lessons review, and is never a second lesson
// next to a repeated answer for the same answer.
func TestManagerFactWithoutABriefProposesMemory(t *testing.T) {
	for name, tc := range map[string]struct {
		projects  [3]string
		knowledge bool
	}{
		"no project":     {projects: [3]string{"", "", ""}, knowledge: true},
		"two projects":   {projects: [3]string{"checkout", "checkout", "billing"}, knowledge: true},
		"briefs are off": {projects: [3]string{"checkout", "checkout", "checkout"}, knowledge: false},
	} {
		t.Run(name, func(t *testing.T) {
			f, l, store := newFactFixture(t)
			f.cfg.Knowledge.Enabled = tc.knowledge
			cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", tc.projects[0], factQuestion, factAnswer)
			for i, issue := range []string{"DEMO-12", "DEMO-15", "DEMO-20"} {
				sendsDraft(f, issue, tc.projects[i], draftQuestions[i], factDraft, "dashboard", cite)
			}
			got := lessonsWithTrigger(f, memory.TriggerManagerFact)
			require.Len(t, got, 1)
			e := got[0]
			assert.Equal(t, memory.StatusProposed, e.Status, "nothing reaches a prompt before an approval")
			assert.Equal(t, "When an agent asks “"+factQuestion+"”: "+factAnswer, e.Text)
			assert.Contains(t, e.Lesson.Situation, "DEMO-12, DEMO-15, DEMO-20")
			for _, slug := range []string{"checkout", "billing"} {
				p, err := store.Proposal(slug)
				require.NoError(t, err)
				assert.Nil(t, p, "no brief proposal")
			}
			evs := feedEvents(f.o)
			require.Len(t, evs, 1)
			assert.Equal(t, FeedLessonProposed, evs[0].Kind)
			assert.Equal(t, FeedPayload{Outcome: string(memory.LessonProposed), MemoryID: e.ID}, evs[0].Payload)
		})
	}

	// A repeated-answer lesson for the same answer exists: it is bumped,
	// not joined by a second lesson.
	f, l, _ := newFactFixture(t)
	existing, err := f.store.ProposeLesson(memory.RepeatedAnswerEntry(factQuestion, factAnswer, []string{"DEMO-1", "DEMO-4", "DEMO-7"}), memory.ProposeOptions{})
	require.NoError(t, err)
	require.Equal(t, memory.LessonProposed, existing.Outcome)
	cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", "", factQuestion, factAnswer)
	for i, issue := range []string{"DEMO-12", "DEMO-15", "DEMO-20"} {
		sendsDraft(f, issue, "", draftQuestions[i], factDraft, "dashboard", cite)
	}
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerManagerFact), "no duplicate of the repeated answer")
	got := lessonsWithTrigger(f, memory.TriggerRepeatedAnswer)
	require.Len(t, got, 1)
	assert.Equal(t, existing.Entry.ID, got[0].ID)
	assert.Equal(t, existing.Entry.Lesson.Evidence+1, got[0].Lesson.Evidence, "the existing lesson was bumped, once")
	assert.Empty(t, feedEvents(f.o), "a bump is not a new proposal")
}

// TestManagerFactProposesNothingWithLessonsAndBriefsOff: both gates off,
// the log is not even read for it.
func TestManagerFactProposesNothingWithLessonsAndBriefsOff(t *testing.T) {
	f, l, store := newFactFixture(t)
	f.cfg.Knowledge.Enabled = false
	f.cfg.Memory.Lessons.Enabled = false
	cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", "checkout", factQuestion, factAnswer)
	for i, issue := range []string{"DEMO-12", "DEMO-15", "DEMO-20"} {
		sendsDraft(f, issue, "checkout", draftQuestions[i], factDraft, "dashboard", cite)
	}
	p, err := store.Proposal("checkout")
	require.NoError(t, err)
	assert.Nil(t, p)
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerManagerFact))
	assert.Empty(t, feedEvents(f.o))
}

// TestOneProposalPerAnswer: the repeated-answer check and this one never
// propose the same answer twice. Asked the same way each time, the
// question repeats before the drafts reach three issues (the cited answer
// counts as one), so memory has the answer first: the drafts' evidence
// goes to that lesson, once per answer, and no brief section follows.
func TestOneProposalPerAnswer(t *testing.T) {
	f, l, store := newFactFixture(t)
	cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", "checkout", factQuestion, factAnswer)
	sendsDraft(f, "DEMO-12", "checkout", factQuestion, factDraft, "dashboard", cite)
	sendsDraft(f, "DEMO-15", "checkout", factQuestion, factDraft, "dashboard", cite)
	repeated := lessonsWithTrigger(f, memory.TriggerRepeatedAnswer)
	require.Len(t, repeated, 1, "precondition: the question repeated on DEMO-9, DEMO-12 and DEMO-15")
	evidence := repeated[0].Lesson.Evidence
	require.Equal(t, []string{FeedLessonProposed}, kinds(feedEvents(f.o)))

	sendsDraft(f, "DEMO-20", "checkout", factQuestion, factDraft, "dashboard", cite)
	p, err := store.Proposal("checkout")
	require.NoError(t, err)
	assert.Nil(t, p, "memory had the answer first: no brief section too")
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerManagerFact))
	got := lessonsWithTrigger(f, memory.TriggerRepeatedAnswer)
	require.Len(t, got, 1)
	assert.Equal(t, evidence+1, got[0].Lesson.Evidence, "DEMO-20's answer counts once")
	assert.Empty(t, feedEvents(f.o), "a bump is not a new proposal")
}

// TestRepeatedAnswerLeavesTheBriefItsAnswer: once a project's brief holds
// or proposes an answer the manager keeps using, people answering that
// question the same way propose no memory entry for it.
func TestRepeatedAnswerLeavesTheBriefItsAnswer(t *testing.T) {
	f, l, store := newFactFixture(t)
	cite := answers.SourcePrefix + personAnswers(t, f, l, "DEMO-9", "checkout", factQuestion, factAnswer)
	for i, issue := range []string{"DEMO-12", "DEMO-15", "DEMO-20"} {
		sendsDraft(f, issue, "checkout", draftQuestions[i], factDraft, "dashboard", cite)
	}
	p, err := store.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, p, "precondition: the brief proposal")
	feedEvents(f.o)

	personAnswers(t, f, l, "DEMO-30", "checkout", factQuestion, factAnswer)
	personAnswers(t, f, l, "DEMO-31", "checkout", factQuestion, factAnswer)
	assert.Empty(t, lessonsWithTrigger(f, memory.TriggerRepeatedAnswer), "the brief proposes it already")
	assert.Empty(t, feedEvents(f.o))

	// Another project's issues are not covered by this project's brief.
	other, l2, _ := newFactFixture(t)
	personAnswers(t, other, l2, "DEMO-9", "billing", factQuestion, factAnswer)
	personAnswers(t, other, l2, "DEMO-30", "billing", factQuestion, factAnswer)
	personAnswers(t, other, l2, "DEMO-31", "billing", factQuestion, factAnswer)
	assert.Len(t, lessonsWithTrigger(other, memory.TriggerRepeatedAnswer), 1)
}

func kinds(evs []FeedEvent) []string {
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Kind)
	}
	return out
}
