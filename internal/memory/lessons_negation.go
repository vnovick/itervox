package memory

import (
	"slices"
	"strings"
	"unicode"
)

// Lesson matching keeps negation. words drops "not" (a stop word) and
// every word shorter than three letters, so on its own "Round totals to
// the cent" and "Do not round totals to the cent" are the same word set:
// a rejected lesson would suppress its opposite, and a correction that
// contradicts a lesson would count as evidence for it. signedWords marks
// the words a negation governs, so a lesson and its opposite differ.

// negationCues negate the rest of their clause. Contractions ending in
// "n't" are cues too (negationCue).
var negationCues = map[string]bool{
	"not": true, "no": true, "never": true, "nor": true, "neither": true, "cannot": true,
	"without": true, "avoid": true, "stop": true,
	// Contractions written without the apostrophe.
	"dont": true, "doesnt": true, "didnt": true, "isnt": true, "arent": true, "wasnt": true,
	"werent": true, "wont": true, "cant": true, "shouldnt": true, "wouldnt": true,
	"couldnt": true, "mustnt": true, "neednt": true, "havent": true, "hasnt": true, "hadnt": true,
}

// negationPairs are two-word cues: "use pnpm instead of npm".
var negationPairs = map[string]string{"instead": "of", "rather": "than"}

func negationCue(tok string) bool {
	return negationCues[tok] || strings.HasSuffix(tok, "n't")
}

// signedWords is words(s) with every word a negation governs written with
// a leading "-": "do not retry the upload" is {-retry, -upload} and
// "retry the upload" is {retry, upload}. A negation ("not", "never",
// "don't", "without", "avoid", "stop", "instead of", …) governs the rest of
// its clause; a clause ends at a line break, at , ; . ! ? followed by a
// space (or at the end; "console.log" stays one clause) and at "but", and
// a second negation in a clause turns it back.
// Without a negation it is exactly words(s), so similarity between texts
// that have none is unchanged.
func signedWords(s string) map[string]bool {
	out := map[string]bool{}
	runes := []rune(strings.ToLower(strings.NewReplacer("’", "'", "‘", "'").Replace(s)))
	var toks []string // the clause's tokens; "" ends a clause
	var cur []rune
	flush := func() {
		if tok := strings.Trim(string(cur), "'"); tok != "" {
			toks = append(toks, tok)
		}
		cur = cur[:0]
	}
	for i, r := range runes {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'':
			cur = append(cur, r)
		case r == '\n' || strings.ContainsRune(",;.!?", r) && (i+1 == len(runes) || unicode.IsSpace(runes[i+1])):
			flush()
			toks = append(toks, "")
		default:
			flush()
		}
	}
	flush()
	negated := false
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		switch {
		case tok == "" || tok == "but":
			negated = false
		case negationCue(tok):
			negated = !negated
		case negationPairs[tok] != "" && i+1 < len(toks) && toks[i+1] == negationPairs[tok]:
			negated = !negated
			i++
		default:
			// Split at apostrophes as words does ("user's" is "user").
			for _, w := range strings.Split(tok, "'") {
				if len(w) < 3 || stopWords[w] {
					continue
				}
				if negated {
					w = "-" + w
				}
				out[w] = true
			}
		}
	}
	return out
}

// normalizeSigned is text's signed word set, sorted and joined: what a
// rejection keeps so that its opposite is not matched (Rejection.SignedText).
func normalizeSigned(text string) string {
	set := signedWords(text)
	out := make([]string, 0, len(set))
	for w := range set {
		out = append(out, w)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// signedMatch reports whether text is at least DuplicateSimilarity alike
// to a stored signed word set (normalizeSigned's form).
func signedMatch(text, stored string) bool {
	if text == "" || stored == "" {
		return false
	}
	set := map[string]bool{}
	for _, w := range strings.Fields(stored) {
		set[w] = true
	}
	return jaccard(signedWords(text), set) >= DuplicateSimilarity
}

// unsignedSimilarity is the similarity words alone give, blind to
// negation. Only rejections recorded before signed words existed use it:
// their stored words cannot tell a lesson from its opposite, so they keep
// matching both (fail closed).
func unsignedSimilarity(a, b string) float64 {
	return jaccard(words(a), words(b))
}
