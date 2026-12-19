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
// and is left out; an answer's id is the same on every read.
func TestResearchReadsPeoplesAnswersFromTheLog(t *testing.T) {
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, e := range []answers.Entry{
		{At: at, Identifier: "ENG-1", Question: "Which port?", Answer: "8080", Via: "dashboard"},
		{At: at.Add(time.Hour), Identifier: "ENG-2", Question: "Which port?", Answer: "9090", Via: answers.ViaAgent},
		{At: at.Add(2 * time.Hour), Identifier: "ENG-3", Question: "Round totals?", Answer: "Half-up to the cent.",
			Via: "slack", Draft: answers.DraftAsIs, DraftedBy: "manager"},
	} {
		_, err := log.Append(e)
		require.NoError(t, err)
	}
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

	again, err := src.Answers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, got[0].ID, again[0].ID, "an answer keeps its id")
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
