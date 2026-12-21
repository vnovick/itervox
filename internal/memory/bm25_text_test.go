package memory

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTextTermsMatchTheRankingTokens: TextTerms is the tokenizer memory
// ranking uses (tokens is built on it), with the word each stem came from.
func TestTextTermsMatchTheRankingTokens(t *testing.T) {
	s := "Retries of the CSV exports: embedding, strings and the parser's tests."
	terms := TextTerms(s)
	require.NotEmpty(t, terms)
	stems := make([]string, len(terms))
	for i, term := range terms {
		stems[i] = term.Stem
		assert.Equal(t, stem(term.Word), term.Stem)
	}
	assert.Equal(t, tokens(s), stems)
	assert.Equal(t, Term{Word: "retries", Stem: "retry"}, terms[0])
	assert.Empty(t, TextTerms("the and to of"), "stop words and short words are left out")
}

// TestBM25PrimitivesMatchTheRankingFormula: BM25IDF × BM25TF summed over
// the query terms is what bm25Scores gives, so related work and memory
// search rank with one formula.
func TestBM25PrimitivesMatchTheRankingFormula(t *testing.T) {
	entries := []Entry{
		{Text: "Round invoice totals to the cent"},
		{Text: "Export orders as CSV", Tags: []string{"export"}},
		{Text: "CSV parser for imports; CSV quoting rules"},
	}
	docs := make([]bm25Doc, len(entries))
	var total float64
	for i, e := range entries {
		docs[i] = newBM25Doc(e)
		total += docs[i].len
	}
	q := queryTerms(Target{Title: "CSV export for orders"})
	want := bm25Scores(docs, q)
	avg := total / float64(len(docs))
	for i, d := range docs {
		var got float64
		for _, term := range q {
			df := 0
			for _, other := range docs {
				if other.tf[term.word] > 0 {
					df++
				}
			}
			if d.tf[term.word] > 0 {
				got += term.weight * BM25IDF(len(docs), df) * BM25TF(d.tf[term.word], d.len, avg)
			}
		}
		assert.InDelta(t, want[i], got, 1e-9, "doc %d", i)
	}
	assert.Zero(t, BM25TF(0, 3, 2))
	assert.Zero(t, BM25TF(1, 3, 0))
	assert.Greater(t, BM25IDF(10, 1), BM25IDF(10, 9), "a rarer term weighs more")
	assert.Greater(t, BM25IDF(10, 10), 0.0, "a term in every document still counts a little")
}
