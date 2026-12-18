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
// the bar is half the best score either way.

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

// queryTerms are q's distinct stems with the first word each came from: the
// issue's title, description and its own plan's step titles.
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

// score is d's BM25 score for stems, and the stems it holds.
func (x *Index) score(d termDoc, avg float64, stems []string) (float64, []string) {
	if d.n == 0 {
		return 0, nil
	}
	var s float64
	var hit []string
	for _, stem := range stems {
		tf := d.tf[stem]
		if tf == 0 {
			continue
		}
		s += memory.BM25IDF(len(x.entries), x.df[stem]) * memory.BM25TF(tf, d.n, avg)
		hit = append(hit, stem)
	}
	return s, hit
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
	for i, e := range x.entries {
		if e.Identifier == q.Identifier || e.stale {
			continue
		}
		c, changeHit := x.score(e.change, x.avgChange, stems)
		d, descHit := x.score(e.desc, x.avgDesc, stems)
		if c+d <= 0 {
			continue
		}
		tier := 1
		if c > 0 {
			tier = 0
		}
		shared := sharedWords(slices.Concat(changeHit, descHit), words, x)
		all = append(all, candidate{
			item:  x.item(i, q, KindText, "shares: "+strings.Join(shared, ", ")),
			score: c + d, tier: tier, activity: e.activity,
		})
		best = max(best, c+d)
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
// the rarest (highest IDF) first, at most maxReasonWords.
func sharedWords(hit []string, words map[string]string, x *Index) []string {
	slices.Sort(hit)
	hit = slices.Compact(hit)
	slices.SortStableFunc(hit, func(a, b string) int {
		return cmp.Or(cmp.Compare(x.df[a], x.df[b]), cmp.Compare(a, b))
	})
	if len(hit) > maxReasonWords {
		hit = hit[:maxReasonWords]
	}
	out := make([]string, len(hit))
	for i, s := range hit {
		out[i] = words[s]
	}
	return out
}
