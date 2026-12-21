package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/related"
)

// TestRelatedWorkFindsAnsweredQuestions (docs/design/manager.md §3.2):
// related work's answers come from the answers log's in-memory copy: the
// questions people answered on other issues that share words with this
// issue, best first and one per issue (its best answer, here neither its
// newest nor its oldest); never this issue's own, never an agent's answer;
// nothing for an empty query or before the log was read.
func TestRelatedWorkFindsAnsweredQuestions(t *testing.T) {
	path := filepath.Join(t.TempDir(), answers.FileName)
	// Recent, relative to now: the log drops entries older than
	// answers.MaxAge, so a fixed date would make this test fail later on.
	at := time.Now().UTC().Add(-time.Hour)
	seed := answers.New(path)
	for _, e := range []answers.Entry{
		{At: at, Identifier: "ENG-1", Question: "Do invoice totals include tax?", Answer: "Invoice totals include tax.", Via: "slack"},
		{At: at.Add(time.Minute), Identifier: "ENG-1", Question: "Should invoice totals round half-up?", Answer: "Round invoice totals half-up to the cent.", Via: "dashboard"},
		{At: at.Add(2 * time.Minute), Identifier: "ENG-1", Question: "Which invoice template do we use?", Answer: "The default one.", Via: "dashboard"},
		{At: at.Add(3 * time.Minute), Identifier: "ENG-2", Question: "Which port does the API use?", Answer: "8080", Via: "dashboard"},
		{At: at.Add(4 * time.Minute), Identifier: "ENG-3", Question: "Should invoice totals round down?", Answer: "No.", Via: answers.ViaAgent},
		{At: at.Add(5 * time.Minute), Identifier: "ENG-5", Question: "Are invoice totals cached?", Answer: "Yes, for a minute.", Via: "dashboard"},
		{At: at.Add(6 * time.Minute), Identifier: "ENG-9", Question: "How do invoice totals round?", Answer: "Half-up.", Via: "tracker"},
	} {
		_, err := seed.Append(e)
		require.NoError(t, err)
	}

	log := answers.New(path) // a restarted daemon: nothing read yet
	src := relatedAnswers{log: func() *answers.Log { return log }}
	q := related.Query{Identifier: "ENG-9", Title: "Invoice totals round wrong", Description: "The invoice totals are off by a cent."}
	assert.Empty(t, src.Answered(q), "before the log is read, nothing (never a file read on the loop)")

	_, err := log.Read()
	require.NoError(t, err)
	got := src.Answered(q)
	require.NotEmpty(t, got)
	ids := make([]string, len(got))
	for i, a := range got {
		ids[i] = a.Identifier
		assert.Positive(t, a.Score)
	}
	assert.Equal(t, []string{"ENG-1", "ENG-5"}, ids, "best first, one per issue; not ENG-9 itself, not the agent's ENG-3, not the unrelated ENG-2")
	assert.Equal(t, "Should invoice totals round half-up?", got[0].Question, "the issue's best answer")
	assert.Greater(t, got[0].Score, got[1].Score)

	assert.Empty(t, src.Answered(related.Query{Identifier: "ENG-9"}), "no title or description: nothing")
	assert.Empty(t, relatedAnswers{}.Answered(q))
}
