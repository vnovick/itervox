package memory

import (
	"strings"
	"unicode"
)

// Generic text search over memory's BM25, for callers that rank texts that
// are not memory entries (the research agent action ranks the project's
// issues, plans, handoffs, pull requests and answered questions with the
// entries). The words, stemming, stop words, parameters and IDF are exactly
// a memory search's, so one query means the same thing everywhere.

// WeightedText is one field of a document ScoreTexts ranks: its words count
// Weight times (at least once), as an entry's tags count more than its text.
type WeightedText struct {
	Text   string
	Weight int
}

// ScoreTexts scores docs against a free-text query with a memory search's
// BM25. Each document is a list of weighted fields; the query is bounded
// like a memory search's (MaxSearchQueryBytes). It returns one score per
// document, in order: comparable only within one call, and 0 for a document
// that shares no word with the query.
func ScoreTexts(query string, docs [][]WeightedText) []float64 {
	bdocs := make([]bm25Doc, len(docs))
	for i, fields := range docs {
		d := bm25Doc{tf: map[string]float64{}}
		for _, f := range fields {
			weight := float64(max(1, f.Weight))
			for _, w := range tokens(f.Text) {
				d.tf[w] += weight
				d.len += weight
			}
		}
		bdocs[i] = d
	}
	return bm25Scores(bdocs, queryTerms(SearchTarget(query, "")))
}

// MatchSpans returns the byte offsets [start, end) in text of the words
// that match a word of query the way ScoreTexts matches them (the same
// tokens and stems), first to last, at most limit of them (limit <= 0: all).
// The offsets fall on rune boundaries, so a caller can cut a snippet of
// text around the first one.
func MatchSpans(text, query string, limit int) [][2]int {
	want := map[string]bool{}
	for _, w := range tokens(truncateBytes(strings.TrimSpace(query), MaxSearchQueryBytes)) {
		want[w] = true
	}
	if len(want) == 0 {
		return nil
	}
	var out [][2]int
	start := -1
	flush := func(end int) bool {
		if start < 0 {
			return false
		}
		w := strings.ToLower(text[start:end])
		s := start
		start = -1
		if len(w) < 3 || stopWords[w] || !want[stem(w)] {
			return false
		}
		out = append(out, [2]int{s, end})
		return limit > 0 && len(out) >= limit
	}
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if flush(i) {
			return out
		}
	}
	flush(len(text))
	return out
}

// ApplicableEntries returns the entries a run of profile may use, as run
// selection and a memory search see them: active, in scope for the profile,
// one per id (case-insensitive; the project file's copy wins). Unranked.
func ApplicableEntries(entries []Entry, profile string) []Entry {
	return applicable(entries, profile)
}
