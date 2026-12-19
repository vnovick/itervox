package memory

import (
	"math"
	"slices"
	"strings"
	"unicode"
)

// BM25 ranking (memory search). Every entry is a document made of its text
// and its tags (a tag counts tagWeight times, so a tag naming the issue's
// area outranks a passing mention); the query is the issue's title, its
// description (bounded by maxTargetBytes), its labels (counted twice) and
// the run's profile. Pure Go, no index on disk: the corpus is at most two
// files of MaxEntries entries, scored on every selection.

// BM25 parameters: the usual k1 and b.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
	// tagWeight is how many times a tag token counts in its entry.
	tagWeight = 3
	// labelWeight is how many times a label token counts in the query.
	labelWeight = 2
)

// stopWords are common words that say nothing about relevance.
var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "are": true, "but": true, "not": true, "you": true,
	"all": true, "any": true, "can": true, "has": true, "have": true, "this": true, "that": true,
	"with": true, "from": true, "they": true, "will": true, "when": true, "what": true, "which": true,
	"into": true, "than": true, "then": true, "them": true, "use": true, "uses": true, "used": true,
	"its": true, "was": true, "were": true, "been": true, "our": true, "out": true, "one": true,
	"should": true, "would": true, "could": true, "does": true, "only": true, "also": true, "just": true,
	"before": true, "after": true, "there": true, "their": true, "about": true, "every": true,
}

// tokens returns the words of s in order: lowercase runs of letters and
// digits at least three long, stop words left out, each stemmed.
func tokens(s string) []string {
	var out []string
	for _, t := range TextTerms(s) {
		out = append(out, t.Stem)
	}
	return out
}

// Term is one ranking term of a text: the stem search compares and the
// lowercase word it came from.
type Term struct {
	Word string
	Stem string
}

// TextTerms returns the ranking terms of s in order, as memory search reads
// text: lowercase runs of letters and digits at least three long, stop
// words left out, each stemmed. Related work (docs/design/manager.md §3.2)
// ranks issues with the same terms.
func TextTerms(s string) []Term {
	var out []Term
	eachWord(s, func(w string, _, _ int) bool {
		out = append(out, Term{Word: w, Stem: stem(w)})
		return true
	})
	return out
}

// rankingWord reports whether a lowercase word counts in a search: at least
// three bytes long and not a stop word.
func rankingWord(w string) bool {
	return len(w) >= 3 && !stopWords[w]
}

// eachWord calls fn with each ranking word of s in order: a run of letters
// and digits, lowercased, that rankingWord keeps, with its byte offsets in
// s (on rune boundaries). It is the one word rule of TextTerms, words and
// MatchSpans. fn returns false to stop.
func eachWord(s string, fn func(word string, start, end int) bool) {
	start := -1
	emit := func(end int) bool {
		if start < 0 {
			return true
		}
		w, at := strings.ToLower(s[start:end]), start
		start = -1
		return !rankingWord(w) || fn(w, at, end)
	}
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if !emit(i) {
			return
		}
	}
	emit(len(s))
}

// BM25IDF is the inverse document frequency memory search gives a term
// found in df of n documents: the non-negative ln(1 + (n − df + 0.5)/(df +
// 0.5)), so a term in every document still counts a little.
func BM25IDF(n, df int) float64 {
	return math.Log(1 + (float64(n)-float64(df)+0.5)/(float64(df)+0.5))
}

// BM25TF is memory search's saturated, length-normalised term frequency: a
// term counted tf times in a document of docLen terms, in a corpus whose
// documents average avgLen terms (k1 = 1.2, b = 0.75). 0 for an absent term
// or an empty corpus.
func BM25TF(tf, docLen, avgLen float64) float64 {
	if tf <= 0 || avgLen <= 0 {
		return 0
	}
	return tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*docLen/avgLen))
}

// words returns the distinct lowercase words of s (letters and digits, at
// least three long), stop words left out, unstemmed. The lesson
// fingerprints use it (lessons.go), and lesson similarity through
// signedWords, which agrees with it on text without a negation
// (lessons_negation.go); their stored form must not change, so ranking's
// stemming lives in tokens, not here.
func words(s string) map[string]bool {
	out := map[string]bool{}
	eachWord(s, func(w string, _, _ int) bool {
		out[w] = true
		return true
	})
	return out
}

// stem strips the commonest English inflections so "retries", "retried"
// and "retry" meet, "tests" and "testing" meet "test". It is deliberately
// small (no Porter stemmer): a wrong stem only costs recall, and both the
// query and the entries go through the same function. A plural is
// stripped first and the word is then checked again for -ing/-ed, so a
// word and its plural always meet ("embed", "embeds", "embedding"); -ing
// and -ed are stripped only when what is left has a vowel, so a word that
// merely ends in them ("string", "spring") is left whole.
func stem(w string) string {
	n := len(w)
	switch {
	case n > 4 && strings.HasSuffix(w, "ies"):
		return w[:n-3] + "y"
	case n > 4 && strings.HasSuffix(w, "ied"):
		return w[:n-3] + "y"
	case n > 4 && strings.HasSuffix(w, "sses"):
		return w[:n-2]
	case n > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") &&
		!strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		w = w[:n-1]
	}
	// Twice at most: "embedding" → "embed" → "emb", the stem of "embed".
	for range 2 {
		s, ok := stripVerbal(w)
		if !ok {
			break
		}
		w = s
	}
	return w
}

// stripVerbal strips a final -ing or -ed when the word looks inflected:
// long enough, and what is left has a vowel ("testing" → "test", but not
// "string" → "str").
func stripVerbal(w string) (string, bool) {
	n := len(w)
	var base string
	switch {
	case n > 5 && strings.HasSuffix(w, "ing"):
		base = w[:n-3]
	case n > 4 && strings.HasSuffix(w, "ed") && !strings.HasSuffix(w, "eed"):
		base = w[:n-2]
	default:
		return w, false
	}
	if !strings.ContainsAny(base, "aeiouy") {
		return w, false
	}
	return undouble(base), true
}

// undouble drops a doubled final consonant left by a stripped suffix
// ("running" → "runn" → "run"), except l, s and z ("install", "pass").
func undouble(w string) string {
	n := len(w)
	if n >= 3 && w[n-1] == w[n-2] && !strings.ContainsRune("aeioulsz", rune(w[n-1])) {
		return w[:n-1]
	}
	return w
}

// bm25Doc is one entry's term frequencies and length.
type bm25Doc struct {
	tf  map[string]float64
	len float64
}

func newBM25Doc(e Entry) bm25Doc {
	d := bm25Doc{tf: map[string]float64{}}
	for _, w := range tokens(e.Text) {
		d.tf[w]++
		d.len++
	}
	for _, w := range tokens(strings.Join(e.Tags, " ")) {
		d.tf[w] += tagWeight
		d.len += tagWeight
	}
	return d
}

// queryTerms are the weighted terms of a target: title, bounded
// description and profile once, labels labelWeight times. A term's weight
// is the most it gets from any one of those (a word in the title and a
// label counts as a label).
func queryTerms(t Target) []queryTerm {
	desc := t.Description
	desc = truncateBytes(desc, maxTargetBytes)
	q := map[string]float64{}
	for _, w := range tokens(t.Title + " " + desc + " " + t.Profile) {
		q[w] = 1
	}
	for _, w := range tokens(strings.Join(t.Labels, " ")) {
		q[w] = labelWeight
	}
	out := make([]queryTerm, 0, len(q))
	for w, weight := range q {
		out = append(out, queryTerm{w, weight})
	}
	// Sorted, so the scores are summed in the same order every time and
	// equal entries tie exactly.
	slices.SortFunc(out, func(a, b queryTerm) int { return strings.Compare(a.word, b.word) })
	return out
}

// queryTerm is one weighted query word.
type queryTerm struct {
	word   string
	weight float64
}

// bm25Scores scores every doc against the query: the sum over query terms
// of weight × IDF × the saturated, length-normalised term frequency. IDF is
// the non-negative variant ln(1 + (N − n + 0.5)/(n + 0.5)), so a term in
// every entry still counts a little and no score is negative.
func bm25Scores(docs []bm25Doc, q []queryTerm) []float64 {
	scores := make([]float64, len(docs))
	if len(docs) == 0 || len(q) == 0 {
		return scores
	}
	var total float64
	df := map[string]int{}
	for _, d := range docs {
		total += d.len
		for _, t := range q {
			if d.tf[t.word] > 0 {
				df[t.word]++
			}
		}
	}
	avg := total / float64(len(docs))
	if avg == 0 {
		return scores
	}
	n := float64(len(docs))
	for i, d := range docs {
		var s float64
		for _, t := range q {
			w, weight := t.word, t.weight
			tf := d.tf[w]
			if tf == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[w])+0.5)/(float64(df[w])+0.5))
			s += weight * idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*d.len/avg))
		}
		scores[i] = s
	}
	return scores
}
