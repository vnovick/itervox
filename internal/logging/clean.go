package logging

import (
	"net/url"
	"strings"
	"unicode"
)

// Cleaners for text another source wrote (a tracker title, an issue link)
// that Itervox hands on, in a prompt or an API answer. Related work's block
// and research's answers both use them for the same data, so the two never
// clean it differently. They do not redact: redact first.

// spaceOrControl is a rune OneLine and WebLink treat as a break: whitespace
// or a control character (a NUL, an escape sequence's ESC, a bell).
func spaceOrControl(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// OneLine is s on one line: every run of whitespace and control characters
// is one space, with none at either end. A NUL never survives (a runner
// refuses a prompt that holds one), nor does a terminal escape's ESC.
func OneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, spaceOrControl), " ")
}

// WebLink is s, trimmed, when it is an http(s) URL with a host and holds no
// whitespace or control character inside; else "".
func WebLink(s string) string {
	s = strings.TrimSpace(s)
	if strings.ContainsFunc(s, spaceOrControl) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return s
}
