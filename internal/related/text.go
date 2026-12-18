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

// textMatches is the issues whose text matches q's, at most maxTextMatches,
// each scoring at least half the best match.
func (x *Index) textMatches(q Query, seen map[string]bool) []candidate {
	stems, words := x.queryTerms(q)
	if len(stems) == 0 {
		return nil
	}
	var all []candidate
	best := 0.0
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
		all = append(all, candidate{
			item:  x.item(i, q, KindText, "shares: "+strings.Join(x.sharedWords(s.hit, words), ", ")),
			score: total, tier: tier, activity: e.activity,
		})
		best = max(best, total)
	}
	slices.SortFunc(all, byStrength)
	var out []candidate
	for _, c := range all {
		if len(out) == maxTextMatches {
			break
		}
		if seen[c.item.Identifier] || c.score < best*scoreBar {
			continue
		}
		out = append(out, c)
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
