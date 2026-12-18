package main

import (
	"cmp"
	"context"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// researchTimeout bounds one research request's reads (the tracker list
// read, a by-ID read, the files). `itervox action search-work` and
// `read-work` wait this long plus the default action budget.
const researchTimeout = 25 * time.Second

// researchIndexBytes bounds the text of one item a read redacts and returns
// (an issue's description, a comment, a handoff): what lies beyond is never
// read into an answer.
const researchIndexBytes = 32 << 10

// researchRankBytes bounds the free text of one item a search ranks and
// cuts a snippet from (an issue's description, an answer): every search
// ranks the whole corpus again, so this keeps one search cheap.
const researchRankBytes = 8 << 10

// researchMaxHandoffs bounds the handoffs one search ranks (each issue's
// newest 50 already, Orchestrator.Handoffs).
const researchMaxHandoffs = 1000

// researchSnippetLead is how much text a snippet keeps before its match.
const researchSnippetLead = 80

// Field weights: a title's words count three times and a label's twice
// (memory's tag and label weights), so a match on what an item is outranks
// a passing mention in its text.
const (
	researchTitleWeight = 3
	researchLabelWeight = 2
)

// Source names a search reports as unavailable.
const (
	researchSourceTracker = "tracker"
	researchSourcePlans   = "plans"
	researchSourceMemory  = "memory"
	researchSourceAnswers = "answers"
)

// researchAdapter implements server.WorkResearcher: the read-only research
// action (allowed_actions: research; `itervox action search-work` and
// `read-work`, docs/design/manager.md §4.1). It runs on the request's
// goroutine, never the event loop, and changes nothing. It reads the
// tracked issues through the tracker (the list read the dashboard makes,
// answered from the tracker store when that is on; reading an issue adds
// one by-ID read for its comments), the plan files, the handoffs in the
// issues' worktrees, the PR outcome ledger as of the last snapshot, the
// memory entries the run's profile may use, and the answers log. Reads stay
// inside this project: issues come from the tracked scope only, and the
// other records are the project's own. What it returns goes back to the
// asking agent only: none of it is recorded, fed, logged or put in a
// prompt.
type researchAdapter struct {
	workflowPath string
	tr           tracker.Tracker
	// states are the tracked states: backlog, active, terminal and
	// completion, the runtime-settable ones read through the cfgMu getter.
	states func() []string
	plans  *issueplan.Store
	// handoffs lists an issue's handoffs (Orchestrator.Handoffs) and
	// worktree is its workspace directory (Orchestrator.WorktreePath, ""
	// when it has none).
	handoffs func(identifier string) []orchestrator.HandoffRef
	worktree func(identifier string) string
	// prs is the PR outcome ledger as of the last snapshot
	// (Orchestrator.PROutcomes).
	prs func() []orchestrator.PROutcome
	// history is the project's run history (Orchestrator.RunHistory): the
	// issues Itervox worked on, and their titles when the tracker list does
	// not name them (an outage, an issue that left the scope).
	history func() []orchestrator.CompletedRun
	// answers is the answers log (see answersSource).
	answers answersSource
}

var _ server.WorkResearcher = (*researchAdapter)(nil)

// newResearchAdapter wires research over the orchestrator's read-only
// accessors, the tracker the dashboard reads and the plan service's store.
func newResearchAdapter(cfg *config.Config, orch *orchestrator.Orchestrator, tr tracker.Tracker, plans *issueplan.Store) *researchAdapter {
	return &researchAdapter{
		workflowPath: cfg.WorkflowPath,
		tr:           tr,
		states: func() []string {
			active, terminal, completion := orch.TrackerStatesCfg()
			// BacklogStates has no runtime setter: read without cfgMu.
			return deduplicateStates(cfg.Tracker.BacklogStates, active, terminal, completion)
		},
		plans:    plans,
		handoffs: orch.Handoffs,
		worktree: orch.WorktreePath,
		prs:      orch.PROutcomes,
		history:  orch.RunHistory,
		answers:  noAnswers{},
	}
}

// researchAnswer is one answered question as research reads it from the
// answers log (docs/design/manager.md §4.2): the issue that asked, the
// question (its first lines, redacted), the answer, who answered and when.
type researchAnswer struct {
	ID         string
	Identifier string
	Question   string
	Answer     string
	// AnsweredBy is who answered: a person, Slack, the manager.
	AnsweredBy string
	AnsweredAt time.Time
}

// answersSource is where research reads answered questions.
//
// The answers log does not exist yet, so research uses noAnswers and finds
// none. It plugs in here: set researchAdapter.answers in newResearchAdapter
// to an answersSource over the log's entries (newest first, bounded as the
// log is). search-work then ranks them with the other kinds (the question's
// words count double) and leaves out the asking issue's own, and read-work
// serves "answer:<ID>".
type answersSource interface {
	// Answers returns the answered questions the project keeps. An error
	// makes a search partial ("answers" unavailable) and a read of an
	// answer fail as unavailable.
	Answers(ctx context.Context) ([]researchAnswer, error)
}

// noAnswers is the answers source until the answers log exists.
type noAnswers struct{}

// Answers implements answersSource: none yet.
func (noAnswers) Answers(context.Context) ([]researchAnswer, error) { return nil, nil }

// researchItem is one record a search ranks: its result fields, the fields
// that are ranked (raw, never returned), the text a snippet is cut from
// (redacted first) and when it last changed (ties go to the newer).
type researchItem struct {
	server.WorkSearchItem
	fields  []memory.WeightedText
	excerpt string
	updated time.Time
}

// researchCorpus is what one search ranks, with the sources it could not
// read.
type researchCorpus struct {
	items       []researchItem
	unavailable []string
}

// trackedIssues is the tracked scope's issues: the dashboard's list read
// (answered from the tracker store when it is on).
func (a *researchAdapter) trackedIssues(ctx context.Context) ([]domain.Issue, error) {
	return a.tr.FetchIssuesByStates(ctx, a.states())
}

// SearchWork implements server.WorkResearcher: every record ranked against
// the query with memory's BM25, the best req.Limit that share a word with
// it, ties to the more recently changed. The asking issue's own records are
// left out.
func (a *researchAdapter) SearchWork(ctx context.Context, req server.WorkSearchRequest) (server.WorkSearchView, error) {
	ctx, cancel := context.WithTimeout(ctx, researchTimeout)
	defer cancel()
	c := a.corpus(ctx, req.Identifier, req.Profile)
	docs := make([][]memory.WeightedText, len(c.items))
	for i, it := range c.items {
		docs[i] = it.fields
	}
	scores := memory.ScoreTexts(req.Query, docs)
	var hits []int
	for i, s := range scores {
		if s > 0 {
			hits = append(hits, i)
		}
	}
	slices.SortFunc(hits, func(x, y int) int {
		return cmp.Or(
			cmp.Compare(scores[y], scores[x]),
			c.items[y].updated.Compare(c.items[x].updated),
			strings.Compare(c.items[x].ID, c.items[y].ID),
		)
	})
	out := server.WorkSearchView{
		Search:      memory.SearchBM25,
		Results:     []server.WorkSearchItem{},
		Partial:     len(c.unavailable) > 0,
		Unavailable: c.unavailable,
	}
	for _, i := range hits[:min(len(hits), max(1, req.Limit))] {
		r := c.items[i].WorkSearchItem
		r.Score = scores[i]
		r.Snippet = researchSnippet(c.items[i].excerpt, req.Query)
		out.Results = append(out.Results, r)
	}
	slog.Debug("research: search", "issue_identifier", req.Identifier, "ranked", len(c.items), "matched", len(hits), "returned", len(out.Results))
	return out, nil
}

// corpus gathers the records a search ranks, leaving out exclude's.
func (a *researchAdapter) corpus(ctx context.Context, exclude, profile string) researchCorpus {
	var c researchCorpus
	titles := map[string]string{} // issue titles, for plans and pull requests
	known := map[string]bool{}    // the issues whose handoffs are searched
	issues, err := a.trackedIssues(ctx)
	if err != nil {
		slog.Warn("research: tracker list read failed; searching without the tracked issues", "error", err)
		c.unavailable = append(c.unavailable, researchSourceTracker)
	}
	listed := map[string]bool{}
	for _, iss := range issues {
		titles[iss.Identifier] = iss.Title
		listed[iss.Identifier], known[iss.Identifier] = true, true
		if iss.Identifier != exclude {
			c.items = append(c.items, issueResearchItem(iss))
		}
	}
	// The run history names the other issues Itervox worked on here: the
	// tracker's title wins, else the newest run's (history is oldest first).
	for _, r := range a.runHistory() {
		if r.Identifier == "" {
			continue
		}
		known[r.Identifier] = true
		if !listed[r.Identifier] && r.Title != "" {
			titles[r.Identifier] = r.Title
		}
	}
	if a.plans != nil {
		plans, errs := a.plans.List()
		for _, err := range errs {
			slog.Warn("research: plan file ignored", "error", err)
		}
		if len(errs) > 0 {
			c.unavailable = append(c.unavailable, researchSourcePlans)
		}
		for _, p := range plans {
			known[p.Identifier] = true
			if it, ok := planResearchItem(p, titles[p.Identifier]); ok && p.Identifier != exclude {
				c.items = append(c.items, it)
			}
		}
	}
	if a.prs != nil {
		for _, pr := range a.prs() {
			if pr.Identifier != "" {
				known[pr.Identifier] = true
			}
			if pr.Identifier != exclude {
				c.items = append(c.items, prResearchItem(pr, titles[pr.Identifier]))
			}
		}
	}
	c.items = append(c.items, a.handoffItems(known, exclude)...)
	entries, ferrs := memory.ReadEntries(a.workflowPath)
	for _, e := range ferrs {
		slog.Warn("research: memory file ignored", "scope", e.Scope, "path", e.Path, "error", e.Message)
	}
	if len(ferrs) > 0 {
		c.unavailable = append(c.unavailable, researchSourceMemory)
	}
	for _, e := range memory.ApplicableEntries(entries, profile) {
		c.items = append(c.items, memoryResearchItem(e))
	}
	if a.answers != nil {
		answers, err := a.answers.Answers(ctx)
		if err != nil {
			slog.Warn("research: answers log unreadable", "error", err)
			c.unavailable = append(c.unavailable, researchSourceAnswers)
		}
		for _, ans := range answers {
			if ans.Identifier != exclude {
				c.items = append(c.items, answerResearchItem(ans))
			}
		}
	}
	return c
}

// runHistory is the project's run history, oldest first.
func (a *researchAdapter) runHistory() []orchestrator.CompletedRun {
	if a.history == nil {
		return nil
	}
	return a.history()
}

// handoffItems are the handoffs of the known issues but exclude, at most
// researchMaxHandoffs.
func (a *researchAdapter) handoffItems(known map[string]bool, exclude string) []researchItem {
	if a.handoffs == nil {
		return nil
	}
	ids := make([]string, 0, len(known))
	for id := range known {
		if id != exclude {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var out []researchItem
	for _, id := range ids {
		for _, ref := range a.handoffs(id) {
			if len(out) == researchMaxHandoffs {
				return out
			}
			out = append(out, handoffResearchItem(id, ref))
		}
	}
	return out
}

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
	start := 0
	if spans := memory.MatchSpans(text, query, 1); len(spans) > 0 && spans[0][0] > researchSnippetLead {
		match := spans[0][0]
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
		if i := strings.IndexByte(text[start:], ' '); i >= 0 && i < researchSnippetLead {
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
