package related

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/metrics"
)

// vectorsByText is a VectorLookup over fixed vectors, by issue identifier:
// the vector of each issue's EmbedText.
func vectorsByText(issues []Issue, vecs map[string][]float32) VectorLookup {
	byText := map[string]memory.Vector{}
	for _, is := range issues {
		if v, ok := vecs[is.Identifier]; ok {
			byText[EmbedText(is.Title, is.Description)] = memory.Quantize(v)
		}
	}
	return func(text string) (memory.Vector, bool) {
		v, ok := byText[text]
		return v, ok
	}
}

// reasons maps each item to its reason.
func reasons(items []Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		out[it.Identifier] = it.Reason
	}
	return out
}

// meaningCorpus: DEMO-1 asks about totals a cent short; DEMO-2 shares the
// word "cent" but is about the header; DEMO-3 shares no word with it but
// means the same (money); DEMO-4 shares a word and means the same; the
// filler means something else. Vectors: dimension 0 is what every issue
// shares, 1 is money, 2 the user interface, 3 the rest.
func meaningCorpus() ([]Issue, map[string][]float32) {
	issues := append(filler(8),
		Issue{Identifier: "DEMO-1", Title: "Totals off by a cent", Description: "Exported totals are a cent short.", State: "Todo", UpdatedAt: t0},
		Issue{Identifier: "DEMO-2", Title: "Cent sign missing in the header", State: "Todo", UpdatedAt: t0.Add(-time.Hour)},
		Issue{Identifier: "DEMO-3", Title: "Fix rounding on invoices", Description: "Invoice amounts round down.", State: "Todo", UpdatedAt: t0.Add(-2 * time.Hour)},
	)
	vecs := map[string][]float32{
		"DEMO-1": {1, 1, 0, 0},
		"DEMO-2": {1, 0, 1, 0},
		"DEMO-3": {1, 1, 0, 0},
	}
	for _, f := range filler(8) {
		vecs[f.Identifier] = []float32{1, 0, 0, 1}
	}
	return issues, vecs
}

// TestFusionFindsAMatchOnMeaningThatBM25Misses (manager.md §3.2, signal 4):
// with embeddings, an issue that shares no word with this one but means the
// same is a text match ("similar in meaning"); BM25 alone never finds it.
func TestFusionFindsAMatchOnMeaningThatBM25Misses(t *testing.T) {
	issues, vecs := meaningCorpus()
	q := Query{Identifier: "DEMO-1", Title: "Totals off by a cent", Description: "Exported totals are a cent short."}

	bm25 := Build(Corpus{Issues: issues, Now: t0})
	assert.Equal(t, map[string]string{"DEMO-2": "shares: cent"}, reasons(bm25.Select(q, 5)), "BM25 finds the shared word only")

	hybrid := bm25.WithVectors(vectorsByText(issues, vecs))
	got := hybrid.Select(q, 5)
	assert.Equal(t, map[string]string{"DEMO-2": "shares: cent", "DEMO-3": ReasonSimilarMeaning}, reasons(got))
	for _, it := range got {
		assert.Equal(t, KindText, it.Kind)
	}
	n, centered := hybrid.Vectors()
	assert.Equal(t, 11, n)
	assert.False(t, centered, "under 50 vectors: plain cosine")
	assert.Equal(t, 0, func() int { n, _ := bm25.Vectors(); return n }(), "WithVectors leaves the index it was called on unchanged")

	// Fusion also reorders: DEMO-4 shares one word, as DEMO-2 does, and
	// BM25 ranks the more recent DEMO-2 first; DEMO-4 also means the same,
	// so with embeddings it comes first.
	issues = append(issues, Issue{Identifier: "DEMO-4", Title: "Exported amounts round down", State: "Todo", UpdatedAt: t0.Add(-3 * time.Hour)})
	vecs["DEMO-4"] = []float32{1, 1, 0, 0}
	words := Build(Corpus{Issues: issues, Now: t0})
	assert.Equal(t, []string{"DEMO-2", "DEMO-4"}, ids(words.Select(q, 5)))
	got = words.WithVectors(vectorsByText(issues, vecs)).Select(q, 5)
	require.Len(t, got, 2, "at most two text matches")
	assert.Equal(t, "DEMO-4", got[0].Identifier)
	assert.Equal(t, "shares: exported", got[0].Reason)
}

// TestFusedTextMatchesKeepTheBar (manager.md §3.2, "How many"): with
// embeddings a text match still needs half the best fused score, and no
// more than two qualify. A match on a word and on meaning (first in both
// rankings) leaves out an issue that is only second closest in meaning.
func TestFusedTextMatchesKeepTheBar(t *testing.T) {
	corpus := func(b1Title string) ([]Issue, map[string][]float32) {
		issues := append(filler(6),
			Issue{Identifier: "Q-1", Title: "Totals off by a cent", UpdatedAt: t0},
			Issue{Identifier: "B-1", Title: b1Title, UpdatedAt: t0},
			Issue{Identifier: "M-1", Title: "Invoice amounts", UpdatedAt: t0},
			Issue{Identifier: "M-2", Title: "Currency display", UpdatedAt: t0},
		)
		vecs := map[string][]float32{
			"Q-1": {1, 1, 0}, "B-1": {1, 1, 0}, "M-1": {1, 0.8, 0}, "M-2": {1, 0.6, 0},
		}
		for _, f := range filler(6) {
			vecs[f.Identifier] = []float32{0.1, 0, 1}
		}
		return issues, vecs
	}
	q := Query{Identifier: "Q-1", Title: "Totals off by a cent"}

	issues, vecs := corpus("Totals rounding")
	x := Build(Corpus{Issues: issues, Now: t0}).WithVectors(vectorsByText(issues, vecs))
	assert.Equal(t, []string{"B-1"}, ids(x.Select(q, 5)), "M-1 is second in meaning only: 1/62 is under half of 2/61")

	// With no word in common, the two closest in meaning both clear it, and
	// a third does not make the list.
	issues, vecs = corpus("Rounding of sums")
	x = Build(Corpus{Issues: issues, Now: t0}).WithVectors(vectorsByText(issues, vecs))
	got := x.Select(q, 5)
	assert.Equal(t, []string{"B-1", "M-1"}, ids(got), "the two closest, at most two")
	assert.Equal(t, ReasonSimilarMeaning, got[0].Reason)
}

// centeringCorpus is a query, A (the shared direction and nothing else),
// B (the query's own distinct direction, and more) and fillers (the shared
// direction plus one of their own): plain cosine ranks A first, because
// what every vector shares dominates it; compared less their mean, B.
// No two issues share a word, so the ranking is the embeddings' alone.
func centeringCorpus(fillers int) ([]Issue, map[string][]float32) {
	issues := []Issue{
		{Identifier: "Q-1", Title: "Qzalpha", UpdatedAt: t0},
		{Identifier: "A-1", Title: "Qzbravo", UpdatedAt: t0},
		{Identifier: "B-1", Title: "Qzcharlie", UpdatedAt: t0},
	}
	vecs := map[string][]float32{
		"Q-1": {10, 1, 0, 0, 0, 0, 0, 0},
		"A-1": {10, 0, 0, 0, 0, 0, 0, 0},
		"B-1": {10, 3, 3, 0, 0, 0, 0, 0},
	}
	for i := range fillers {
		id := fmt.Sprintf("F-%03d", i)
		issues = append(issues, Issue{Identifier: id, Title: fmt.Sprintf("Qzfill%03d", i), UpdatedAt: t0.Add(-time.Hour)})
		v := []float32{10, 0, 0, 0, 0, 0, 0, 0}
		v[3+i%5] = 1
		vecs[id] = v
	}
	return issues, vecs
}

// TestCenteringFromFiftyVectors (manager.md §3.2, "Shared words drown out
// the one that matters"): from 50 vectors on, they are compared less their
// mean; below 50, plainly.
func TestCenteringFromFiftyVectors(t *testing.T) {
	q := Query{Identifier: "Q-1", Title: "Qzalpha"}

	issues, vecs := centeringCorpus(CenterMinVectors - 4) // 49 vectors
	x := Build(Corpus{Issues: issues, Now: t0}).WithVectors(vectorsByText(issues, vecs))
	n, centered := x.Vectors()
	require.Equal(t, CenterMinVectors-1, n)
	assert.False(t, centered)
	got := x.Select(q, 5)
	require.NotEmpty(t, got)
	assert.Equal(t, "A-1", got[0].Identifier, "plain cosine: the shared direction wins")

	issues, vecs = centeringCorpus(CenterMinVectors - 3) // 50 vectors
	x = Build(Corpus{Issues: issues, Now: t0}).WithVectors(vectorsByText(issues, vecs))
	n, centered = x.Vectors()
	require.Equal(t, CenterMinVectors, n)
	assert.True(t, centered)
	got = x.Select(q, 5)
	require.NotEmpty(t, got)
	assert.Equal(t, "B-1", got[0].Identifier, "centered: the direction that tells them apart wins")
	assert.Equal(t, ReasonSimilarMeaning, got[0].Reason)
}

// TestMissingVectorFallsBackToBM25AndIsCounted: a selection whose issue
// has no vector (not embedded yet, or its text changed since) is BM25's,
// exactly; a BM25 match without a vector keeps its BM25 rank only; each
// is counted (itervox_related_embedding_fallbacks_total, not_ready). An
// index with no vector at all prints the BM25 block byte for byte.
func TestMissingVectorFallsBackToBM25AndIsCounted(t *testing.T) {
	c := goldenCorpus()
	bm25 := Build(c)
	q := goldenQuery()
	want := bm25.Select(q, 5)
	count := func() uint64 { return metrics.RelatedEmbeddingFallbackCount(fallbackNotReady) }

	// No vector at all: the BM25 block, one fallback per selection.
	before := count()
	none := bm25.WithVectors(func(string) (memory.Vector, bool) { return memory.Vector{}, false })
	assert.Equal(t, goldenBlock, NewBlock(none.Select(q, 5), 400).Text)
	assert.Equal(t, before+1, count(), "the selection's own issue has no vector")

	// Every issue but the query's has one: BM25 for the whole selection.
	vecs := map[string][]float32{}
	for i, is := range c.Issues {
		if is.Identifier != q.Identifier {
			vecs[is.Identifier] = []float32{1, float32(i % 3), float32(i % 5)}
		}
	}
	before = count()
	x := bm25.WithVectors(vectorsByText(c.Issues, vecs))
	assert.Equal(t, want, x.Select(q, 5))
	assert.Equal(t, before+1, count())

	// The query's issue has one, but its text changed since it was indexed.
	vecs[q.Identifier] = []float32{1, 1, 1}
	x = bm25.WithVectors(vectorsByText(c.Issues, vecs))
	changed := q
	changed.Description += " Also for refunds."
	before = count()
	assert.Equal(t, bm25.Select(changed, 5), x.Select(changed, 5))
	assert.Equal(t, before+1, count(), "a vector stands for the text it was computed from")

	// A BM25 match without a vector: fused on its BM25 rank alone, counted.
	delete(vecs, "DEMO-7")
	x = bm25.WithVectors(vectorsByText(c.Issues, vecs))
	before = count()
	got := x.Select(q, 5)
	assert.Greater(t, count(), before, "DEMO-7 matched by BM25 with no vector of its own")
	assert.Equal(t, ids(want[:3]), ids(got[:3]), "declared, files and answers are not text: unchanged")
}

// TestEmbeddableListsTheLiveIssuesNewestFirst: what a build should embed
// is every issue but the stale terminal ones, most recently active first,
// each with its EmbedText.
func TestEmbeddableListsTheLiveIssuesNewestFirst(t *testing.T) {
	old := t0.Add(-200 * 24 * time.Hour)
	x := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour, Issues: []Issue{
		{Identifier: "A-1", Title: "Older", Description: "Body", UpdatedAt: t0.Add(-time.Hour)},
		{Identifier: "B-1", Title: "Newer", UpdatedAt: t0},
		{Identifier: "C-1", Title: "Stale", State: "Done", Terminal: true, UpdatedAt: old},
		{Identifier: "D-1", Title: "Old but open", UpdatedAt: old},
	}})
	assert.Equal(t, []Embeddable{
		{Identifier: "B-1", Text: "Newer"},
		{Identifier: "A-1", Text: "Older\nBody"},
		{Identifier: "D-1", Text: "Old but open"},
	}, x.Embeddable())
	var nilIndex *Index
	assert.Nil(t, nilIndex.Embeddable())
	assert.Nil(t, nilIndex.WithVectors(nil))

	// A finished, old issue is never embedded, so its own selection has no
	// vector to miss: nothing is counted.
	before := metrics.RelatedEmbeddingFallbackCount(fallbackNotReady)
	_ = x.WithVectors(nil).Select(Query{Identifier: "C-1", Title: "Stale"}, 5)
	assert.Equal(t, before, metrics.RelatedEmbeddingFallbackCount(fallbackNotReady))
}

// BenchmarkSelectLargeCorpusHybrid is BenchmarkSelectLargeCorpus with a
// 768-dimension vector per issue: what the cosine pass adds to a dispatch
// on the event loop.
func BenchmarkSelectLargeCorpusHybrid(b *testing.B) {
	var issues []Issue
	vecs := map[string][]float32{}
	for i := range 3000 {
		id := fmt.Sprintf("ENG-%d", i)
		issues = append(issues, Issue{Identifier: id, Title: fmt.Sprintf("Work item %d about orders", i),
			Description: "Export orders to CSV and round the totals.", State: "Todo", UpdatedAt: t0})
		v := make([]float32, 768)
		for d := range v {
			v[d] = float32((i*31+d*17)%101) / 101
		}
		vecs[id] = v
	}
	x := Build(Corpus{Issues: issues, Now: t0}).WithVectors(vectorsByText(issues, vecs))
	q := Query{Identifier: issues[0].Identifier, Title: issues[0].Title, Description: issues[0].Description}
	b.ReportAllocs()
	for b.Loop() {
		_ = x.Select(q, 5)
	}
}
