package memory

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScoreTextsIsMemorySearchBM25: ScoreTexts scores plain texts as a
// memory search scores entries (the same stems, stop words and IDF): a
// document that shares no word scores 0, a weighted field outranks the same
// word in plain text, and an entry scored as text gets the score
// SearchEntries gives it in the same corpus.
func TestScoreTextsIsMemorySearchBM25(t *testing.T) {
	scores := ScoreTexts("rounding invoice totals", [][]WeightedText{
		{{Text: "Totals are rounded half-up on every invoice", Weight: 1}},
		{{Text: "Postgres runs in docker locally", Weight: 1}},
		nil,
	})
	require.Len(t, scores, 3)
	assert.Positive(t, scores[0], "stems meet: rounding/rounded, totals")
	assert.Zero(t, scores[1], "no shared word")
	assert.Zero(t, scores[2], "an empty document")

	// Two documents of the same length: the one with the word in its
	// weighted field (a title) ranks first.
	scores = ScoreTexts("csv", [][]WeightedText{
		{{Text: "Download button", Weight: 3}, {Text: "Adds a CSV export", Weight: 1}},
		{{Text: "CSV export", Weight: 3}, {Text: "Adds a download button", Weight: 1}},
	})
	assert.Greater(t, scores[1], scores[0], "a weighted field counts more")
	assert.Positive(t, scores[0])

	assert.Equal(t, []float64{0, 0}, ScoreTexts("the and for", [][]WeightedText{{{Text: "the and for"}}, {{Text: "x"}}}),
		"a query of stop words matches nothing")

	// The same corpus as entries: SearchEntries's BM25 scores are the same
	// numbers (the profile is a query word there, so both use none that
	// occurs in the corpus).
	entries := []Entry{
		entry("a", "Deploys are frozen on Fridays"),
		entry("b", "Release notes are written before a deploy"),
	}
	hits, mode := SearchEntries(entries, "deploy friday", "zzz", 2, nil)
	require.Equal(t, SearchBM25, mode)
	require.Len(t, hits, 2)
	got := ScoreTexts("deploy friday zzz", [][]WeightedText{{{Text: entries[0].Text}}, {{Text: entries[1].Text}}})
	byID := map[string]float64{}
	for _, h := range hits {
		byID[h.ID] = h.Score
	}
	assert.InDelta(t, byID["a"], got[0], 1e-9)
	assert.InDelta(t, byID["b"], got[1], 1e-9)
}

// TestMatchSpansFindsTheMatchingWords: MatchSpans returns the byte offsets
// of the words a query matches (stemmed, case-insensitive, stop words and
// short words never), on rune boundaries even after multi-byte text, and
// stops at the limit.
func TestMatchSpansFindsTheMatchingWords(t *testing.T) {
	text := "Ünïcode first. The Rounding of totals: round them."
	spans := MatchSpans(text, "round the totals", 0)
	var words []string
	for _, s := range spans {
		words = append(words, text[s[0]:s[1]])
	}
	assert.Equal(t, []string{"Rounding", "totals", "round"}, words, "'The' is a stop word")
	assert.Len(t, MatchSpans(text, "round", 1), 1, "the limit")
	assert.Nil(t, MatchSpans(text, "a an", 0), "no searchable word")
	assert.Empty(t, MatchSpans(text, "kubernetes", 0))
}

// TestApplicableEntriesFiltersLikeSelection: only active entries in scope
// for the profile, one per id with the project copy winning.
func TestApplicableEntriesFiltersLikeSelection(t *testing.T) {
	entries := []Entry{
		entry("shared", "private copy", func(e *Entry) { e.Scope = ScopePrivate }),
		entry("shared", "project copy"),
		entry("proposed", "not yet", func(e *Entry) { e.Status = StatusProposed }),
		entry("reviewer-only", "for reviewers", func(e *Entry) { e.Profiles = []string{"reviewer"} }),
		entry("all", "for everyone"),
	}
	got := ApplicableEntries(entries, "implementer")
	var texts []string
	for _, e := range got {
		texts = append(texts, e.Text)
	}
	assert.ElementsMatch(t, []string{"project copy", "for everyone"}, texts)
	assert.Len(t, ApplicableEntries(entries, "reviewer"), 3)
	assert.Equal(t, "private copy", entries[0].Text, "the input is not changed")
}
