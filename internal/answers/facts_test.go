package answers

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var factT0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// earlierAnswer is a person's answer on DEMO-9 that later drafts cite.
func earlierAnswer() Entry {
	return Entry{At: factT0, Identifier: "DEMO-9", Question: "Should totals round half-up to the cent?",
		Answer: "Round totals half-up to the cent.", Via: "dashboard", Project: "checkout"}
}

// citing is an answer on issue whose draft cited cited, sent as draft says.
func citing(issue string, minute int, draft string, cited Entry) Entry {
	return Entry{At: factT0.Add(time.Duration(minute) * time.Minute), Identifier: issue, Question: "Do totals round?",
		Answer: "Yes, half-up to the cent.", Via: "slack", Draft: draft, DraftedBy: "manager",
		Sources: []string{"issue:DEMO-9", SourcePrefix + EntryID(cited)}, Project: "checkout"}
}

// TestNeededFactNeedsDraftsOnThreeIssues: drafts on three issues that cite
// the same earlier answer, sent as they were or edited, make it a needed
// fact, with the cited answer's text and the issues; two issues do not.
func TestNeededFactNeedsDraftsOnThreeIssues(t *testing.T) {
	x := earlierAnswer()
	log := []Entry{x, citing("DEMO-1", 1, DraftAsIs, x), citing("DEMO-4", 2, DraftEdited, x)}
	assert.Empty(t, FindNeededFacts(log, log[2]), "two issues are not three")

	latest := citing("DEMO-7", 3, DraftAsIs, x)
	latest.Project = ""
	got := FindNeededFacts(append(log, latest), latest)
	require.Len(t, got, 1)
	f := got[0]
	assert.Equal(t, EntryID(x), f.ID)
	assert.Equal(t, x.Question, f.Question)
	assert.Equal(t, x.Answer, f.Answer)
	assert.True(t, x.At.Equal(f.At))
	assert.Equal(t, []string{"DEMO-1", "DEMO-4", "DEMO-7"}, f.Issues)
	assert.Equal(t, map[string]string{"DEMO-1": "checkout", "DEMO-4": "checkout"}, f.Projects, "an issue without a recorded project is left out")
	assert.Equal(t, got, FindNeededFacts(log, latest), "latest need not be in the log yet")
}

// TestNeededFactCountsOnlyDraftsPeopleSent: a person's own answer over a
// draft, and an agent's answer, cite nothing that counts.
func TestNeededFactCountsOnlyDraftsPeopleSent(t *testing.T) {
	x := earlierAnswer()
	own := citing("DEMO-4", 2, DraftOwn, x)
	agent := citing("DEMO-5", 3, DraftAsIs, x)
	agent.Via = ViaAgent
	log := []Entry{x, citing("DEMO-1", 1, DraftAsIs, x), own, agent}
	latest := citing("DEMO-7", 4, DraftAsIs, x)
	assert.Empty(t, FindNeededFacts(append(log, latest), latest), "the own answer and the agent's do not count")

	for _, l := range []Entry{own, agent} {
		full := append(log, citing("DEMO-2", 5, DraftAsIs, x), citing("DEMO-3", 6, DraftEdited, x))
		assert.Empty(t, FindNeededFacts(full, l), "%s's answer starts nothing", l.Identifier)
	}
	assert.False(t, CitesAnswers(own))
	assert.False(t, CitesAnswers(agent))
	assert.True(t, CitesAnswers(latest))
}

// TestNeededFactCountsAnIssueOnce: the same issue citing the answer twice
// counts once, and a later citation from an issue that already cited it
// reports nothing new.
func TestNeededFactCountsAnIssueOnce(t *testing.T) {
	x := earlierAnswer()
	log := []Entry{x, citing("DEMO-1", 1, DraftAsIs, x), citing("DEMO-4", 2, DraftAsIs, x)}
	again := citing("DEMO-4", 3, DraftEdited, x)
	assert.Empty(t, FindNeededFacts(append(log, again), again), "DEMO-4 twice is still two issues")

	third := citing("DEMO-7", 4, DraftAsIs, x)
	log = append(log, again, third)
	require.Len(t, FindNeededFacts(log, third), 1)
	fourth := citing("DEMO-1", 5, DraftAsIs, x)
	assert.Empty(t, FindNeededFacts(append(log, fourth), fourth), "DEMO-1 had cited it already")
}

// TestNeededFactNeedsAPersonsAnswerInTheLog: an answer no longer in the
// log's window, or an agent's, is no fact.
func TestNeededFactNeedsAPersonsAnswerInTheLog(t *testing.T) {
	x := earlierAnswer()
	drafts := []Entry{citing("DEMO-1", 1, DraftAsIs, x), citing("DEMO-4", 2, DraftAsIs, x), citing("DEMO-7", 3, DraftAsIs, x)}
	assert.Empty(t, FindNeededFacts(drafts, drafts[2]), "the cited answer left the log")

	agentX := x
	agentX.Via = ViaAgent
	drafts = []Entry{citing("DEMO-1", 1, DraftAsIs, agentX), citing("DEMO-4", 2, DraftAsIs, agentX), citing("DEMO-7", 3, DraftAsIs, agentX)}
	assert.Empty(t, FindNeededFacts(append([]Entry{agentX}, drafts...), drafts[2]), "an agent's answer is no fact")
}
