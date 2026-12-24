package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// TestParseNeedsPersonMarkers (#387): the marker is parsed strictly — the
// whole line, an optional kind (quoted or bare, lower-cased), outside
// fences, with the text on the lines after it up to a blank line, a fence
// or another itervox marker; no text, no item; repeats and items past the
// bound are dropped.
func TestParseNeedsPersonMarkers(t *testing.T) {
	m := func(kind, text string) NeedsPersonMarker { return NeedsPersonMarker{Kind: kind, Text: text} }
	tests := []struct {
		name string
		in   string
		want []NeedsPersonMarker
	}{
		{"none", "Done. Pushed the fix.", nil},
		{"quoted kind", "Fixed three findings.\n\n<!-- itervox:needs-person kind=\"product\" -->\nScope question on finding 4: keep the old default or change it?\n",
			[]NeedsPersonMarker{m("product", "Scope question on finding 4: keep the old default or change it?")}},
		{"bare kind, upper case", "<!-- itervox:needs-person kind=Architecture -->\nSplit the module?", []NeedsPersonMarker{m("architecture", "Split the module?")}},
		{"no kind", "<!-- itervox:needs-person -->\nWho owns this?", []NeedsPersonMarker{m(NeedsPersonDefaultKind, "Who owns this?")}},
		{"indented, CRLF", "  <!-- itervox:needs-person kind=\"owner\" -->  \r\n  line one\r\n  line two\r\n\r\nafter", []NeedsPersonMarker{m("owner", "line one\nline two")}},
		{"text stops at a blank line", "<!-- itervox:needs-person kind=\"product\" -->\nthe item\n\nthe summary goes on", []NeedsPersonMarker{m("product", "the item")}},
		{"text stops at another marker", "<!-- itervox:needs-person kind=\"product\" -->\nfirst\n<!-- itervox:needs-person kind=\"owner\" -->\nsecond",
			[]NeedsPersonMarker{m("product", "first"), m("owner", "second")}},
		{"needs-input after it still ends the text", "<!-- itervox:needs-person kind=\"product\" -->\nitem\n<!-- itervox:needs-input -->\nquestion", []NeedsPersonMarker{m("product", "item")}},
		{"no text", "<!-- itervox:needs-person kind=\"product\" -->\n\nlater text", nil},
		{"no text at the end", "summary\n<!-- itervox:needs-person kind=\"product\" -->", nil},
		{"inside a fence", "```md\n<!-- itervox:needs-person kind=\"product\" -->\nexample\n```", nil},
		{"inside a tilde fence", "~~~\n<!-- itervox:needs-person -->\nexample\n~~~", nil},
		{"after a closed fence", "```\ncode\n```\n<!-- itervox:needs-person kind=\"owner\" -->\nreal", []NeedsPersonMarker{m("owner", "real")}},
		{"text on the marker line", "<!-- itervox:needs-person kind=\"product\" --> inline text\nnext", nil},
		{"mismatched quotes", "<!-- itervox:needs-person kind=\"product -->\ntext", nil},
		{"kind with a space", "<!-- itervox:needs-person kind=\"pro duct\" -->\ntext", nil},
		{"kind too long", "<!-- itervox:needs-person kind=\"" + strings.Repeat("a", NeedsPersonKindMaxLen+1) + "\" -->\ntext", nil},
		{"kind at the limit", "<!-- itervox:needs-person kind=\"" + strings.Repeat("a", NeedsPersonKindMaxLen) + "\" -->\ntext",
			[]NeedsPersonMarker{m(strings.Repeat("a", NeedsPersonKindMaxLen), "text")}},
		{"kind starting with a digit", "<!-- itervox:needs-person kind=\"1x\" -->\ntext", nil},
		{"other attribute", "<!-- itervox:needs-person who=\"product\" -->\ntext", nil},
		{"missing spaces", "<!--itervox:needs-person-->\ntext", nil},
		{"repeat dropped", "<!-- itervox:needs-person kind=\"product\" -->\nsame\n\n<!-- itervox:needs-person kind=\"product\" -->\nsame",
			[]NeedsPersonMarker{m("product", "same")}},
		{"control characters dropped", "<!-- itervox:needs-person kind=\"product\" -->\nbell\a here\x1b[31m", []NeedsPersonMarker{m("product", "bell here[31m")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ParseNeedsPersonMarkers(tc.in))
		})
	}
}

// TestParseNeedsPersonMarkersBounds (#387): an output yields at most
// NeedsPersonMaxMarkers items and a text at most NeedsPersonTextMaxRunes
// runes, cut with "…".
func TestParseNeedsPersonMarkersBounds(t *testing.T) {
	var b strings.Builder
	for i := range NeedsPersonMaxMarkers + 3 {
		b.WriteString("<!-- itervox:needs-person kind=\"product\" -->\nitem ")
		b.WriteString(strings.Repeat("x", i+1))
		b.WriteString("\n\n")
	}
	assert.Len(t, ParseNeedsPersonMarkers(b.String()), NeedsPersonMaxMarkers)

	long := "<!-- itervox:needs-person kind=\"product\" -->\n" + strings.Repeat("é", NeedsPersonTextMaxRunes+50)
	got := ParseNeedsPersonMarkers(long)
	if assert.Len(t, got, 1) {
		assert.Equal(t, NeedsPersonTextMaxRunes, utf8.RuneCountInString(got[0].Text))
		assert.True(t, strings.HasSuffix(got[0].Text, "…"))
	}
}

// TestNeedsPersonTextDoesNotPauseTheIssue (#387): the fallback detector
// never reads a needs-person item's question as an input request, while the
// same question outside the marker still is one, and the needs-input
// sentinel is still detected next to a needs-person item (needs-input
// behaviour is unchanged).
func TestNeedsPersonTextDoesNotPauseTheIssue(t *testing.T) {
	question := "Should I keep the old default or change it?"
	assert.True(t, DetectInputRequiredFallback("Fixed three findings.\n\n"+question).NeedsInput, "the question alone asks")
	withMarker := "Fixed three findings.\n\n<!-- itervox:needs-person kind=\"product\" -->\n" + question
	assert.False(t, DetectInputRequiredFallback(withMarker).NeedsInput, "inside a needs-person item it does not")
	assert.Equal(t, "Fixed three findings.\n", StripNeedsPersonMarkers(withMarker))

	both := withMarker + "\n\n<!-- itervox:needs-input -->\nWhich database?"
	assert.True(t, IsSentinelInputRequired(both), "the needs-input sentinel still pauses")
	fenced := "```\n<!-- itervox:needs-person -->\n" + question + "\n```"
	assert.Equal(t, fenced, StripNeedsPersonMarkers(fenced), "a fenced example is left alone")
}

// TestNeedsPersonTextIsRedactedBeforeItIsCut (#387): a secret straddling
// the NeedsPersonTextMaxRunes cut leaves no fragment: the text is redacted
// first and cut only after; a text still too long after redaction is cut.
func TestNeedsPersonTextIsRedactedBeforeItIsCut(t *testing.T) {
	token := "ghp_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5"
	marker := "<!-- itervox:needs-person -->\n"
	straddle := marker + strings.Repeat("a", NeedsPersonTextMaxRunes-10) + " " + token + " tail"
	got := ParseNeedsPersonMarkers(straddle)
	if assert.Len(t, got, 1) {
		for _, frag := range []string{"ghp_", "aB3dE5", token[len(token)-8:]} {
			assert.NotContains(t, got[0].Text, frag, "no fragment of the secret survives the cut")
		}
		assert.LessOrEqual(t, utf8.RuneCountInString(got[0].Text), NeedsPersonTextMaxRunes)
	}

	long := marker + strings.Repeat(token+" pad ", 40) + strings.Repeat("b", NeedsPersonTextMaxRunes)
	got = ParseNeedsPersonMarkers(long)
	if assert.Len(t, got, 1) {
		assert.NotContains(t, got[0].Text, "ghp_")
		assert.Equal(t, NeedsPersonTextMaxRunes, utf8.RuneCountInString(got[0].Text), "cut after redaction")
		assert.True(t, strings.HasSuffix(got[0].Text, "…"))
	}
}
