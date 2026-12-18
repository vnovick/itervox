package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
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
