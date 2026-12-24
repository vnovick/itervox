package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/logging"
)

// The needs-person marker (#387): a run that finished its own work and
// leaves one item for a person, while its issue stays eligible to run,
// prints the marker on a line of its own with the item's text on the lines
// right after it:
//
//	<!-- itervox:needs-person kind="product" -->
//	Scope question on finding 4 in PR #12: keep the old default or change it?
//
// The text runs to the first blank line, fence, another itervox marker or
// the end of the output. Unlike InputRequiredSentinel it pauses nothing.
// Parsing is strict: the marker line must match exactly (kind optional,
// quoted or not, letters, digits, '_' and '-', at most
// NeedsPersonKindMaxLen), markers inside fenced code blocks are ignored, an
// item with no text is dropped, the text is redacted, then bounded, and a run's output
// yields at most NeedsPersonMaxMarkers items.

// NeedsPersonMarkerPrefix opens every needs-person marker line.
const NeedsPersonMarkerPrefix = "<!-- itervox:needs-person"

// NeedsPersonDefaultKind is the kind of a marker that names none.
const NeedsPersonDefaultKind = "other"

// Needs-person marker bounds.
const (
	// NeedsPersonKindMaxLen caps a kind's length.
	NeedsPersonKindMaxLen = 32
	// NeedsPersonTextMaxRunes caps an item's text; a longer text is cut
	// and ends with "…".
	NeedsPersonTextMaxRunes = 1000
	// NeedsPersonMaxMarkers caps the items one output yields.
	NeedsPersonMaxMarkers = 5
)

// needsPersonMarkerRE is the whole marker line, the kind captured quoted
// (1) or bare (2).
var needsPersonMarkerRE = regexp.MustCompile(`^<!-- itervox:needs-person(?: kind=(?:"([A-Za-z][A-Za-z0-9_-]{0,31})"|([A-Za-z][A-Za-z0-9_-]{0,31})))? -->$`)

// NeedsPersonMarker is one item a run's output raised: its kind (lower
// case) and its text.
type NeedsPersonMarker struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// ParseNeedsPersonMarkers returns the needs-person items in text, in order,
// without repeats (same kind and text), at most NeedsPersonMaxMarkers.
// Malformed marker lines, markers inside fences and markers with no text
// raise nothing.
func ParseNeedsPersonMarkers(text string) []NeedsPersonMarker {
	if !strings.Contains(text, NeedsPersonMarkerPrefix) {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []NeedsPersonMarker
	inFence := false
	for i := 0; i < len(lines) && len(out) < NeedsPersonMaxMarkers; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if isFenceLine(trimmed) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		kind, ok := needsPersonMarkerKind(trimmed)
		if !ok {
			continue
		}
		var body []string
		for i+1 < len(lines) {
			next := strings.TrimSpace(lines[i+1])
			if next == "" || isFenceLine(next) || strings.HasPrefix(next, "<!-- itervox:") {
				break
			}
			body = append(body, next)
			i++
		}
		item := NeedsPersonMarker{Kind: kind, Text: cleanNeedsPersonText(strings.Join(body, "\n"))}
		if item.Text == "" || containsMarker(out, item) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// StripNeedsPersonMarkers removes the needs-person items (marker lines and
// their text) from text, outside fences, so the input-required fallback
// detector never reads an item's question as a question that pauses the
// issue.
func StripNeedsPersonMarkers(text string) string {
	if !strings.Contains(text, NeedsPersonMarkerPrefix) {
		return text
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	inFence := false
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if isFenceLine(trimmed) {
			inFence = !inFence
		}
		if inFence || isFenceLine(trimmed) {
			kept = append(kept, lines[i])
			continue
		}
		if _, ok := needsPersonMarkerKind(trimmed); !ok {
			kept = append(kept, lines[i])
			continue
		}
		for i+1 < len(lines) {
			next := strings.TrimSpace(lines[i+1])
			if next == "" || isFenceLine(next) || strings.HasPrefix(next, "<!-- itervox:") {
				break
			}
			i++
		}
	}
	return strings.Join(kept, "\n")
}

// needsPersonMarkerKind reports whether line is a well-formed marker line,
// with its kind (lower case; NeedsPersonDefaultKind when it names none).
func needsPersonMarkerKind(line string) (string, bool) {
	if !strings.HasPrefix(line, NeedsPersonMarkerPrefix) {
		return "", false
	}
	m := needsPersonMarkerRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	kind := strings.ToLower(m[1] + m[2])
	if kind == "" {
		kind = NeedsPersonDefaultKind
	}
	return kind, true
}

func isFenceLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

func containsMarker(items []NeedsPersonMarker, m NeedsPersonMarker) bool {
	for _, it := range items {
		if it == m {
			return true
		}
	}
	return false
}

// cleanNeedsPersonText drops control characters (newlines and tabs stay),
// invalid UTF-8 and the needs-input sentinel, redacts secrets, trims, and
// only then cuts the text at NeedsPersonTextMaxRunes.
func cleanNeedsPersonText(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, InputRequiredSentinel, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	// Redact before cutting: a cut through a secret would leave a fragment
	// the redactor no longer recognises.
	s = strings.TrimSpace(logging.RedactString(strings.TrimSpace(s)))
	if utf8.RuneCountInString(s) > NeedsPersonTextMaxRunes {
		s = strings.TrimSpace(string([]rune(s)[:NeedsPersonTextMaxRunes-1])) + "…"
	}
	return s
}
