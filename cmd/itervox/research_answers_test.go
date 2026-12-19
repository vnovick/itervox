package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/server"
)

// TestResearchReadsPeoplesAnswersFromTheLog (docs/design/manager.md §4.2):
// research's answers are the answers log's, newest first, with who
// answered and what became of a draft; an agent's answer is no precedent
// and is left out; an answer keeps its id while new answers arrive, since
// read-work looks up the id a search handed out earlier.
func TestResearchReadsPeoplesAnswersFromTheLog(t *testing.T) {
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	// Within the log's age bound whenever the test runs.
	at := time.Now().UTC().Add(-72 * time.Hour).Round(0)
	add := func(entries ...answers.Entry) {
		t.Helper()
		for _, e := range entries {
			_, err := log.Append(e)
			require.NoError(t, err)
		}
	}
	add(answers.Entry{At: at, Identifier: "ENG-1", Question: "Which port?", Answer: "8080", Via: "dashboard"},
		answers.Entry{At: at.Add(time.Hour), Identifier: "ENG-2", Question: "Which port?", Answer: "9090", Via: answers.ViaAgent},
		answers.Entry{At: at.Add(2 * time.Hour), Identifier: "ENG-3", Question: "Round totals?", Answer: "Half-up to the cent.",
			Via: "slack", Draft: answers.DraftAsIs, DraftedBy: "manager"})
	src := logAnswers{log: func() *answers.Log { return log }}
	got, err := src.Answers(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 2, "the agent's answer is left out")
	assert.Equal(t, "ENG-3", got[0].Identifier, "newest first")
	assert.Equal(t, "a person (slack), sending the drafted answer as it was", got[0].AnsweredBy)
	assert.Equal(t, "ENG-1", got[1].Identifier)
	assert.Equal(t, "a person (dashboard)", got[1].AnsweredBy)
	assert.Equal(t, at, got[1].AnsweredAt)
	assert.Len(t, got[0].ID, 12)
	assert.NotEqual(t, got[0].ID, got[1].ID)

	// People answer again between a search and a read.
	add(answers.Entry{At: at.Add(3 * time.Hour), Identifier: "ENG-4", Question: "Which port?", Answer: "8080", Via: "dashboard"},
		answers.Entry{At: at.Add(4 * time.Hour), Identifier: "ENG-5", Question: "Round totals?", Answer: "Half-up.", Via: "tracker"})
	again, err := src.Answers(t.Context())
	require.NoError(t, err)
	require.Len(t, again, 4)
	ids := map[string]string{}
	for _, a := range again {
		ids[a.Identifier] = a.ID
	}
	for _, a := range got {
		assert.Equal(t, a.ID, ids[a.Identifier], "%s keeps its id", a.Identifier)
	}
	assert.Len(t, ids, 4, "every answer has its own id")
}

// TestResearchAnswerIDIsTheOneDraftsCite: the work id research offers for
// an answer is the source a draft cites it by (answers.SourcePrefix +
// answers.EntryID), so the answers log can count the drafts that cite it.
func TestResearchAnswerIDIsTheOneDraftsCite(t *testing.T) {
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	stored, err := log.Append(answers.Entry{At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Identifier: "ENG-1",
		Question: "Round totals?", Answer: "Half-up to the cent.", Via: "dashboard"})
	require.NoError(t, err)
	got, err := logAnswers{log: func() *answers.Log { return log }}.Answers(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	workID := server.WorkID(server.WorkKindAnswer, got[0].ID)
	assert.Equal(t, answers.SourcePrefix+answers.EntryID(stored), workID)
	id, ok := answers.CitedAnswer(workID)
	require.True(t, ok)
	assert.Equal(t, got[0].ID, id)
}
