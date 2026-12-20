package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/tracker"
)

// Related work in a run's prompt (docs/design/manager.md §3.1): startRun
// picks the items from the index's cache (related_index.go has the build)
// onto the run handle, records their identifiers on the RunEntry and folds
// the block into the prompt digest only when it is present; the worker puts
// the `## Related work` block right after the project context, unless a
// template prints `{{ related }}` itself.

// relatedReadIssueTimeout bounds the related route's by-identifier read of
// an issue that is neither running nor indexed.
const relatedReadIssueTimeout = 10 * time.Second

// relatedLinkRank orders the declared links state knows, strongest first.
var relatedLinkRank = map[string]int{
	related.ReasonBlocksThis: 0, related.ReasonBlockedByThis: 1, related.ReasonParentOfThis: 2,
	related.ReasonSubIssueOfThis: 3, related.ReasonInferredBlocks: 4, related.ReasonInferredBlockedBy: 5,
}

// relatedBaseQuery is the query part an issue gives itself: its text, its
// tracker blockers and its duplicates.
func relatedBaseQuery(issue domain.Issue) related.Query {
	q := related.Query{Identifier: issue.Identifier, Title: issue.Title, BlockedBy: relatedBlockers(issue.BlockedBy),
		DuplicatedBy: relatedDuplicates(issue.DuplicatedBy)}
	if issue.Description != nil {
		q.Description = *issue.Description
	}
	return q
}

// relatedQueryFor completes base, the query of the issue with tracker id
// issueID, from state: the declared links it knows (the dependency audit's
// issues blocked by this one, inferred dependency edges at or above their
// confidence threshold, the goal chain's parent), the live runs, and the
// answered questions of the answers source. Reads state only; the event
// loop (startRun) passes the live State, the related route a snapshot.
func (o *Orchestrator) relatedQueryFor(state State, issueID string, base related.Query, now time.Time) related.Query {
	q := base
	id := q.Identifier
	var links []related.Link
	for _, e := range state.DependencyAudit {
		if e == nil || e.Identifier == "" || e.Identifier == id {
			continue
		}
		for _, b := range relatedBlockers(e.BlockedBy) {
			if b.Identifier == id {
				l := related.ReverseLink(e.Identifier, b)
				l.State = e.IssueState
				links = append(links, l)
			}
		}
	}
	for _, e := range state.InferredDeps[id] {
		if !e.BelowThreshold {
			links = append(links, related.Link{Identifier: e.Source, Reason: related.ReasonInferredBlocks})
		}
	}
	for target, entries := range state.InferredDeps {
		if target == id {
			continue
		}
		if slices.ContainsFunc(entries, func(e InferredDepEntry) bool { return e.Source == id && !e.BelowThreshold }) {
			links = append(links, related.Link{Identifier: target, Reason: related.ReasonInferredBlockedBy})
		}
	}
	if gc, ok := o.knowledgeCache.chain(issueID, now); ok && issueID != "" && len(gc.Parents) > 0 && gc.Parents[0].Identifier != "" {
		p := gc.Parents[0]
		links = append(links, related.Link{Identifier: p.Identifier, Reason: related.ReasonParentOfThis, URL: p.URL})
	}
	slices.SortStableFunc(links, func(a, b related.Link) int {
		return cmp.Or(cmp.Compare(relatedLinkRank[a.Reason], relatedLinkRank[b.Reason]), cmp.Compare(a.Identifier, b.Identifier))
	})
	q.Links = append(slices.Clone(q.Links), links...)
	q.Live = map[string]bool{}
	for _, r := range state.Running {
		if r != nil && r.Issue.Identifier != "" {
			q.Live[r.Issue.Identifier] = true
		}
	}
	if src := o.relatedSources.Answers; src != nil {
		q.Answers = src.Answered(q)
	}
	return q
}

// resolveRunRelated picks a dispatch's related work from the cached index,
// within related.max_items and related.token_budget. The feature off, or an
// index not built yet: no block, never a wait. Event loop (startRun).
func (o *Orchestrator) resolveRunRelated(state *State, entry *RunEntry) related.Block {
	if !o.relatedOn() || entry == nil {
		return related.Block{}
	}
	idx := o.relatedIdx.index()
	if idx == nil {
		return related.Block{}
	}
	var s State
	if state != nil {
		s = *state
	}
	q := o.relatedQueryFor(s, entry.Issue.ID, relatedBaseQuery(entry.Issue), time.Now())
	return related.NewBlock(idx.Select(q, o.cfg.Related.MaxItems), o.cfg.Related.TokenBudget)
}

// runRelated returns the related work a worker's run was dispatched with; a
// worker started without a run (tests that call runWorker directly) has
// none.
func runRelated(ctx context.Context) related.Block {
	if h := runFrom(ctx); h != nil {
		return h.related
	}
	return related.Block{}
}

// relatedPlacedByTemplates reports whether one of a run's templates prints
// the `related` binding itself (the run's base template, its profile's
// SOUL.md / INSTRUCTIONS.md / prompt, the automation's instructions), in
// which case the automatic block is left out — the way `{{ rules }}` and
// `{{ project }}` suppress theirs.
func relatedPlacedByTemplates(template string, profile config.AgentProfile, automation *AutomationDispatch) bool {
	return related.TemplatePlacesRelated(runTemplates(template, profile, automation)...)
}

// RelatedWorkResult is an issue's related work as the dashboard reads it.
type RelatedWorkResult struct {
	// Enabled is related.enabled.
	Enabled bool
	// Ready is set once the index has been built.
	Ready bool
	// Items are what a run of the issue dispatched now would get.
	Items []related.Item
	// Unavailable is set when the issue is neither running nor indexed and
	// the tracker did not answer for it (a rate limit, a timeout): Items
	// then hold only what is known locally, the declared links of the index
	// and the dependency state, not what the issue's own text and links
	// would add.
	Unavailable bool
}

// RelatedWork picks identifier's related work the way a run dispatched now
// would get it: the same index, query, relevance bar, item ceiling and
// budget. Off the event loop (an HTTP goroutine): it reads the snapshot and
// the index cache; an issue neither running nor indexed is read from the
// tracker by identifier (bounded). An issue the tracker does not know has
// no items. When the tracker does not answer, the result keeps the links
// known locally and is marked Unavailable, never an empty "nothing
// related"; a warning is logged (once a minute per issue).
func (o *Orchestrator) RelatedWork(ctx context.Context, identifier string) RelatedWorkResult {
	if !o.relatedOn() {
		return RelatedWorkResult{}
	}
	idx := o.relatedIdx.index()
	if idx == nil {
		return RelatedWorkResult{Enabled: true}
	}
	snap := o.Snapshot()
	issueID, base, ok := relatedRunningBase(snap, identifier)
	if !ok {
		if is, found := idx.Lookup(identifier); found {
			issueID, ok = is.ID, true
			base = related.Query{Identifier: is.Identifier, Title: is.Title, Description: is.Description,
				BlockedBy: is.BlockedBy, DuplicatedBy: is.DuplicatedBy}
		}
	}
	unavailable := false
	if !ok && o.tracker != nil {
		rctx, cancel := context.WithTimeout(ctx, relatedReadIssueTimeout)
		is, err := o.tracker.FetchIssueByIdentifier(rctx, identifier)
		cancel()
		switch {
		case err == nil && is != nil:
			issueID, base, ok = is.ID, relatedBaseQuery(*is), true
		case err != nil && !errors.Is(err, tracker.ErrNotFound):
			// The tracker did not answer: what is known locally (the
			// index's and the dependency state's declared links) is still
			// served, and the answer says the issue was not read.
			o.relatedIdx.warnUnread(identifier, err, time.Now())
			base, ok, unavailable = related.Query{Identifier: identifier}, true, true
		case err != nil:
			slog.Debug("orchestrator: related work: the tracker does not know the issue", "identifier", identifier,
				"error", logging.RedactString(err.Error()))
		}
	}
	if !ok {
		return RelatedWorkResult{Enabled: true, Ready: true}
	}
	q := o.relatedQueryFor(snap, issueID, base, time.Now())
	b := related.NewBlock(idx.Select(q, o.cfg.Related.MaxItems), o.cfg.Related.TokenBudget)
	return RelatedWorkResult{Enabled: true, Ready: true, Items: b.Items, Unavailable: unavailable}
}

// relatedRunningBase is the query base of identifier's running entry, if
// it is running.
func relatedRunningBase(s State, identifier string) (string, related.Query, bool) {
	for _, r := range s.Running {
		if r != nil && r.Issue.Identifier == identifier {
			return r.Issue.ID, relatedBaseQuery(r.Issue), true
		}
	}
	return "", related.Query{}, false
}
