package server

import (
	"math"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
)

// What leaves the daemon for the research action, whatever the
// WorkResearcher returned: the untrusted notice, the known kinds, and every
// text field redacted before it is cut, with control characters and the
// delimiter tags defused, within its bound.

// boundWorkSearch is a researcher's search answer as it leaves the daemon:
// marked untrusted, at most limit results of a known kind, every text field
// redacted, defused and bounded.
func boundWorkSearch(v WorkSearchView, limit int) WorkSearchView {
	out := WorkSearchView{
		Untrusted: ResearchUntrusted,
		Search:    memory.SearchBM25,
		Results:   make([]WorkSearchItem, 0, min(len(v.Results), limit)),
	}
	if v.Search == memory.SearchHybrid {
		out.Search = v.Search
	}
	for _, it := range v.Results {
		if len(out.Results) == limit {
			break
		}
		if !validWorkKind(it.Kind) {
			continue
		}
		out.Results = append(out.Results, WorkSearchItem{
			ID:         researchLine(it.ID, ResearchMaxIDBytes),
			Kind:       it.Kind,
			Identifier: researchLine(it.Identifier, researchFieldBytes),
			Title:      researchLine(it.Title, ResearchTitleBytes),
			State:      researchLine(it.State, researchFieldBytes),
			Link:       researchLink(it.Link),
			Snippet:    researchLine(it.Snippet, ResearchSnippetBytes),
			Score:      researchScore(it.Score),
		})
	}
	out.Unavailable = researchSources(v.Unavailable)
	out.Partial = v.Partial || len(out.Unavailable) > 0
	return out
}

// boundWorkRead is a researcher's read answer as it leaves the daemon:
// marked untrusted, every text field redacted, defused and bounded, at most
// ResearchMaxComments comments (the latest).
func boundWorkRead(v WorkReadView) WorkReadView {
	it := v.Item
	out := WorkReadView{Untrusted: ResearchUntrusted, Unavailable: researchSources(v.Unavailable)}
	out.Partial = v.Partial || len(out.Unavailable) > 0
	text, cut := researchText(it.Text, ResearchTextBytes)
	out.Item = WorkItem{
		ID:              researchLine(it.ID, ResearchMaxIDBytes),
		Kind:            it.Kind,
		Identifier:      researchLine(it.Identifier, researchFieldBytes),
		Title:           researchLine(it.Title, ResearchTitleBytes),
		State:           researchLine(it.State, researchFieldBytes),
		Link:            researchLink(it.Link),
		Text:            text,
		CommentsOmitted: max(0, it.CommentsOmitted),
		Truncated:       it.Truncated || cut,
	}
	if !validWorkKind(it.Kind) {
		out.Item.Kind = ""
	}
	comments := it.Comments
	if extra := len(comments) - ResearchMaxComments; extra > 0 {
		out.Item.CommentsOmitted += extra
		comments = comments[extra:]
	}
	for _, c := range comments {
		body, cut := researchText(c.Body, ResearchCommentBytes)
		out.Item.Truncated = out.Item.Truncated || cut
		out.Item.Comments = append(out.Item.Comments, WorkComment{
			Author: researchLine(c.Author, researchFieldBytes), At: c.At, Itervox: c.Itervox, Body: body,
		})
	}
	return out
}

// researchLine is s as a one-line field of a research answer: redacted, the
// delimiter tags defused, every run of whitespace and control characters
// one space, cut to maxBytes on a rune boundary ("…" marks a cut).
// Redaction comes before the cut, and the bound that keeps redaction cheap
// cuts between words (ResearchBound), so no cut leaves half a secret.
func researchLine(s string, maxBytes int) string {
	s = DefuseResearchTags(logging.RedactString(ResearchBound(s, 2*maxBytes)))
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	s, _ = cutResearch(s, maxBytes)
	return s
}

// researchText is s as a multi-line field: redacted, the delimiter tags
// defused, control characters other than newline and tab removed, cut to
// maxBytes on a rune boundary, as researchLine. cut reports a cut.
func researchText(s string, maxBytes int) (text string, cut bool) {
	bounded := ResearchBound(s, 2*maxBytes)
	clean := DefuseResearchTags(logging.RedactString(bounded))
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, clean)
	text, cut = cutResearch(strings.TrimSpace(clean), maxBytes)
	return text, cut || len(bounded) < len(s)
}

// ResearchBound cuts s to at most n bytes at the last whitespace before the
// bound, so no word, and so no secret, is split before it is redacted.
// Text with no whitespace in its first n bytes is not prose: none of it is
// kept. It bounds what research redacts; an answer is cut to its own,
// smaller bounds only after redaction.
func ResearchBound(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = issueplan.Cut(s, n)
	if i := strings.LastIndexFunc(s, unicode.IsSpace); i > 0 {
		return s[:i]
	}
	return ""
}

// cutResearch cuts s to at most maxBytes on a rune boundary, ending in "…"
// when it was cut.
func cutResearch(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	const ellipsis = "…"
	return strings.TrimSpace(issueplan.Cut(s, max(0, maxBytes-len(ellipsis)))) + ellipsis, true
}

// DefuseResearchTags neutralizes the delimiter tags (ResearchOpenTag,
// ResearchCloseTag) inside s, any case or spacing, so s cannot end or start
// a delimited block.
func DefuseResearchTags(s string) string {
	return researchTagRe.ReplaceAllStringFunc(s, func(m string) string {
		return strings.NewReplacer("<", "‹", ">", "›").Replace(m)
	})
}

// researchLink keeps an http(s) URL with a host, redacted; anything else
// is dropped.
func researchLink(s string) string {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	if s = researchLine(s, researchFieldBytes); strings.HasSuffix(s, "…") {
		return "" // a cut URL leads nowhere
	}
	return s
}

// researchScore is a finite, non-negative score rounded to three places.
func researchScore(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*1000) / 1000
}

// researchSources bounds the unavailable source names.
func researchSources(in []string) []string {
	var out []string
	for _, s := range in {
		s = researchLine(s, 32)
		if s == "" || len(out) == researchMaxUnavailable || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
	}
	return out
}
