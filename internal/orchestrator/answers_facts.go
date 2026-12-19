package orchestrator

import (
	"log/slog"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/memory"
)

// A fact the manager keeps needing (docs/design/manager.md §5). On the
// answers goroutine (recordAnswer's, joined by answersWg), never the event
// loop, next to the repeated-answer check: when a person sends a draft that
// cited an earlier answer, and drafts on answers.RepeatIssues issues have
// now cited it (answers.FindNeededFacts), that answer is proposed
//
//   - for the brief of each project in which drafts on RepeatIssues of the
//     issues cited it, when knowledge.enabled is on
//     (knowledge.Store.ProposeFact: it joins the pending proposal or opens
//     one; it never writes the brief). The issues' project is the one the
//     answers log recorded with each answer (the issue's ProjectSlug).
//   - else, where no brief applies (issues with no tracker project, a fact
//     spread over projects so that none reaches the count, or briefs off),
//     as a memory entry through the lessons review
//     (memory.ManagerFactEntry, trigger manager_fact), so every tracker
//     learns through a gate that exists. It is worded like a repeated
//     answer, so the same answer is never two lessons.
//
// Nothing reaches a prompt before a person approves it. The loop hears of
// a proposal only as a feed event (brief_proposed or lesson_proposed),
// never its text.

// FeedBriefProposed: an answer the manager keeps using was proposed for a
// project's brief. The payload names the project, what was added (kind
// "answer") and whether it opened a proposal ("proposed") or joined the
// pending one ("merged"); never the text.
const FeedBriefProposed = "brief_proposed"

// proposeNeededFacts proposes the earlier answers latest's draft cited that
// drafts on RepeatIssues issues have now cited. The answers goroutine.
func (o *Orchestrator) proposeNeededFacts(l *answers.Log, latest answers.Entry) {
	if !answers.CitesAnswers(latest) || (!o.knowledgeOn() && !o.lessonsOn()) {
		return
	}
	entries, err := l.Read()
	if err != nil {
		slog.Warn("orchestrator: answers log not read for answers the manager keeps citing", "identifier", latest.Identifier, "error", err)
		return
	}
	for _, f := range answers.FindNeededFacts(entries, latest) {
		if slugs := briefProjects(f); o.knowledgeOn() && len(slugs) > 0 {
			for _, slug := range slugs {
				o.proposeFactForBrief(f, slug, latest.Identifier)
			}
			continue
		}
		o.proposeFactAsMemory(f, latest.Identifier)
	}
}

// briefProjects are the projects whose brief should hold f, sorted: those
// in which drafts on at least RepeatIssues of its issues cited it.
func briefProjects(f answers.NeededFact) []string {
	count := map[string]int{}
	for _, issue := range f.Issues {
		if slug := f.Projects[issue]; knowledge.ValidSlug(slug) {
			count[slug]++
		}
	}
	var out []string
	for slug, n := range count {
		if n >= answers.RepeatIssues {
			out = append(out, slug)
		}
	}
	slices.Sort(out)
	return out
}

// proposeFactForBrief proposes f for slug's brief, with the issues of that
// project as its evidence. The answers goroutine.
func (o *Orchestrator) proposeFactForBrief(f answers.NeededFact, slug, identifier string) {
	var issues []string
	for _, issue := range f.Issues {
		if f.Projects[issue] == slug {
			issues = append(issues, issue)
		}
	}
	out, err := o.knowledgeStore().ProposeFact(slug, knowledge.Fact{
		ID: f.ID, Question: f.Question, Answer: f.Answer, At: f.At, Issues: issues,
	}, time.Now())
	if err != nil {
		slog.Warn("orchestrator: an answer the manager keeps citing was not proposed for the project brief",
			"identifier", identifier, "project", slug, "answer_id", f.ID, "error", err)
		return
	}
	slog.Info("orchestrator: an answer the manager keeps citing, for the project brief",
		"identifier", identifier, "project", slug, "answer_id", f.ID, "issues", len(issues), "outcome", out)
	if out == knowledge.FactProposed || out == knowledge.FactMerged {
		o.RecordFeedEvent(FeedEvent{Kind: FeedBriefProposed, Identifier: identifier,
			Payload: FeedPayload{Outcome: out, Kind: knowledge.CitationKindAnswer, Project: slug}})
	}
}

// proposeFactAsMemory proposes f as a memory entry through the lessons
// review (memory.lessons on). The answers goroutine.
func (o *Orchestrator) proposeFactAsMemory(f answers.NeededFact, identifier string) {
	if !o.lessonsOn() {
		return
	}
	store := memory.Store{WorkflowPath: o.cfg.WorkflowPath}
	res, err := store.ProposeLesson(memory.ManagerFactEntry(f.Question, f.Answer, f.Issues), o.lessonProposeOptions())
	if err != nil {
		slog.Warn("orchestrator: an answer the manager keeps citing was not proposed as memory",
			"identifier", identifier, "answer_id", f.ID, "error", err)
		return
	}
	slog.Info("orchestrator: an answer the manager keeps citing, as memory",
		"identifier", identifier, "answer_id", f.ID, "issues", len(f.Issues), "outcome", res.Outcome, "memory_id", res.Entry.ID)
	if res.Outcome == memory.LessonProposed || res.Outcome == memory.LessonApproved {
		o.RecordFeedEvent(FeedEvent{Kind: FeedLessonProposed, Identifier: identifier,
			Payload: FeedPayload{Outcome: string(res.Outcome), MemoryID: res.Entry.ID}})
	}
}
