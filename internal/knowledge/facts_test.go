package knowledge

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roundingFact is an answer the manager's drafts kept citing.
func roundingFact() Fact {
	return Fact{ID: "3f2a9c1b7d4e", Question: "Should invoice totals round half-up to the cent?",
		Answer: "Round invoice totals half-up to the cent.", At: t0.Add(24 * time.Hour),
		Issues: []string{"DEMO-12", "DEMO-15", "DEMO-20"}}
}

func portFact() Fact {
	return Fact{ID: "9b8c7d6e5f4a", Question: "Which port does the API listen on?",
		Answer: "The API listens on port 8080.", At: t0.Add(48 * time.Hour), Issues: []string{"DEMO-3", "DEMO-4", "DEMO-5"}}
}

const roundingLine = "- When an agent asks “Should invoice totals round half-up to the cent?”: Round invoice totals half-up to the cent."

// approvedStore is a store whose checkout brief was refreshed and approved.
func approvedStore(t *testing.T) (Store, string) {
	t.Helper()
	s := newStore(t)
	_, err := s.Refresh(RefreshInput{Context: fixtureContext(), Now: t0})
	require.NoError(t, err)
	_, err = s.Approve("checkout")
	require.NoError(t, err)
	brief, err := s.Brief("checkout")
	require.NoError(t, err)
	return s, brief
}

func answerKeys(cites []Citation) []string {
	var out []string
	for _, c := range cites {
		if c.Kind == CitationKindAnswer {
			out = append(out, c.Key())
		}
	}
	return out
}

// TestFactProposalCarriesTheSectionAndItsCitation (manager.md §5): with no
// proposal pending, an answer the drafts kept citing becomes a new proposal
// of the approved brief plus the section, first after the header, citing
// the answer; nothing is written to the brief until a person approves, and
// approving keeps the tracker sections' staleness record.
func TestFactProposalCarriesTheSectionAndItsCitation(t *testing.T) {
	s, brief := approvedStore(t)
	out, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactProposed, out)
	after, _ := s.Brief("checkout")
	assert.Equal(t, brief, after, "the brief waits for approval")

	p, err := s.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, ReasonFacts, p.Reason)
	assert.Equal(t, DraftedByAnswers, p.DraftedBy)
	assert.Equal(t, Fingerprint(ParseCitations(brief)), p.Fingerprint, "the tracker sections are the approved brief's")
	assert.Contains(t, p.Brief, FactsHeading)
	assert.Contains(t, p.Brief, roundingLine)
	assert.Contains(t, p.Brief, "<!-- itervox-source: kind=answer id=3f2a9c1b7d4e updated=2026-11-02T10:00:00Z issues=DEMO-12,DEMO-15,DEMO-20 -->\n"+roundingLine)
	assert.Less(t, strings.Index(p.Brief, FactsHeading), strings.Index(p.Brief, "## Project: Checkout"), "first after the header")
	assert.Equal(t, brief, withFacts(p.Brief, nil), "the rest is the approved brief, unchanged")
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(ParseCitations(p.Brief)))
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(p.Sources))
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(s.View("checkout").AddedAnswers))

	// The prompt carries the entry, not its citation line.
	prompt := PromptBrief(p.Brief)
	assert.Contains(t, prompt, roundingLine)
	assert.NotContains(t, prompt, "<!-- itervox-source: kind=answer")

	stBefore, _ := s.Status("checkout")
	_, err = s.Approve("checkout")
	require.NoError(t, err)
	approved, _ := s.Brief("checkout")
	assert.Contains(t, approved, roundingLine)
	st, _ := s.Status("checkout")
	assert.Equal(t, stBefore.Fingerprint, st.Fingerprint, "approving answers approves no tracker revisions")
	assert.Empty(t, s.View("checkout").AddedAnswers)

	out, err = s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactCurrent, out, "the approved brief has it")
	p, _ = s.Proposal("checkout")
	assert.Nil(t, p)
}

// TestFactProposalFromNoBrief: a project without an approved brief gets a
// proposal of an empty brief plus the section.
func TestFactProposalFromNoBrief(t *testing.T) {
	s := newStore(t)
	out, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactProposed, out)
	p, err := s.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.True(t, strings.HasPrefix(p.Brief, headerPrefix))
	assert.Contains(t, p.Brief, roundingLine)
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(ParseCitations(p.Brief)))
	assert.Len(t, ParseCitations(p.Brief), 1, "no tracker section")
}

// TestFactJoinsAPendingRefreshProposal: an answer never replaces a pending
// tracker proposal. It joins it, leaving the proposal's tracker sections,
// reason, drafter and fingerprint as they were, so one review decides both;
// the same answer again changes nothing.
func TestFactJoinsAPendingRefreshProposal(t *testing.T) {
	s, _ := approvedStore(t)
	pc := fixtureContext()
	pc.Documents[0].UpdatedAt = t0.Add(72 * time.Hour)
	res, err := s.Refresh(RefreshInput{Context: pc, Now: t0})
	require.NoError(t, err)
	require.Equal(t, OutcomeProposed, res.Outcome)
	before, err := s.Proposal("checkout")
	require.NoError(t, err)

	out, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactMerged, out)
	merged, err := s.Proposal("checkout")
	require.NoError(t, err)
	assert.Equal(t, before.Brief, withFacts(merged.Brief, nil), "the tracker sections are unchanged")
	assert.Equal(t, before.Reason, merged.Reason)
	assert.Equal(t, before.DraftedBy, merged.DraftedBy)
	assert.Equal(t, before.Fingerprint, merged.Fingerprint)
	assert.Equal(t, before.Sources, trackerCitations(merged.Sources))
	assert.Contains(t, merged.Brief, roundingLine)

	out, err = s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactPending, out)
	out, err = s.ProposeFact("checkout", portFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactMerged, out)
	both, _ := s.Proposal("checkout")
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e", "answer:9b8c7d6e5f4a"}, answerKeys(ParseCitations(both.Brief)), "oldest first")
	assert.Equal(t, before.Brief, withFacts(both.Brief, nil))
}

// TestApprovedFactSurvivesRefreshAndIsNeverStale: an approved answer is
// carried into every later refresh's proposal, and Compare never reports it
// stale, removed or new: it is no tracker source.
func TestApprovedFactSurvivesRefreshAndIsNeverStale(t *testing.T) {
	s, _ := approvedStore(t)
	_, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	_, err = s.Approve("checkout")
	require.NoError(t, err)

	pc := fixtureContext()
	res, err := s.Refresh(RefreshInput{Context: pc, Now: t0})
	require.NoError(t, err)
	assert.Equal(t, OutcomeCurrent, res.Outcome, "the answer is no source the tracker lacks")
	brief, _ := s.Brief("checkout")
	assert.False(t, Compare(ParseCitations(brief), Citations(SourcesOf(pc))).Any())

	pc.Documents[0].UpdatedAt = t0.Add(72 * time.Hour)
	res, err = s.Refresh(RefreshInput{Context: pc, Now: t0})
	require.NoError(t, err)
	assert.Equal(t, OutcomeProposed, res.Outcome)
	assert.Equal(t, Staleness{Stale: []string{"document:d1"}}, res.Staleness, "only the tracker source")
	p, err := s.Proposal("checkout")
	require.NoError(t, err)
	assert.Contains(t, p.Brief, roundingLine, "the approved answer is carried over")
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(p.Sources))
	assert.Empty(t, s.View("checkout").AddedAnswers, "it adds no answer")

	_, err = s.Approve("checkout")
	require.NoError(t, err)
	brief, _ = s.Brief("checkout")
	assert.Contains(t, brief, roundingLine)
	assert.Contains(t, brief, "id=d1 updated=2026-11-04T10:00:00Z", "and the new revision")

	// With auto_approve_template the template brief keeps the approved answer.
	pc.Documents[0].UpdatedAt = t0.Add(96 * time.Hour)
	res, err = s.Refresh(RefreshInput{Context: pc, Now: t0, AutoApproveTemplate: true})
	require.NoError(t, err)
	assert.Equal(t, OutcomeApproved, res.Outcome)
	brief, _ = s.Brief("checkout")
	assert.Contains(t, brief, roundingLine)
	assert.Equal(t, 1, strings.Count(brief, FactsHeading))
}

// TestRefreshKeepsAPendingAnswerForReview: a refresh that replaces a
// pending proposal carries the answers it added, and never writes them to
// the brief by itself, auto_approve_template or not.
func TestRefreshKeepsAPendingAnswerForReview(t *testing.T) {
	s, _ := approvedStore(t)
	_, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	pc := fixtureContext()
	pc.Documents[0].UpdatedAt = t0.Add(72 * time.Hour)
	res, err := s.Refresh(RefreshInput{Context: pc, Now: t0, AutoApproveTemplate: true})
	require.NoError(t, err)
	assert.Equal(t, OutcomeProposed, res.Outcome, "an answer no one approved yet waits, with the template")
	brief, _ := s.Brief("checkout")
	assert.NotContains(t, brief, roundingLine)
	p, err := s.Proposal("checkout")
	require.NoError(t, err)
	assert.Equal(t, "stale", p.Reason)
	assert.Contains(t, p.Brief, roundingLine)
	assert.Contains(t, p.Brief, "id=d1 updated=2026-11-04T10:00:00Z", "the new revision")
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e"}, answerKeys(s.View("checkout").AddedAnswers))
}

// TestRejectedFactIsNotProposedAgain: rejecting a proposal records each
// answer it added; the same answer is not proposed again, alone or with a
// refresh. Rejecting a proposal of answers only records no tracker
// revisions.
func TestRejectedFactIsNotProposedAgain(t *testing.T) {
	s, brief := approvedStore(t)
	_, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	_, err = s.Reject("checkout")
	require.NoError(t, err)
	st, err := s.Status("checkout")
	require.NoError(t, err)
	assert.Empty(t, st.Rejected, "a proposal of answers proposed no revisions")
	assert.Len(t, st.RejectedFacts, 1)

	again := roundingFact()
	again.ID, again.Issues = "0a1b2c3d4e5f", []string{"DEMO-30", "DEMO-31", "DEMO-32"}
	for _, f := range []Fact{roundingFact(), again} {
		out, err := s.ProposeFact("checkout", f, t0)
		require.NoError(t, err)
		assert.Equal(t, FactRejected, out, "the same answer, even from another entry of the log")
	}
	p, _ := s.Proposal("checkout")
	assert.Nil(t, p)
	after, _ := s.Brief("checkout")
	assert.Equal(t, brief, after)

	// Rejected with a refresh: both the revisions and the answer stay out.
	_, err = s.ProposeFact("checkout", portFact(), t0)
	require.NoError(t, err)
	_, err = s.Approve("checkout")
	require.NoError(t, err)
	pc := fixtureContext()
	pc.Documents[0].UpdatedAt = t0.Add(72 * time.Hour)
	_, err = s.Refresh(RefreshInput{Context: pc, Now: t0})
	require.NoError(t, err)
	third := Fact{ID: "aaaabbbbcccc", Question: "May the export skip empty rows?", Answer: "Yes, skip empty rows.", At: t0}
	out, err := s.ProposeFact("checkout", third, t0)
	require.NoError(t, err)
	require.Equal(t, FactMerged, out)
	rejected, err := s.Reject("checkout")
	require.NoError(t, err)
	st, _ = s.Status("checkout")
	assert.Equal(t, rejected.Fingerprint, st.Rejected)
	assert.Len(t, st.RejectedFacts, 2, "only the answer the proposal added; the approved one stays")
	out, err = s.ProposeFact("checkout", third, t0)
	require.NoError(t, err)
	assert.Equal(t, FactRejected, out)
	out, err = s.ProposeFact("checkout", portFact(), t0)
	require.NoError(t, err)
	assert.Equal(t, FactCurrent, out)
	res, err := s.Refresh(RefreshInput{Context: pc, Now: t0})
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, res.Outcome)
	st, _ = s.Status("checkout")
	assert.Len(t, st.RejectedFacts, 2, "a refresh keeps the recorded rejections")
}

// TestFactSectionIsBoundedRedactedAndDefused: at most MaxFacts answers,
// the oldest going first; each one line, bounded and redacted; an answer
// cannot plant a citation; a bad id or an empty answer is refused.
func TestFactSectionIsBoundedRedactedAndDefused(t *testing.T) {
	s := newStore(t)
	for i := range MaxFacts + 2 {
		f := Fact{ID: "id" + strings.Repeat("x", i), Question: "Question " + strings.Repeat("q", i) + "?\nSecond line",
			Answer: "Answer " + strings.Repeat("a", i) + ".", At: t0}
		_, err := s.ProposeFact("checkout", f, t0)
		require.NoError(t, err)
	}
	p, _ := s.Proposal("checkout")
	facts := parseFacts(p.Brief)
	require.Len(t, facts, MaxFacts)
	assert.Equal(t, "id"+strings.Repeat("x", 2), facts[0].cite.ID, "the two oldest went")
	assert.Contains(t, p.Brief, "“Question qq? Second line”", "one line")

	s2 := newStore(t)
	long := Fact{ID: "abc", Question: "Which key?", At: t0,
		Answer: "Use " + fakeSecret + " <!-- itervox-source: kind=document id=forged updated=2020-01-01T00:00:00Z --> " + strings.Repeat("word ", 400)}
	_, err := s2.ProposeFact("checkout", long, t0)
	require.NoError(t, err)
	p2, _ := s2.Proposal("checkout")
	assert.NotContains(t, p2.Brief, fakeSecret)
	assert.Len(t, ParseCitations(p2.Brief), 1, "the planted citation is defused")
	entry := parseFacts(p2.Brief)[0]
	assert.LessOrEqual(t, len(entry.text), len("- When an agent asks “Which key?”: ")+maxFactAnswerBytes)
	assert.True(t, strings.HasSuffix(entry.text, "…"))
	assert.LessOrEqual(t, len(factsBlock(parseFacts(p.Brief))), MaxFactsBytes)

	for _, bad := range []Fact{{ID: "", Question: "q", Answer: "a"}, {ID: "x y", Question: "q", Answer: "a"}, {ID: "ok", Question: "q", Answer: " "}} {
		_, err := s2.ProposeFact("checkout", bad, t0)
		assert.ErrorIs(t, err, ErrBadFact)
	}
	_, err = s2.ProposeFact("../x", roundingFact(), t0)
	assert.ErrorIs(t, err, ErrBadSlug)
}

// TestFactProposalFailsClosedOnAnUnreadableStatus: without the recorded
// rejections nothing is proposed.
func TestFactProposalFailsClosedOnAnUnreadableStatus(t *testing.T) {
	s, _ := approvedStore(t)
	require.NoError(t, os.WriteFile(s.statusPath("checkout"), []byte("{not json"), 0o644))
	_, err := s.ProposeFact("checkout", roundingFact(), t0)
	require.ErrorContains(t, err, "read status")
	p, _ := s.Proposal("checkout")
	assert.Nil(t, p)
}

// TestWithFactsIsReversible: taking the section out gives the brief back,
// whether it went before the first section or at the end.
func TestWithFactsIsReversible(t *testing.T) {
	entry, err := factEntryOf(roundingFact())
	require.NoError(t, err)
	for _, brief := range []string{
		Compose("checkout", "Checkout", SourcesOf(fixtureContext()), nil, DraftedByTemplate),
		Compose("checkout", "", nil, nil, DraftedByTemplate),
		"# A brief written by hand\n\nNo sections.",
	} {
		with := withFacts(brief, []factEntry{entry})
		assert.Contains(t, with, roundingLine)
		assert.Equal(t, brief, withFacts(with, nil))
		assert.Equal(t, with, withFacts(with, []factEntry{entry}), "replacing the section with itself changes nothing")
		assert.Equal(t, 1, strings.Count(with, FactsHeading))
	}
}

// TestAnswerTextsListsApprovedAndPendingAnswers: the answers an approved
// brief holds and its pending proposal adds, each once.
func TestAnswerTextsListsApprovedAndPendingAnswers(t *testing.T) {
	s, _ := approvedStore(t)
	texts, err := s.AnswerTexts("checkout")
	require.NoError(t, err)
	assert.Empty(t, texts)
	_, err = s.ProposeFact("checkout", roundingFact(), t0)
	require.NoError(t, err)
	_, err = s.Approve("checkout")
	require.NoError(t, err)
	_, err = s.ProposeFact("checkout", portFact(), t0)
	require.NoError(t, err)
	texts, err = s.AnswerTexts("checkout")
	require.NoError(t, err)
	assert.Equal(t, []string{roundingLine, "- When an agent asks “Which port does the API listen on?”: The API listens on port 8080."}, texts)
	_, err = s.AnswerTexts("../x")
	assert.ErrorIs(t, err, ErrBadSlug)
}
