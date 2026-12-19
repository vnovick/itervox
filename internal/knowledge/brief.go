// Package knowledge is the project brief: a per-project Markdown file
// (.itervox/knowledge/<project-slug>.md, committable and reviewed in git)
// that tells agents WHY their issue exists — the project's overview and
// documents, its initiatives and milestones — with each section citing the
// tracker source (URL + revision) it summarises, so a changed source marks
// its section stale.
//
// Nothing from tracker text becomes a brief without an approval: a refresh
// writes a proposal (runtime, gitignored) that `itervox knowledge approve`
// or the dashboard turns into the brief. The deterministic template (the
// concatenated, budget-truncated sources) may be approved automatically only
// when the operator opts in (knowledge.auto_approve_template).
//
// Every source text is redacted (logging.RedactString) before it is
// truncated or written, and the run-time prompt block wraps the brief and
// the issue's goal chain in a clearly delimited untrusted-data block.
//
// The package reads and writes files only; it never calls a tracker or an
// agent (internal/orchestrator does, off the event loop).
package knowledge

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logging"
)

// Size caps.
const (
	// MaxBriefBytes is the most a compiled brief may hold.
	MaxBriefBytes = 32 << 10
	// MaxSourceBytes is the most one section may take from its source.
	MaxSourceBytes = 8 << 10
	// MaxSources is the most sources one brief cites: as many as fit, each
	// with its worst-case heading, citation and source lines plus the least
	// body, within MaxBriefBytes — so Compose never has to cut a citation.
	MaxSources = (MaxBriefBytes - briefHeaderBytes) / (sectionOverheadBytes + minSourceBytes)
	// maxReadBytes bounds a brief or proposal file read from disk.
	maxReadBytes = 256 << 10
	// maxTitleBytes / maxURLBytes bound a source's title and URL.
	maxTitleBytes = 200
	maxURLBytes   = 400
	// briefHeaderBytes bounds the brief's header lines; sectionOverheadBytes
	// a section's heading, citation and source lines; minSourceBytes is the
	// least a section's body gets.
	briefHeaderBytes     = 1024
	sectionOverheadBytes = 3*maxTitleBytes + 2*maxURLBytes + 200
	minSourceBytes       = 200
)

// headerPrefix starts every brief Itervox writes.
const headerPrefix = "<!-- itervox-knowledge: v1"

// sourceLineRe matches a section's citation comment.
var sourceLineRe = regexp.MustCompile(`(?m)^<!-- itervox-source: (.*?) -->\s*$`)

// Citation is the tracker source a brief section summarises.
type Citation struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Title     string    `json:"title,omitempty"`
	URL       string    `json:"url,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

// Key identifies the source within a project ("document:d1").
func (c Citation) Key() string { return c.Kind + ":" + c.ID }

// CitationOf is the citation of a source.
func CitationOf(d domain.KnowledgeDoc) Citation {
	return Citation{Kind: d.Kind, ID: d.ID, Title: d.Title, URL: d.URL, UpdatedAt: d.UpdatedAt.UTC()}
}

// SourcesOf lists a project's sources in brief order — the project overview,
// its initiatives, documents, then milestones — dropping those with neither
// a body nor an id, bounded by MaxSources. Every title and body is redacted.
func SourcesOf(pc domain.ProjectContext) []domain.KnowledgeDoc {
	var out []domain.KnowledgeDoc
	add := func(d domain.KnowledgeDoc) {
		if d.ID == "" || len(out) >= MaxSources {
			return
		}
		d.Title = Truncate(oneLine(logging.RedactString(d.Title)), maxTitleBytes)
		if len(d.URL) > maxURLBytes {
			d.URL = "" // not a tracker link worth citing
		}
		d.Body = strings.TrimSpace(logging.RedactString(d.Body))
		d.UpdatedAt = d.UpdatedAt.UTC()
		if d.Body == "" && d.Kind != domain.KnowledgeSourceProject {
			return
		}
		out = append(out, d)
	}
	add(pc.Project)
	for _, group := range [][]domain.KnowledgeDoc{pc.Initiatives, pc.Documents, pc.Milestones} {
		for _, d := range group {
			add(d)
		}
	}
	return out
}

// Fingerprint identifies a set of source revisions: equal fingerprints mean
// no source changed.
func Fingerprint(cites []Citation) string {
	lines := make([]string, 0, len(cites))
	for _, c := range cites {
		lines = append(lines, c.Key()+"@"+c.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

// Citations are the citations of sources.
func Citations(sources []domain.KnowledgeDoc) []Citation {
	out := make([]Citation, 0, len(sources))
	for _, s := range sources {
		out = append(out, CitationOf(s))
	}
	return out
}

// sectionTitle is a section's heading.
func sectionTitle(d domain.KnowledgeDoc) string {
	kind := map[string]string{
		domain.KnowledgeSourceProject: "Project", domain.KnowledgeSourceInitiative: "Initiative",
		domain.KnowledgeSourceDocument: "Document", domain.KnowledgeSourceMilestone: "Milestone",
	}[d.Kind]
	return strings.TrimSpace(cmp.Or(kind, "Source") + ": " + oneLine(cmp.Or(d.Title, d.ID)))
}

// Compose writes a brief: one section per source, each starting with its
// citation, holding summaries[key] when the drafter wrote one and the
// source's own (budget-truncated) text otherwise. Compose with no summaries
// is the deterministic template. The citations are always the daemon's: a
// drafter can neither forge nor drop one.
func Compose(slug, name string, sources []domain.KnowledgeDoc, summaries map[string]string, draftedBy string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s slug=%s -->\n", headerPrefix, slug)
	fmt.Fprintf(&b, "# Project brief: %s\n\n", oneLine(cmp.Or(name, slug)))
	fmt.Fprintf(&b, "> Compiled by Itervox from the tracker (drafted by %s). Each section cites its source; "+
		"a changed source marks its section stale. Edit freely, but keep the itervox-source lines.\n", cmp.Or(draftedBy, "template"))
	// Each section's body gets an equal share of what the header and the
	// sections' own heading, citation and source lines (bounded by
	// maxTitleBytes / maxURLBytes) leave, so the brief never has to be cut
	// and every citation survives: a cut citation would read as a new,
	// uncited source on every refresh.
	per := MaxSourceBytes
	if n := len(sources); n > 0 {
		per = max(minSourceBytes, min(MaxSourceBytes, (MaxBriefBytes-briefHeaderBytes)/n-sectionOverheadBytes))
	}
	for _, s := range sources {
		c := CitationOf(s)
		body := strings.TrimSpace(logging.RedactString(summaries[c.Key()]))
		if body == "" {
			body = s.Body
		}
		if body == "" {
			body = "_(no description in the tracker)_"
		}
		// A source cannot plant a citation or header line of its own.
		body = Truncate(strings.ReplaceAll(body, "<!--", "&lt;!--"), per)
		fmt.Fprintf(&b, "\n## %s\n", sectionTitle(s))
		fmt.Fprintf(&b, "<!-- itervox-source: kind=%s id=%s updated=%s url=%s -->\n",
			token(c.Kind), token(c.ID), c.UpdatedAt.Format(time.RFC3339Nano), token(c.URL))
		ref := oneLine(cmp.Or(c.Title, c.ID))
		if c.URL != "" {
			ref = "[" + ref + "](" + c.URL + ")"
		}
		if c.UpdatedAt.IsZero() {
			fmt.Fprintf(&b, "_Source: %s_\n\n", ref)
		} else {
			fmt.Fprintf(&b, "_Source: %s, updated %s_\n\n", ref, c.UpdatedAt.Format("2006-01-02"))
		}
		b.WriteString(body)
		b.WriteString("\n")
	}
	return Truncate(b.String(), MaxBriefBytes)
}

// ParseCitations reads a brief's citations in section order.
func ParseCitations(brief string) []Citation {
	var out []Citation
	for _, m := range sourceLineRe.FindAllStringSubmatch(brief, -1) {
		if c := parseCitation(m[1]); c.Kind != "" && c.ID != "" {
			out = append(out, c)
		}
	}
	return out
}

// parseCitation reads one citation line's fields (key=value, space
// separated); unknown keys are ignored.
func parseCitation(fields string) Citation {
	var c Citation
	for _, f := range strings.Fields(fields) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		switch k {
		case "kind":
			c.Kind = v
		case "id":
			c.ID = v
		case "url":
			c.URL = v
		case "updated":
			if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
				c.UpdatedAt = t.UTC()
			}
		}
	}
	return c
}

// Staleness is how a brief's citations compare with the current sources.
type Staleness struct {
	// Stale are the cited sources whose revision changed.
	Stale []string `json:"stale,omitempty"`
	// Removed are the cited sources the tracker no longer has.
	Removed []string `json:"removed,omitempty"`
	// New are the current sources the brief does not cite.
	New []string `json:"new,omitempty"`
}

// Any reports whether anything changed.
func (s Staleness) Any() bool { return len(s.Stale)+len(s.Removed)+len(s.New) > 0 }

// Compare reports which of brief's sections are stale against current. An
// answer's citation (the section of answers the manager keeps using) is
// not a tracker source: it is never stale, removed or new.
func Compare(cited, current []Citation) Staleness {
	cited, current = trackerCitations(cited), trackerCitations(current)
	now := map[string]Citation{}
	for _, c := range current {
		now[c.Key()] = c
	}
	var s Staleness
	seen := map[string]bool{}
	for _, c := range cited {
		seen[c.Key()] = true
		cur, ok := now[c.Key()]
		switch {
		case !ok:
			s.Removed = append(s.Removed, c.Key())
		case !cur.UpdatedAt.Equal(c.UpdatedAt):
			s.Stale = append(s.Stale, c.Key())
		}
	}
	for _, c := range current {
		if !seen[c.Key()] {
			s.New = append(s.New, c.Key())
		}
	}
	return s
}

// Truncate cuts s to at most max bytes on a rune boundary, marking the cut.
func Truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	const mark = "\n…(truncated)"
	cut := max - len(mark)
	if cut <= 0 {
		return ""
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// oneLine collapses whitespace.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// token makes a citation field a single space-free token.
func token(s string) string {
	s = strings.ReplaceAll(oneLine(s), " ", "%20")
	return strings.ReplaceAll(s, "-->", "--%3E")
}
