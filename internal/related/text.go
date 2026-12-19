package related

import (
	"cmp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/memory"
)

// Text similarity (docs/design/manager.md §3.2): BM25 with memory search's
// tokenizer and formula over two texts per issue, what its work changes
// (plan step titles, handoff titles, the title of an issue whose PR merged)
// and how it is described (title and description). Both share one IDF over
// every indexed issue, so their scores compare. An issue whose changes
// match is ranked above one that matches on its description only (two
// issues that change the same code belong together even when worded apart);
// the bar is half the best score either way. Scoring walks the posting
// lists of the query's stems, so a dispatch on the event loop touches only
// the issues that share a word with it.

// termDoc is one text's stem counts and length.
type termDoc struct {
	tf map[string]float64
	n  float64
}

// newTermDoc counts the stems of s.
func newTermDoc(s string) termDoc {
	d := termDoc{tf: map[string]float64{}}
	for _, t := range memory.TextTerms(s) {
		d.tf[t.Stem]++
		d.n++
	}
	return d
}

// queryTerms are q's distinct stems, sorted, with the first word each came
// from: the issue's title, description and its own plan's step titles.
func (x *Index) queryTerms(q Query) (stems []string, words map[string]string) {
	text := q.Title + "\n" + cutBytes(q.Description, maxDescriptionBytes)
	if i, ok := x.byID[q.Identifier]; ok {
		text += "\n" + strings.Join(x.entries[i].planTitles, "\n")
	}
	words = map[string]string{}
	for _, t := range memory.TextTerms(text) {
		if _, ok := words[t.Stem]; !ok {
			words[t.Stem] = t.Word
			stems = append(stems, t.Stem)
		}
	}
	slices.Sort(stems) // a fixed summing order, so equal issues tie exactly
	return stems, words
}

// textScore is one issue's BM25 scores for a query: on its change text and
// on its description, and the stems it shares.
type textScore struct {
	change, desc float64
	hit          []string
}

// textScores scores every issue that shares a stem with stems, walking the
// stems' posting lists in stem order.
func (x *Index) textScores(stems []string) map[int]*textScore {
	n := len(x.entries)
	out := map[int]*textScore{}
	for _, stem := range stems {
		posting := x.postings[stem]
		if len(posting) == 0 {
			continue
		}
		idf := memory.BM25IDF(n, len(posting))
		for _, i := range posting {
			e := &x.entries[i]
			s := out[i]
			if s == nil {
				s = &textScore{}
				out[i] = s
			}
			if tf := e.change.tf[stem]; tf > 0 {
				s.change += idf * memory.BM25TF(tf, e.change.n, x.avgChange)
			}
			if tf := e.desc.tf[stem]; tf > 0 {
				s.desc += idf * memory.BM25TF(tf, e.desc.n, x.avgDesc)
			}
			s.hit = append(s.hit, stem)
		}
	}
	return out
}

// textHit is one issue's BM25 text match.
type textHit struct {
	// i is the issue's entry.
	i int
	// tier is 0 when what its work changes matches, 1 when only its
	// description does.
	tier  int
	score float64
	// hit are the stems it shares with the query.
	hit []string
}

// byHitStrength orders BM25 matches the way byStrength orders candidates:
// tier, score, recency, then identifier.
func (x *Index) byHitStrength(a, b textHit) int {
	ea, eb := &x.entries[a.i], &x.entries[b.i]
	return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(b.score, a.score),
		eb.activity.Compare(ea.activity), cmp.Compare(ea.Identifier, eb.Identifier))
}

// sharesReason is a BM25 match's reason: the words it shares with q.
func (x *Index) sharesReason(hit []string, words map[string]string) string {
	return "shares: " + strings.Join(x.sharedWords(hit, words), ", ")
}

// textMatches is the issues whose text matches q's, at most maxTextMatches,
// each scoring at least half the best match: BM25's score, or with
// embeddings (a hybrid index and a vector for q's issue) the fused one
// (embed.go). Only the picked matches are made into items.
func (x *Index) textMatches(q Query, seen map[string]bool) []candidate {
	stems, words := x.queryTerms(q)
	qv, own, hybrid := x.queryVector(q)
	if len(stems) == 0 && !hybrid {
		return nil
	}
	var hits []textHit
	for i, s := range x.textScores(stems) {
		e := x.entries[i]
		total := s.change + s.desc
		if e.Identifier == q.Identifier || e.stale || total <= 0 {
			continue
		}
		tier := 1
		if s.change > 0 {
			tier = 0
		}
		hits = append(hits, textHit{i: i, tier: tier, score: total, hit: s.hit})
	}
	slices.SortFunc(hits, x.byHitStrength)
	if hybrid {
		if out, ok := x.fusedTextMatches(q, seen, hits, words, qv, own); ok {
			return out
		}
	}
	best := 0.0
	for _, h := range hits {
		best = max(best, h.score)
	}
	var out []candidate
	for _, h := range hits {
		if len(out) == maxTextMatches {
			break
		}
		e := &x.entries[h.i]
		if seen[e.Identifier] || h.score < best*scoreBar {
			continue
		}
		out = append(out, candidate{item: x.item(h.i, q, KindText, x.sharesReason(h.hit, words)),
			score: h.score, tier: h.tier, activity: e.activity})
	}
	return out
}

// sharedWords names the matched stems by the query word each came from,
// the rarest (shortest posting list) first, at most maxReasonWords.
func (x *Index) sharedWords(hit []string, words map[string]string) []string {
	hit = slices.Clone(hit)
	slices.SortStableFunc(hit, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(x.postings[a]), len(x.postings[b])), cmp.Compare(a, b))
	})
	hit = slices.Compact(hit)
	if len(hit) > maxReasonWords {
		hit = hit[:maxReasonWords]
	}
	out := make([]string, len(hit))
	for i, s := range hit {
		out[i] = words[s]
	}
	return out
}
