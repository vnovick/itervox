package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/tracker"
)

// The project brief. Three paths, none of which reads the tracker on the
// event loop:
//
//   - Refresh (paced): maybeRefreshKnowledge, on the tick, picks one project
//     the polls saw (or one an operator asked for) whose last refresh is
//     older than knowledge.refresh_interval_hours, marks it in flight
//     (State.Knowledge, generation Seq) and hands it to a goSafe goroutine
//     joined by knowledgeWg. The goroutine reads the project context,
//     drafts through o.runner (sandbox mode, empty temp dir, hard
//     token/time budget — runDraftTurn, shared with lessons) or the
//     deterministic template, writes the proposal (internal/knowledge;
//     never the brief unless the template is auto-approved) and reports
//     EventKnowledgeRefreshed. A report whose Seq is not the current one (a
//     watchdog reclaimed a stuck refresh) changes nothing.
//   - Dispatch: startRun reads the approved brief from disk (like rules and
//     memory) onto the run handle; it is a prompt-digest component.
//   - Worker: before its first prompt the worker reads the issue's goal
//     chain (and the project's initiatives) through knowledgeCache and
//     builds the run's `## Project context` block.

// EventKnowledgeRefreshed reports a project brief refresh goroutine's result.
const EventKnowledgeRefreshed EventType = "KnowledgeRefreshed"

// EventKnowledgeRefreshRequested asks for a project's refresh at the next
// tick (Identifier is the slug; "" refreshes every known project).
const EventKnowledgeRefreshRequested EventType = "KnowledgeRefreshRequested"

// Bounds.
const (
	// maxKnowledgeProjects bounds State.Knowledge.Projects (most recently
	// seen kept).
	maxKnowledgeProjects = 50
	// knowledgeTrackerReadTimeout bounds one tracker read of the feature.
	knowledgeTrackerReadTimeout = 30 * time.Second
	// knowledgeGoalChainTTL is how long a goal chain read is reused.
	knowledgeGoalChainTTL = 10 * time.Minute
	// maxKnowledgeCacheEntries bounds each cache map; past it the map is
	// emptied (the next reads refill it).
	maxKnowledgeCacheEntries = 500
)

// KnowledgeState is the project brief's event-loop bookkeeping.
type KnowledgeState struct {
	// Projects are the project slugs recent polls returned issues for, with
	// when they were last seen.
	Projects map[string]time.Time
	// LastRefresh is when each project's last refresh started.
	LastRefresh map[string]time.Time
	// Requested are projects an operator asked to refresh now.
	Requested map[string]bool
	// InFlight / InFlightSlug / StartedAt describe the one running refresh;
	// Seq is its generation.
	InFlight     bool
	InFlightSlug string
	StartedAt    time.Time
	Seq          uint64
	// Unsupported is set once the tracker answered that it cannot read
	// project context: no further refresh is attempted this session.
	Unsupported bool
}

func (k KnowledgeState) clone() KnowledgeState {
	c := k
	c.Projects = maps.Clone(k.Projects)
	c.LastRefresh = maps.Clone(k.LastRefresh)
	c.Requested = maps.Clone(k.Requested)
	return c
}

// KnowledgeReport is the payload of EventKnowledgeRefreshed.
type KnowledgeReport struct {
	Seq       uint64
	Slug      string
	Outcome   string
	DraftedBy string
	Stale     int
	Err       error
	// Unsupported: the tracker cannot read project context.
	Unsupported bool
}

// knowledgeOn reports whether the feature is configured on.
func (o *Orchestrator) knowledgeOn() bool { return o != nil && o.cfg != nil && o.cfg.Knowledge.Enabled }

// knowledgeReader is the tracker's project context reader, nil when it has
// none.
func (o *Orchestrator) knowledgeReader() tracker.ProjectContextReader {
	r, _ := o.tracker.(tracker.ProjectContextReader)
	return r
}

// knowledgeStore is the project's knowledge files.
func (o *Orchestrator) knowledgeStore() knowledge.Store {
	return knowledge.Store{WorkflowPath: o.cfg.WorkflowPath}
}

// observeKnowledgeProjects records the project slugs a successful poll
// returned issues for. Event loop only.
func observeKnowledgeProjects(state *State, issues []domain.Issue, now time.Time) {
	for _, iss := range issues {
		if !knowledge.ValidSlug(iss.ProjectSlug) {
			continue
		}
		if state.Knowledge.Projects == nil {
			state.Knowledge.Projects = map[string]time.Time{}
		}
		state.Knowledge.Projects[iss.ProjectSlug] = now
	}
	for len(state.Knowledge.Projects) > maxKnowledgeProjects {
		oldest, at := "", now
		for slug, seen := range state.Knowledge.Projects {
			if seen.Before(at) || (seen.Equal(at) && (oldest == "" || slug < oldest)) {
				oldest, at = slug, seen
			}
		}
		delete(state.Knowledge.Projects, oldest)
	}
}

// requestKnowledgeRefresh marks slug (or, for "", every known project) to
// refresh at the next tick regardless of the interval. Event loop only.
func requestKnowledgeRefresh(state *State, slug string) {
	if state.Knowledge.Requested == nil {
		state.Knowledge.Requested = map[string]bool{}
	}
	if slug == "" {
		for s := range state.Knowledge.Projects {
			state.Knowledge.Requested[s] = true
		}
		return
	}
	if knowledge.ValidSlug(slug) {
		state.Knowledge.Requested[slug] = true
	}
}

// knowledgeRefreshable reports whether a refresh can run at all: the
// feature is on and the tracker reads project context (not yet answered
// unsupported). Safe off the loop (load-time cfg, an atomic mirror).
func (o *Orchestrator) knowledgeRefreshable() bool {
	return o.knowledgeOn() && o.knowledgeReader() != nil && !o.knowledgeUnsupported.Load()
}

// RequestKnowledgeRefresh asks the event loop to refresh slug's brief at
// the next tick ("" refreshes every known project). Non-blocking; ErrBusy
// when the event channel is full, knowledge.ErrRefreshUnavailable when no
// refresh can run (it would be accepted and never served). HTTP goroutines
// call it.
func (o *Orchestrator) RequestKnowledgeRefresh(slug string) error {
	if slug != "" && !knowledge.ValidSlug(slug) {
		return knowledge.ErrBadSlug
	}
	if !o.knowledgeRefreshable() {
		return knowledge.ErrRefreshUnavailable
	}
	select {
	case o.events <- OrchestratorEvent{Type: EventKnowledgeRefreshRequested, Identifier: slug}:
		return nil
	default:
		return ErrBusy
	}
}

// knowledgeRefreshDeadline is how long a refresh may stay in flight before
// the watchdog reclaims it: the tracker read plus the drafting budget plus
// a margin.
func (o *Orchestrator) knowledgeRefreshDeadline() time.Duration {
	return knowledgeTrackerReadTimeout + time.Duration(o.cfg.Knowledge.DraftTimeoutMs)*time.Millisecond + 30*time.Second
}

// nextKnowledgeProject is the project to refresh now: a requested one
// first (sorted), else the known project refreshed longest ago whose last
// refresh is older than the interval; "" for none.
func nextKnowledgeProject(k KnowledgeState, now time.Time, interval time.Duration) string {
	if len(k.Requested) > 0 {
		req := slices.Sorted(maps.Keys(k.Requested))
		return req[0]
	}
	best, bestAt := "", time.Time{}
	for _, slug := range slices.Sorted(maps.Keys(k.Projects)) {
		last, ok := k.LastRefresh[slug]
		if ok && now.Sub(last) < interval {
			continue
		}
		if best == "" || !ok || last.Before(bestAt) {
			best, bestAt = slug, last
			if !ok {
				return best
			}
		}
	}
	return best
}

// maybeRefreshKnowledge starts one project's refresh off the loop when the
// feature is on, the tracker can read project context and none is in
// flight. Event loop only.
func (o *Orchestrator) maybeRefreshKnowledge(state *State, now time.Time) {
	if !o.knowledgeOn() || state.Knowledge.Unsupported {
		return
	}
	reader := o.knowledgeReader()
	if reader == nil {
		return
	}
	k := &state.Knowledge
	if k.InFlight {
		if now.Sub(k.StartedAt) < o.knowledgeRefreshDeadline() {
			return
		}
		slog.Warn("orchestrator: project brief refresh did not report back; reclaiming", "project", k.InFlightSlug)
		k.InFlight = false
		k.Seq++ // its late report is now stale
	}
	if state.DispatchPaused.Halt { // #375: no new refresh until the resume
		return
	}
	interval := time.Duration(o.cfg.Knowledge.RefreshIntervalHours) * time.Hour
	slug := nextKnowledgeProject(*k, now, interval)
	if slug == "" {
		return
	}
	k.Seq++
	k.InFlight, k.InFlightSlug, k.StartedAt = true, slug, now
	if k.LastRefresh == nil {
		k.LastRefresh = map[string]time.Time{}
	}
	k.LastRefresh[slug] = now
	// Bounded like Projects: only known projects (and this one) keep a
	// stamp; an evicted or merely requested slug's stamp goes.
	maps.DeleteFunc(k.LastRefresh, func(s string, _ time.Time) bool {
		_, known := k.Projects[s]
		return !known && s != slug
	})
	delete(k.Requested, slug)
	seq := k.Seq
	plan := o.knowledgeDraftPlan()
	autoApprove := o.cfg.Knowledge.AutoApproveTemplate
	store := o.knowledgeStore()
	ctx := context.Background()
	if p := o.runCtx.Load(); p != nil {
		ctx = *p
	}
	goSafe(&o.knowledgeWg, "knowledge-refresh", slug, func() {
		rep := o.refreshKnowledge(ctx, reader, store, slug, plan, autoApprove, now)
		rep.Seq, rep.Slug = seq, slug
		select {
		case o.events <- OrchestratorEvent{Type: EventKnowledgeRefreshed, Knowledge: &rep}:
		case <-ctx.Done():
		}
	}, func() {
		o.sendEventBounded(OrchestratorEvent{Type: EventKnowledgeRefreshed, Knowledge: &KnowledgeReport{
			Seq: seq, Slug: slug, Err: errors.New("project brief refresh panicked"),
		}}, "")
	})
}

// refreshKnowledge reads one project's context and refreshes its brief
// files. Off the event loop: touches the tracker, the cache and files,
// never State.
func (o *Orchestrator) refreshKnowledge(ctx context.Context, reader tracker.ProjectContextReader, store knowledge.Store,
	slug string, plan lessonDraftPlan, autoApprove bool, now time.Time) KnowledgeReport {
	rctx, cancel := context.WithTimeout(ctx, knowledgeTrackerReadTimeout)
	pc, err := reader.FetchProjectContext(rctx, slug)
	cancel()
	if errors.Is(err, tracker.ErrProjectContextUnsupported) {
		return KnowledgeReport{Unsupported: true}
	}
	if err != nil {
		_ = store.RecordError(slug, now, err)
		return KnowledgeReport{Err: fmt.Errorf("read project context: %w", err)}
	}
	pc.Slug = slug
	o.knowledgeCache.putProject(pc, now)
	in := knowledge.RefreshInput{Context: pc, Now: now, AutoApproveTemplate: autoApprove}
	if plan.Command != "" {
		in.DraftedBy = "profile:" + plan.Profile
		in.Draft = func(prompt string) (string, error) { return o.runDraftTurn(ctx, slug, prompt, plan) }
	}
	res, err := store.Refresh(in)
	if err != nil {
		_ = store.RecordError(slug, now, err)
		return KnowledgeReport{Err: err}
	}
	if res.DraftErr != nil {
		slog.Warn("orchestrator: project brief drafting call failed; used the template",
			"project", slug, "profile", plan.Profile, "error", logging.RedactString(res.DraftErr.Error()))
	}
	return KnowledgeReport{
		Outcome: res.Outcome, DraftedBy: res.DraftedBy,
		Stale: len(res.Staleness.Stale) + len(res.Staleness.Removed) + len(res.Staleness.New),
	}
}

// applyKnowledgeRefreshed handles EventKnowledgeRefreshed. Event loop only.
func (o *Orchestrator) applyKnowledgeRefreshed(state *State, rep *KnowledgeReport) {
	if rep == nil {
		return
	}
	k := &state.Knowledge
	if !k.InFlight || rep.Seq != k.Seq {
		slog.Info("orchestrator: stale project brief refresh report ignored", "project", rep.Slug, "seq", rep.Seq, "current", k.Seq)
		return
	}
	k.InFlight, k.InFlightSlug = false, ""
	switch {
	case rep.Unsupported:
		k.Unsupported = true
		o.knowledgeUnsupported.Store(true)
		slog.Info("orchestrator: the tracker cannot read project context; project briefs are off for this session")
	case rep.Err != nil:
		slog.Warn("orchestrator: project brief refresh failed", "project", rep.Slug, "error", logging.RedactString(rep.Err.Error()))
		appendRecentFailure(state, FailureRecord{
			Kind: FailureKindTrackerPoll, Source: "knowledge", Identifier: rep.Slug,
			Message: fmt.Sprintf("project brief refresh failed: %v", rep.Err), OccurredAt: time.Now(),
		}, time.Now())
	default:
		slog.Info("orchestrator: project brief refreshed", "project", rep.Slug, "outcome", rep.Outcome,
			"drafted_by", rep.DraftedBy, "stale_sections", rep.Stale)
	}
}

// knowledgeDraftPlan resolves the brief-drafting profile:
// knowledge.draft_profile, else agent.reviewer_profile; "template", an
// unknown profile or none drafts from the template. Event loop (cfgMu
// fields read under the lock).
func (o *Orchestrator) knowledgeDraftPlan() lessonDraftPlan {
	kc := o.cfg.Knowledge
	plan := lessonDraftPlan{TokenBudget: kc.DraftTokenBudget, TimeoutMs: kc.DraftTimeoutMs}
	if kc.DraftProfile == config.KnowledgeDraftProfileTemplate || o.runner == nil {
		return plan
	}
	o.cfgMu.RLock()
	name := cmp.Or(kc.DraftProfile, o.cfg.Agent.ReviewerProfile)
	profile, ok := o.cfg.Agent.Profiles[name]
	o.cfgMu.RUnlock()
	if name == "" || !ok {
		if name != "" {
			slog.Warn("orchestrator: knowledge draft profile not found; drafting briefs from the template", "profile", name)
		}
		return plan
	}
	target := resolveDispatchTarget(dispatchTargetInput{
		DefaultCommand: o.cfg.Agent.Command, DefaultBackend: o.cfg.Agent.Backend, Profile: &profile,
	})
	if target.RunnerCommand == "" {
		return plan
	}
	plan.Profile, plan.Command = name, target.RunnerCommand
	plan.ModelServerEnv = config.ProfileModelServerEnv(profile, target.Backend, o.cfg.Agent.Command)
	return plan
}
