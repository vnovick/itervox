package related

import (
	"cmp"
	"slices"

	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/metrics"
)

// Embeddings in the text signal (docs/design/manager.md §3.2, signal 4).
// With hybrid search configured (memory.search: hybrid and an embeddings
// endpoint), the index goroutine embeds the issues' texts with memory's
// client and gives the built index their vectors (WithVectors). A
// selection then fuses BM25's ranking of the text matches with their
// cosine similarity to the query issue's vector by reciprocal rank
// (memory.FuseRanks). Nothing here calls the endpoint: a query's vector is
// its own issue's, as the index holds it, so a selection never waits.
//
// A missing vector means BM25: for the whole text signal when the query's
// issue has none yet (not embedded, or its text changed since), for one
// match when that issue has none; each is counted
// (itervox_related_embedding_fallbacks_total, reason not_ready).
//
// Shared words drown out the one that matters (§3.2): once the index holds
// at least CenterMinVectors vectors, they are compared after subtracting
// their mean, so what every issue shares stops deciding the similarity;
// below that the mean says little and plain cosine is used.

// CenterMinVectors is the number of vectors from which an index compares
// them centered.
const CenterMinVectors = 50

// ReasonSimilarMeaning is the reason of a text match picked by meaning
// alone: it shares no word with the issue, but its embedding is close.
const ReasonSimilarMeaning = "similar in meaning"

// fallbackNotReady is the fallback reason of a missing vector.
const fallbackNotReady = "not_ready"

// EmbedText is the text an issue's embedding is computed from: its title
// and the start of its description, in the form memory search embeds an
// issue (memory.QueryText). A query and the issue it is for share one
// vector.
func EmbedText(title, description string) string {
	return memory.QueryText(memory.Target{Title: title, Description: description})
}

// Embeddable is an indexed issue and the text its vector is computed from.
type Embeddable struct {
	Identifier string
	Text       string
}

// Embeddable lists the indexed issues a vector can serve, most recently
// active first, so a bounded embedding pass reaches the current work
// first. Terminal issues last active longer ago than the corpus's MaxAge
// are left out: they are never a text match.
func (x *Index) Embeddable() []Embeddable {
	if x == nil {
		return nil
	}
	order := make([]int, 0, len(x.entries))
	for i, e := range x.entries {
		if !e.stale {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(x.entries[b].activity.Compare(x.entries[a].activity),
			cmp.Compare(x.entries[a].Identifier, x.entries[b].Identifier))
	})
	out := make([]Embeddable, len(order))
	for k, i := range order {
		e := x.entries[i]
		out[k] = Embeddable{Identifier: e.Identifier, Text: EmbedText(e.Title, e.Description)}
	}
	return out
}

// VectorLookup finds the vector of an embedded text. It reads a cache and
// never calls the endpoint.
type VectorLookup func(text string) (memory.Vector, bool)

// WithVectors returns a copy of x whose selections fuse embeddings into
// their text matches: each issue Embeddable lists gets the vector lookup
// finds for its text, if any. x itself is unchanged. With no vector found
// at all, every selection falls back to BM25 and is counted. Vectors of
// another size than the first one found are left out (another embedder's).
func (x *Index) WithVectors(lookup VectorLookup) *Index {
	if x == nil {
		return nil
	}
	y := *x
	y.entries = slices.Clone(x.entries)
	y.hybrid = true
	dims := -1
	var with []int
	for i := range y.entries {
		e := &y.entries[i]
		e.vec, e.hasVec = memory.Vector{}, false
		if e.stale || lookup == nil {
			continue
		}
		v, ok := lookup(EmbedText(e.Title, e.Description))
		if !ok || len(v.Q) == 0 {
			continue
		}
		if dims < 0 {
			dims = len(v.Q)
		}
		if len(v.Q) != dims {
			continue
		}
		e.vec, e.hasVec = v, true
		with = append(with, i)
	}
	y.vectors = len(with)
	if len(with) >= CenterMinVectors {
		mean := make([]float64, dims)
		for _, i := range with {
			for d, f := range y.entries[i].vec.Floats() {
				mean[d] += float64(f)
			}
		}
		for d := range mean {
			mean[d] /= float64(len(with))
		}
		for _, i := range with {
			y.entries[i].vec = centered(y.entries[i].vec, mean)
		}
		y.centered = true
	}
	return &y
}

// Vectors is how many issues of the index have a vector, and whether they
// are compared centered.
func (x *Index) Vectors() (n int, centered bool) {
	if x == nil {
		return 0, false
	}
	return x.vectors, x.centered
}

// centered is v less mean, quantized again (memory.Quantize).
func centered(v memory.Vector, mean []float64) memory.Vector {
	f := v.Floats()
	for d := range f {
		f[d] = float32(float64(f[d]) - mean[d])
	}
	return memory.Quantize(f)
}

// queryVector is the vector of q's own issue, as the index holds it, and
// its entry: only while q's text is the indexed one, since a vector stands
// for the text it was computed from. A hybrid index without one counts a
// fallback, unless the issue is finished and old: it is never embedded.
func (x *Index) queryVector(q Query) (memory.Vector, int, bool) {
	if !x.hybrid {
		return memory.Vector{}, -1, false
	}
	i, ok := x.byID[q.Identifier]
	if ok && x.entries[i].stale {
		return memory.Vector{}, -1, false
	}
	if ok && x.entries[i].hasVec && EmbedText(q.Title, q.Description) == EmbedText(x.entries[i].Title, x.entries[i].Description) {
		return x.entries[i].vec, i, true
	}
	metrics.RelatedEmbeddingFallback(fallbackNotReady)
	return memory.Vector{}, -1, false
}

// fusedTextMatches picks q's text matches by reciprocal rank fusion of
// BM25's order (hits, sorted: a match on a change first) and the
// embeddings' (the issues closest to qv, the vector of q's own issue at
// entry own; a positive similarity only), with the bar on the fused score:
// at least half the best one, at most maxTextMatches. A match from either
// list is a candidate; one that shares no word with q is picked for its
// meaning. A BM25 match without a vector keeps only its BM25 rank and is
// counted. Reports false, for BM25 to rank alone, when no other issue is
// similar at all: there is nothing to fuse.
func (x *Index) fusedTextMatches(q Query, seen map[string]bool, hits []textHit, words map[string]string,
	qv memory.Vector, own int) ([]candidate, bool) {
	for _, h := range hits {
		if !x.entries[h.i].hasVec {
			metrics.RelatedEmbeddingFallback(fallbackNotReady)
		}
	}
	cos := make([]float64, len(x.entries))
	var cosOrder []int
	for i := range x.entries {
		e := &x.entries[i]
		if i == own || e.stale || !e.hasVec {
			continue
		}
		if c := memory.Cosine(qv, e.vec); c > 0 {
			cos[i] = c
			cosOrder = append(cosOrder, i)
		}
	}
	if len(cosOrder) == 0 {
		return nil, false
	}
	recent := func(a, b int) int {
		return cmp.Or(x.entries[b].activity.Compare(x.entries[a].activity),
			cmp.Compare(x.entries[a].Identifier, x.entries[b].Identifier))
	}
	slices.SortFunc(cosOrder, func(a, b int) int { return cmp.Or(cmp.Compare(cos[b], cos[a]), recent(a, b)) })
	bmOrder := make([]int, len(hits))
	hitAt := make(map[int]int, len(hits))
	for k, h := range hits {
		bmOrder[k] = h.i
		hitAt[h.i] = k
	}
	fused := memory.FuseRanks(len(x.entries), bmOrder, cosOrder)
	union := slices.Clone(bmOrder)
	for _, i := range cosOrder {
		if _, ok := hitAt[i]; !ok {
			union = append(union, i)
		}
	}
	best := 0.0
	for _, i := range union {
		best = max(best, fused[i])
	}
	slices.SortFunc(union, func(a, b int) int { return cmp.Or(cmp.Compare(fused[b], fused[a]), recent(a, b)) })
	var out []candidate
	for _, i := range union {
		if len(out) == maxTextMatches || fused[i] < best*scoreBar {
			break
		}
		e := &x.entries[i]
		if seen[e.Identifier] {
			continue
		}
		reason := ReasonSimilarMeaning
		if k, ok := hitAt[i]; ok {
			reason = x.sharesReason(hits[k].hit, words)
		}
		out = append(out, candidate{item: x.item(i, q, KindText, reason), score: fused[i], activity: e.activity})
	}
	return out, true
}
