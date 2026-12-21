package answers

import (
	"slices"
	"time"
)

// Answers the manager keeps citing (docs/design/manager.md §5). When the
// manager's drafts on several issues cite the same earlier answer, and
// people send those drafts, that answer is a fact the project keeps
// needing. The orchestrator proposes it for the project brief, or as a
// memory entry where no brief applies, through the approvals that exist.

// NeededFact is an earlier answer that drafts on at least RepeatIssues
// issues cited.
type NeededFact struct {
	// ID is the cited answer's EntryID.
	ID string
	// Question, Answer and At are the cited answer's.
	Question string
	Answer   string
	At       time.Time
	// Issues are the issues whose drafts cited it, in the order they first
	// did, one each.
	Issues []string
	// Projects maps an issue of Issues to its tracker project, when the
	// log recorded one with its answer.
	Projects map[string]string
}

// countsAsCitation reports whether the sources of e's draft count: e is a
// person's answer that sent the draft as it was or edited it. A person's
// own answer over a draft, and an agent's answer, never count.
func countsAsCitation(e Entry) bool {
	return e.Via != ViaAgent && (e.Draft == DraftAsIs || e.Draft == DraftEdited)
}

// citedAnswers lists the answers e's draft cited (their ids), each once.
func citedAnswers(e Entry) []string {
	var ids []string
	for _, src := range e.Sources {
		if id, ok := CitedAnswer(src); ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// CitesAnswers reports whether e could add to a needed fact: a draft a
// person sent that cited an earlier answer. A cheap check before the log is
// read.
func CitesAnswers(e Entry) bool {
	return countsAsCitation(e) && len(citedAnswers(e)) > 0
}

// FindNeededFacts reports the earlier answers latest's draft cited that
// drafts on at least RepeatIssues issues have now cited. entries is the log
// within its window, latest included or not. Only drafts people sent as
// they were or edited count, an issue counts once, and the cited answer must
// still be in the log and be a person's. A fact is reported only when
// latest's issue had not cited it before, so each issue adds its evidence
// once.
func FindNeededFacts(entries []Entry, latest Entry) []NeededFact {
	ids := citedAnswers(latest)
	if !countsAsCitation(latest) || len(ids) == 0 {
		return nil
	}
	latestID := EntryID(latest)
	var out []NeededFact
	for _, id := range ids {
		fact := NeededFact{ID: id, Projects: map[string]string{}}
		found, newIssue := false, true
		add := func(e Entry) {
			if !slices.Contains(fact.Issues, e.Identifier) {
				fact.Issues = append(fact.Issues, e.Identifier)
			}
			if _, ok := fact.Projects[e.Identifier]; !ok && e.Project != "" {
				fact.Projects[e.Identifier] = e.Project
			}
		}
		for _, e := range entries {
			eid := EntryID(e)
			if eid == id && e.Via != ViaAgent && e.Question != "" && e.Answer != "" {
				found = true
				fact.Question, fact.Answer, fact.At = e.Question, e.Answer, e.At
			}
			if eid == latestID || !countsAsCitation(e) || !slices.Contains(citedAnswers(e), id) {
				continue
			}
			if e.Identifier == latest.Identifier {
				newIssue = false
			}
			add(e)
		}
		add(latest)
		if found && newIssue && len(fact.Issues) >= RepeatIssues {
			out = append(out, fact)
		}
	}
	return out
}
