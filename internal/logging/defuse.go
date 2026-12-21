package logging

import (
	"regexp"
	"strings"
)

// Itervox puts untrusted text between delimiter tags: the project brief in
// a run's prompt between project-context tags (internal/knowledge), and a
// research answer between untrusted-work-data tags (internal/server). Text
// inside either block must not end it early or open another, so both
// defuse every occurrence of either tag with DefuseUntrustedTags.

// untrustedTagRe matches an opening or closing delimiter tag in any case or
// spacing, with or without attributes or a trailing slash.
var untrustedTagRe = regexp.MustCompile(`(?i)<\s*/?\s*(?:project-context|untrusted-work-data)\b[^>]*>`)

// tagBrackets turns a tag's angle brackets into look-alikes no parser reads
// as a tag.
var tagBrackets = strings.NewReplacer("<", "‹", ">", "›")

// DefuseUntrustedTags neutralizes every delimiter tag in s (project-context,
// untrusted-work-data, any spelling), so s cannot end or start a delimited
// block wherever it is placed.
func DefuseUntrustedTags(s string) string {
	return untrustedTagRe.ReplaceAllStringFunc(s, tagBrackets.Replace)
}
