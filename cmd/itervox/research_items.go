package main

import (
	"cmp"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// The records a research search ranks, one builder per kind: the result
// fields the agent sees, the fields that are ranked (raw, never returned),
// the text a snippet is cut from and when the record last changed.

func issueResearchItem(iss domain.Issue) researchItem {
	desc := server.ResearchBound(stringValue(iss.Description), researchRankBytes)
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindIssue, iss.Identifier), Kind: server.WorkKindIssue,
			Identifier: iss.Identifier, Title: iss.Title, State: iss.State, Link: stringValue(iss.URL),
		},
		fields: []memory.WeightedText{
			{Text: iss.Title, Weight: researchTitleWeight},
			{Text: strings.Join(iss.Labels, " "), Weight: researchLabelWeight},
			{Text: desc, Weight: 1},
		},
		excerpt: desc,
		updated: firstTime(iss.UpdatedAt, iss.CreatedAt),
	}
}

// planResearchItem is a plan as a search ranks it: its step titles first,
// then its summary, step details, files, decisions and checks. A plan still
// drafting with nothing in it yet is left out.
func planResearchItem(p issueplan.Plan, issueTitle string) (researchItem, bool) {
	if strings.TrimSpace(p.Summary) == "" && len(p.Steps) == 0 {
		return researchItem{}, false
	}
	var steps, details, files, other []string
	for _, s := range p.Steps {
		steps = append(steps, s.Title)
		details = append(details, s.Detail)
		files = append(files, s.Files...)
	}
	for _, q := range p.Questions {
		other = append(other, q.Text, p.Answers[q.ID])
	}
	other = append(append(append(other, p.Assumptions...), p.Risks...), p.Checks...)
	title := "Plan for " + p.Identifier
	if issueTitle != "" {
		title += ": " + issueTitle
	}
	excerpt := strings.TrimSpace(p.Summary)
	if len(steps) > 0 {
		excerpt += "\nSteps: " + strings.Join(steps, "; ")
	}
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindPlan, p.Identifier), Kind: server.WorkKindPlan,
			Identifier: p.Identifier, Title: title, State: p.Status,
		},
		fields: []memory.WeightedText{
			{Text: strings.Join(steps, "\n"), Weight: researchLabelWeight},
			{Text: p.Summary, Weight: 1},
			{Text: strings.Join(details, "\n"), Weight: 1},
			{Text: strings.Join(files, " "), Weight: 1},
			{Text: strings.Join(other, "\n"), Weight: 1},
		},
		excerpt: excerpt,
		updated: p.UpdatedAt,
	}, true
}

// prResearchItem is a pull request Itervox opened: ranked by its issue's
// title (the ledger keeps no PR title).
func prResearchItem(pr orchestrator.PROutcome, issueTitle string) researchItem {
	title := "Pull request"
	if n := prNumberOf(pr.PRURL); n != "" {
		title += " #" + n
	}
	if pr.Identifier != "" {
		title += " for " + pr.Identifier
	}
	if issueTitle != "" {
		title += ": " + issueTitle
	}
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindPR, pr.PRURL), Kind: server.WorkKindPR,
			Identifier: pr.Identifier, Title: title, State: pr.State, Link: pr.PRURL,
		},
		fields:  []memory.WeightedText{{Text: issueTitle, Weight: 1}},
		excerpt: prOutcomeLine(pr),
		updated: pr.UpdatedAt,
	}
}

// handoffResearchItem is a handoff, ranked by its title (its first
// heading; the file is read only by read-work).
func handoffResearchItem(identifier string, ref orchestrator.HandoffRef) researchItem {
	name := path.Base(ref.Path)
	state := "complete"
	if ref.Partial {
		state = "partial"
	}
	at, role := handoffNameParts(name)
	title := ref.Title
	if title == "" || title == name {
		title = "Handoff " + name
	}
	excerpt := "Handoff on " + identifier
	if role != "" {
		excerpt += " by " + role
	}
	if !at.IsZero() {
		excerpt += ", written " + at.UTC().Format(time.RFC3339)
	}
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindHandoff, identifier+"/"+name), Kind: server.WorkKindHandoff,
			Identifier: identifier, Title: title, State: state,
		},
		fields:  []memory.WeightedText{{Text: ref.Title, Weight: researchLabelWeight}},
		excerpt: excerpt,
		updated: at,
	}
}

func memoryResearchItem(e memory.Entry) researchItem {
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindMemory, e.ID), Kind: server.WorkKindMemory,
			Title: strings.TrimSpace(firstLine(e.Text)), State: string(e.Type),
		},
		fields: []memory.WeightedText{
			{Text: e.Text, Weight: 1},
			{Text: strings.Join(e.Tags, " "), Weight: researchTitleWeight},
		},
		excerpt: e.Text,
		updated: e.Updated,
	}
}

func answerResearchItem(ans researchAnswer) researchItem {
	q, a := server.ResearchBound(ans.Question, researchRankBytes), server.ResearchBound(ans.Answer, researchRankBytes)
	return researchItem{
		WorkSearchItem: server.WorkSearchItem{
			ID: server.WorkID(server.WorkKindAnswer, ans.ID), Kind: server.WorkKindAnswer,
			Identifier: ans.Identifier, Title: "Answered on " + ans.Identifier + ": " + strings.TrimSpace(firstLine(ans.Question)),
			State: "answered",
		},
		fields: []memory.WeightedText{
			{Text: q, Weight: researchLabelWeight},
			{Text: a, Weight: 1},
		},
		excerpt: "Q: " + q + "\nA: " + a,
		updated: ans.AnsweredAt,
	}
}

// researchSnippet is a short excerpt of text around the first word that
// matches query (its start when none does). It is redacted before it is
// cut, so a cut never leaves part of a secret; the server bounds it again.
func researchSnippet(text, query string) string {
	text = strings.Join(strings.Fields(logging.RedactString(server.ResearchBound(text, researchRankBytes))), " ")
	if len(text) <= server.ResearchSnippetBytes {
		return text
	}
	const ellipsis = "…"
	room := server.ResearchSnippetBytes - 2*len(ellipsis)
	start, match := 0, 0
	if spans := memory.MatchSpans(text, query, 1); len(spans) > 0 && spans[0][0] > researchSnippetLead {
		match = spans[0][0]
		start = match
		if i := strings.IndexByte(text[match-researchSnippetLead:match], ' '); i >= 0 {
			start = match - researchSnippetLead + i + 1
		}
	}
	if len(text)-start < room { // a match near the end: show the end, from a word
		start = len(text) - room
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		// From the next word, unless the match is in this one (a long URL
		// or path): the snippet never starts past its match.
		if i := strings.IndexByte(text[start:], ' '); i >= 0 && i < researchSnippetLead && start+i+1 <= match {
			start += i + 1
		}
	}
	snippet := issueplan.Cut(text[start:], room)
	if len(snippet) < len(text)-start {
		if i := strings.LastIndexByte(snippet, ' '); i > room/2 {
			snippet = snippet[:i]
		}
		snippet += ellipsis
	}
	if start > 0 {
		snippet = ellipsis + snippet
	}
	return snippet
}

// handoffNameParts reads a handoff file name, <ISO8601>_<role>.md (or
// .partial.md): when it was written and by which role. Zero and "" when the
// name does not say.
func handoffNameParts(name string) (time.Time, string) {
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".partial")
	stamp, role, ok := strings.Cut(base, "_")
	if !ok {
		return time.Time{}, ""
	}
	at, err := time.Parse("2006-01-02T15-04-05.000Z", stamp)
	if err != nil {
		return time.Time{}, role
	}
	return at, role
}

// prNumberOf is the number at the end of a pull request URL, "" when it has
// none.
func prNumberOf(prURL string) string {
	n := path.Base(strings.TrimRight(prURL, "/"))
	if n == "" || strings.ContainsFunc(n, func(r rune) bool { return r < '0' || r > '9' }) {
		return ""
	}
	return n
}

// prOutcomeLine says what became of a pull request and when.
func prOutcomeLine(pr orchestrator.PROutcome) string {
	line := cmp.Or(pr.State, "open")
	switch {
	case !pr.RevertedAt.IsZero():
		line += " " + pr.RevertedAt.UTC().Format(time.DateOnly)
	case !pr.ClosedAt.IsZero():
		line += " " + pr.ClosedAt.UTC().Format(time.DateOnly)
	}
	if !pr.OpenedAt.IsZero() {
		line += "; opened " + pr.OpenedAt.UTC().Format(time.DateOnly)
	}
	return line
}

// firstTime is the first non-nil time, zero when there is none.
func firstTime(ts ...*time.Time) time.Time {
	for _, t := range ts {
		if t != nil {
			return *t
		}
	}
	return time.Time{}
}
