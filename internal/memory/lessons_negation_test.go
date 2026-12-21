package memory

import (
	"cmp"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLessonAndItsOppositeAreDifferentLessons: lesson similarity keeps
// negation. Dropping "not" (a stop word) and words under three letters
// made "Round totals to the cent" and "Do not round totals to the cent"
// one word set; a text and its opposite now score below
// DuplicateSimilarity, while rewordings of one lesson still match.
func TestLessonAndItsOppositeAreDifferentLessons(t *testing.T) {
	opposites := [][2]string{
		{"Round totals to the cent", "Do not round totals to the cent"},
		{"Always run migrations before tests", "Never run migrations before tests"},
		{"Use tabs for indentation", "Don't use tabs for indentation"},
		{"Retry the upload when it fails", "Do not retry the upload when it fails"},
		{"Use pnpm, not npm", "Use npm, not pnpm"},
		{"Use pnpm instead of npm", "Use npm instead of pnpm"},
		{"Run the tests with the cache", "Run the tests without the cache"},
		{"Keep using console.log for errors", "Stop using console.log for errors"},
		{"Add a regression test for the bug fix before merging the change.", "Do not add a regression test for this bug fix before merging."},
		{"Retry the upload when it fails", "Don’t retry the upload when it fails"},
	}
	for _, p := range opposites {
		assert.Less(t, Similarity(p[0], p[1]), DuplicateSimilarity, "%q vs %q", p[0], p[1])
	}
	same := [][2]string{
		{"Do not retry the upload when it fails", "Never retry the upload when it fails"},
		{"Don't add a dependency for CSV; use the csv helper in src/lib.", "Use the csv helper in src/lib, don't add a CSV dependency"},
		{"Round totals to the cent", "Round totals to the cent, not to the dollar"},
		{"Use the csv helper in src/lib.", "use src/lib csv helper"},
		{"Stop using console.log for errors; use the logger.", "Stop using console.log for errors, use the logger"},
		{"Add a regression test for the bug fix before merging the change.", "Please add a regression test for this bug fix before merging."},
	}
	for _, p := range same {
		assert.GreaterOrEqual(t, Similarity(p[0], p[1]), DuplicateSimilarity, "%q vs %q", p[0], p[1])
	}
}

// TestSignedWordsAgreeWithWordsWithoutNegation: on text with no negation
// the signed word set is the plain one, so every similarity between such
// texts is what it was before negation was kept.
func TestSignedWordsAgreeWithWordsWithoutNegation(t *testing.T) {
	for _, s := range []string{
		"Use the csv helper in src/lib.",
		"Round totals half-up to the cent; the user's locale decides the separator!",
		"When working on issues like “Add the export button”, run make verify before pushing.",
		"Instead, run the migrations first. Rather slow, but safe.",
	} {
		assert.Equal(t, words(s), signedWords(s), "%q", s)
	}
	assert.Equal(t, "-cent -round -totals", normalizeSigned("Do not round totals to the cent."))
	assert.Equal(t, "cent round totals", normalizeSigned("Round totals to the cent."))
	assert.Equal(t, "-npm pnpm", normalizeSigned("Use pnpm, not npm"))
	assert.Equal(t, "-retry -upload error log", normalizeSigned("Do not retry the upload\nLog the error"), "a line break ends the clause")
	assert.Equal(t, "-console -errors -log -using logger", normalizeSigned("Stop using console.log for errors; use the logger."), "a dot inside a word does not")
}

// TestRejectedLessonLeavesItsOppositeProposable: rejecting "Do not round
// totals to the cent" records the signed words, so the opposite lesson
// can still be proposed, while a rewording of the rejected one is still
// suppressed. The file still holds no lesson text.
func TestRejectedLessonLeavesItsOppositeProposable(t *testing.T) {
	s, _, _ := testStore(t)
	rejected := lessonCandidate("Do not round totals to the cent.")
	res, err := s.ProposeLesson(NewLessonEntry(rejected, TemplateDraft(rejected)), ProposeOptions{})
	require.NoError(t, err)
	_, err = s.RejectLesson(res.Entry.ID)
	require.NoError(t, err)
	raw, err := os.ReadFile(RejectedPath(s.WorkflowPath))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"signedCorrection": "-cent -round -totals"`)
	assert.NotContains(t, string(raw), "round totals to the cent", "normalized words only")

	assert.Equal(t, LessonSuppressed, precheck(t, s, "Never round totals to the cent."), "a rewording of the rejected lesson")
	opposite := lessonCandidate("Round totals to the cent.")
	assert.Equal(t, LessonNew, precheck(t, s, opposite.CorrectionText()), "the opposite lesson")
	res2, err := s.ProposeLesson(NewLessonEntry(opposite, TemplateDraft(opposite)), ProposeOptions{})
	require.NoError(t, err)
	assert.Equal(t, LessonProposed, res2.Outcome)
}

// TestLegacyRejectionStillSuppressesBothWays: a rejection recorded before
// signed words existed cannot tell a lesson from its opposite, so it keeps
// suppressing both (fail closed: no lesson the operator may have rejected
// comes back).
func TestLegacyRejectionStillSuppressesBothWays(t *testing.T) {
	s, _, _ := testStore(t)
	text, corr := "When working on this repository, do not round totals to the cent.", "Do not round totals to the cent."
	require.NoError(t, writeRejected(RejectedPath(s.WorkflowPath), []Rejection{{
		Fingerprint: cmp.Or(LessonFingerprint(corr), LessonFingerprint(text)), Text: NormalizeLessonText(text),
		Correction: NormalizeLessonText(corr), Issue: "ENG-1", At: s.now(),
	}}))
	assert.Equal(t, LessonSuppressed, precheck(t, s, corr))
	assert.Equal(t, LessonSuppressed, precheck(t, s, "Round totals to the cent."))
	opposite := lessonCandidate("Round totals to the cent.")
	res, err := s.ProposeLesson(NewLessonEntry(opposite, TemplateDraft(opposite)), ProposeOptions{})
	require.NoError(t, err)
	assert.Equal(t, LessonSuppressed, res.Outcome)

	// A rewording has other words, so another fingerprint: only the
	// near-duplicate match catches it, both ways, and auto-approval never
	// brings it back.
	approve := ProposeOptions{Scope: ScopeProject, AutoApprove: map[Scope]bool{ScopeProject: true, ScopePrivate: true}}
	for _, reworded := range []string{"Do not round the totals to the nearest cent.", "Round the totals to the nearest cent."} {
		require.NotEqual(t, LessonFingerprint(corr), LessonFingerprint(reworded), reworded)
		assert.Equal(t, LessonSuppressed, precheck(t, s, reworded), reworded)
		c := lessonCandidate(reworded)
		res, err := s.ProposeLesson(NewLessonEntry(c, TemplateDraft(c)), approve)
		require.NoError(t, err)
		assert.Equal(t, LessonSuppressed, res.Outcome, reworded)
	}
}

// TestContradictingCorrectionIsANewLesson: a correction that contradicts
// an approved lesson is proposed as a lesson of its own; it is not counted
// as evidence for the lesson it contradicts.
func TestContradictingCorrectionIsANewLesson(t *testing.T) {
	s, _, _ := testStore(t)
	first := lessonCandidate("Retry the upload when it fails.")
	res, err := s.ProposeLesson(NewLessonEntry(first, TemplateDraft(first)),
		ProposeOptions{Scope: ScopeProject, AutoApprove: map[Scope]bool{ScopeProject: true}})
	require.NoError(t, err)
	require.Equal(t, LessonApproved, res.Outcome)

	contra := lessonCandidate("Do not retry the upload when it fails.")
	contra.RunIDs = []string{"run-2"}
	assert.Equal(t, LessonNew, precheck(t, s, contra.CorrectionText()))
	res2, err := s.ProposeLesson(NewLessonEntry(contra, TemplateDraft(contra)), ProposeOptions{})
	require.NoError(t, err)
	assert.Equal(t, LessonProposed, res2.Outcome)
	assert.NotEqual(t, res.Entry.ID, res2.Entry.ID)

	kept, err := s.Get(res.Entry.ID)
	require.NoError(t, err)
	assert.Equal(t, res.Entry.Lesson.Evidence, kept.Lesson.Evidence, "no evidence added to the contradicted lesson")
	assert.Equal(t, []string{"run-1"}, kept.Source.RunIDs)
}
