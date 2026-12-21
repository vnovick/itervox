package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/logging"
)

// Answers the manager keeps using (docs/design/manager.md §5). When the
// manager's drafts on several issues of a project cite the same earlier
// answer, the orchestrator proposes it for the project's brief: one entry
// per fact, "When an agent asks “…”: …", each citing the answer (kind
// answer, its id in the answers log) instead of a tracker source. The
// section goes through the proposals flow like any change to a brief:
//
//   - It never replaces a pending proposal: a fact joins the pending one,
//     or a new proposal built from the approved brief (or an empty one).
//     Either way one review approves or rejects it.
//   - It comes first, right after the brief's header: a run's token budget
//     cuts a brief from its end, and these answers are what agents asked.
//   - A refresh carries it over (the pending proposal's, else the approved
//     brief's), and Compare never counts an answer as stale, removed or
//     new: it is not a tracker source.
//   - Rejecting a proposal records the fingerprint of each answer it added
//     (Status.RejectedFacts), and the same answer is not proposed again.
//   - Bounded: at most MaxFacts entries in at most MaxFactsBytes, the
//     oldest going first; each question and answer one line, redacted and
//     bounded. The text is deterministic: no model call.

// CitationKindAnswer is the citation kind of an answer from the answers
// log; its id is the answer's id there.
const CitationKindAnswer = "answer"

// ReasonFacts is the reason of a proposal that only adds answers to the
// approved brief (or to an empty one).
const ReasonFacts = "facts"

// DraftedByAnswers names the answers log as a proposal's drafter.
const DraftedByAnswers = "answers log"

// FactsHeading opens the brief's section of answers.
const FactsHeading = "## Answers the manager keeps using"

// factsIntro is the section's first line.
const factsIntro = "_Questions agents asked on several issues, with the answer people sent each time " +
	"(from the answers log, not the tracker)._"

// Bounds of the section.
const (
	// MaxFacts is the most answers the section holds.
	MaxFacts = 10
	// MaxFactsBytes is the most the section may take.
	MaxFactsBytes = 4 << 10
	// maxFactQuestionBytes / maxFactAnswerBytes bound an entry's question
	// and answer.
	maxFactQuestionBytes = 300
	maxFactAnswerBytes   = 600
	// maxFactIssues bounds the issues an entry's citation names.
	maxFactIssues = 8
	// maxRejectedFacts bounds Status.RejectedFacts (the newest kept).
	maxRejectedFacts = 200
)

// Outcomes of ProposeFact.
const (
	// FactProposed: a new proposal (the approved brief plus the answer)
	// waits for approval.
	FactProposed = "proposed"
	// FactMerged: the answer joined the pending proposal.
	FactMerged = "merged"
	// FactPending: the pending proposal has it already.
	FactPending = "pending"
	// FactCurrent: the approved brief has it already.
	FactCurrent = "current"
	// FactRejected: a person rejected it before.
	FactRejected = "rejected"
)

// ErrBadFact: the fact has no usable id, question or answer.
var ErrBadFact = errors.New("knowledge: invalid answer for the brief")

// factIDRe is what an answer's id may look like to be cited.
var factIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Fact is an answered question the manager's drafts kept citing.
type Fact struct {
	// ID is the answer's id in the answers log.
	ID string
	// Question and Answer are what was asked and answered.
	Question string
	Answer   string
	// At is when it was answered.
	At time.Time
	// Issues are the issues whose drafts cited it.
	Issues []string
}

// factEntry is one entry of the section as written: its citation line and
// the text under it.
type factEntry struct {
	cite Citation
	line string
	text string
}

func (e factEntry) fingerprint() string { return factFingerprint(e.text) }

// factFingerprint identifies an entry's text: its words, lower-cased.
func factFingerprint(text string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(oneLine(text))))
	return hex.EncodeToString(sum[:8])
}

// factEntryOf writes f as an entry: redacted, one line, bounded, and
// unable to plant a citation of its own.
func factEntryOf(f Fact) (factEntry, error) {
	q, a := factLine(f.Question, maxFactQuestionBytes), factLine(f.Answer, maxFactAnswerBytes)
	if !factIDRe.MatchString(f.ID) || q == "" || a == "" {
		return factEntry{}, ErrBadFact
	}
	c := Citation{Kind: CitationKindAnswer, ID: f.ID, UpdatedAt: f.At.UTC()}
	line := fmt.Sprintf("<!-- itervox-source: kind=%s id=%s updated=%s", c.Kind, c.ID, c.UpdatedAt.Format(time.RFC3339Nano))
	var issues []string
	for _, id := range f.Issues {
		if id = token(id); id != "" && len(issues) < maxFactIssues {
			issues = append(issues, id)
		}
	}
	if len(issues) > 0 {
		line += " issues=" + strings.Join(issues, ",")
	}
	return factEntry{cite: c, line: line + " -->", text: "- When an agent asks “" + q + "”: " + a}, nil
}

// factLine is text as one bounded, redacted line that cannot open a
// citation comment.
func factLine(s string, n int) string {
	s = strings.ReplaceAll(oneLine(logging.RedactString(s)), "<!--", "&lt;!--")
	if len(s) <= n {
		return s
	}
	const ellipsis = "…"
	cut := n - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + ellipsis
}

// factsSection finds the section in brief: [start, end), start at the
// newline before its heading (0 when the brief opens with it).
func factsSection(brief string) (start, end int, ok bool) {
	switch {
	case strings.HasPrefix(brief, FactsHeading+"\n"):
		start = 0
	default:
		start = strings.Index(brief, "\n"+FactsHeading+"\n")
		if start < 0 {
			return 0, 0, false
		}
	}
	next := strings.Index(brief[start+1:], "\n## ")
	if next < 0 {
		return start, len(brief), true
	}
	return start, start + 1 + next, true
}

// parseFacts reads the section's entries, in order: each answer citation
// and the text under it, as written (a person may have edited it).
func parseFacts(brief string) []factEntry {
	start, end, ok := factsSection(brief)
	if !ok {
		return nil
	}
	var out []factEntry
	var cur *factEntry
	var text []string
	flush := func() {
		if cur != nil {
			if cur.text = strings.TrimSpace(strings.Join(text, "\n")); cur.text != "" {
				out = append(out, *cur)
			}
		}
		cur, text = nil, nil
	}
	for line := range strings.SplitSeq(brief[start:end], "\n") {
		if m := sourceLineRe.FindStringSubmatch(line); m != nil {
			flush()
			if c := parseCitation(m[1]); c.Kind == CitationKindAnswer && c.ID != "" {
				cur = &factEntry{cite: c, line: strings.TrimSpace(line)}
			}
			continue
		}
		if cur != nil {
			text = append(text, line)
		}
	}
	flush()
	return out
}

// factsBlock is the section for entries ("" for none): it starts with a
// newline and its heading, and ends with a newline.
func factsBlock(entries []factEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n" + FactsHeading + "\n" + factsIntro + "\n\n")
	for _, e := range entries {
		b.WriteString(e.line + "\n" + e.text + "\n")
	}
	return b.String()
}

// withFacts is brief with its section replaced by entries (removed when
// there are none). The section goes right before the first section after
// the header, else at the end. Taking the section out again gives brief
// back unchanged.
func withFacts(brief string, entries []factEntry) string {
	if start, end, ok := factsSection(brief); ok {
		brief = brief[:start] + brief[end:]
	}
	block := factsBlock(entries)
	if block == "" {
		return brief
	}
	if i := strings.Index(brief, "\n## "); i >= 0 {
		return brief[:i] + block + brief[i:]
	}
	return brief + block
}

// boundFacts keeps the newest MaxFacts entries that fit in MaxFactsBytes
// (always the newest one).
func boundFacts(entries []factEntry) []factEntry {
	entries = entries[max(0, len(entries)-MaxFacts):]
	for len(entries) > 1 && len(factsBlock(entries)) > MaxFactsBytes {
		entries = entries[1:]
	}
	return entries
}

// hasFact reports whether entries hold e: the same answer, or the same text.
func hasFact(entries []factEntry, e factEntry) bool {
	fp := e.fingerprint()
	return slices.ContainsFunc(entries, func(o factEntry) bool {
		return strings.EqualFold(o.cite.ID, e.cite.ID) || o.fingerprint() == fp
	})
}

// addedFacts are the entries of proposed that approved does not hold.
func addedFacts(proposed, approved []factEntry) []factEntry {
	var out []factEntry
	for _, e := range proposed {
		if !hasFact(approved, e) {
			out = append(out, e)
		}
	}
	return out
}

// factCitations are the entries' citations.
func factCitations(entries []factEntry) []Citation {
	out := make([]Citation, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.cite)
	}
	return out
}

// trackerCitations are the citations of tracker sources (no answers).
func trackerCitations(cites []Citation) []Citation {
	var out []Citation
	for _, c := range cites {
		if c.Kind != CitationKindAnswer {
			out = append(out, c)
		}
	}
	return out
}

// AddedAnswers are the citations of the answers proposal adds to the
// approved brief: what a person approves or rejects with it, besides any
// tracker sections.
func AddedAnswers(proposal, approved string) []Citation {
	return factCitations(addedFacts(parseFacts(proposal), parseFacts(approved)))
}

// AnswerTexts are the answers slug's approved brief holds and its pending
// proposal adds, as written ("- When an agent asks “…”: …"): what another
// way of proposing an answer checks so as not to propose it twice.
func (s Store) AnswerTexts(slug string) ([]string, error) {
	if !ValidSlug(slug) {
		return nil, ErrBadSlug
	}
	brief, err := s.Brief(slug)
	if err != nil {
		return nil, err
	}
	p, err := s.Proposal(slug)
	if err != nil {
		return nil, err
	}
	entries := parseFacts(brief)
	if p != nil {
		entries = append(entries, addedFacts(parseFacts(p.Brief), entries)...)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.text)
	}
	return out, nil
}

// rejectFacts adds the fingerprints of entries to list, once each, keeping
// the newest maxRejectedFacts.
func rejectFacts(list []string, entries []factEntry) []string {
	for _, e := range entries {
		if fp := e.fingerprint(); !slices.Contains(list, fp) {
			list = append(list, fp)
		}
	}
	return list[max(0, len(list)-maxRejectedFacts):]
}

// ProposeFact proposes f for the project's brief, through the proposals
// flow, and returns what it did (FactProposed, FactMerged, FactPending,
// FactCurrent or FactRejected). An answer rejected before is not proposed
// again; one the approved brief or the pending proposal holds already is
// left alone. Otherwise it joins the pending proposal, whose other
// sections stay as they are, or, with none pending, a new proposal of the
// approved brief (or an empty one) plus the answer. It never writes the
// brief. A status file that cannot be read fails it: the rejections in it
// could not be honoured.
func (s Store) ProposeFact(slug string, f Fact, now time.Time) (string, error) {
	if !ValidSlug(slug) {
		return "", ErrBadSlug
	}
	entry, err := factEntryOf(f)
	if err != nil {
		return "", err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	st, err := s.Status(slug)
	if err != nil {
		return "", err
	}
	if slices.Contains(st.RejectedFacts, entry.fingerprint()) {
		return FactRejected, nil
	}
	brief, err := s.Brief(slug)
	if err != nil {
		return "", err
	}
	approved := parseFacts(brief)
	if hasFact(approved, entry) {
		return FactCurrent, nil
	}
	prop, err := s.Proposal(slug)
	if err != nil {
		return "", err
	}
	if prop != nil {
		pending := parseFacts(prop.Brief)
		if hasFact(pending, entry) {
			return FactPending, nil
		}
		facts := boundFacts(append(pending, entry))
		prop.Brief = withFacts(prop.Brief, facts)
		prop.Sources = append(trackerCitations(prop.Sources), factCitations(facts)...)
		return FactMerged, writeJSON(s.proposalPath(slug), prop)
	}
	base := brief
	if base == "" {
		base = Compose(slug, "", nil, nil, DraftedByAnswers)
	}
	p := Proposal{
		Slug: slug, CreatedAt: now.UTC(), DraftedBy: DraftedByAnswers, Reason: ReasonFacts,
		// The tracker sections are the approved brief's: its revisions.
		Fingerprint: Fingerprint(trackerCitations(ParseCitations(brief))),
		Brief:       withFacts(base, boundFacts(append(approved, entry))),
	}
	p.Sources = ParseCitations(p.Brief)
	return FactProposed, writeJSON(s.proposalPath(slug), p)
}
