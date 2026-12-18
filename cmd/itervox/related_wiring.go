package main

import (
	"context"
	"log/slog"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// Related work (docs/design/manager.md §3): the orchestrator builds the
// index off its event loop; cmd/itervox gives it what lives outside the
// orchestrator — the tracked issues when listing them costs no tracker
// request, and the plans (the orchestrator never imports issueplan) — and
// serves the items to the dashboard.

// trackerListsLocally reports whether tr answers list reads from this
// machine: the tracker store (#113) in front of Linear or GitHub, local
// issue files (#85), or the in-memory demo tracker. Checked on the tracker
// withTrackerStore returned, before later wrappers.
func trackerListsLocally(cfg *config.Config, tr tracker.Tracker) bool {
	if _, stored := tr.(interface{ Upstream() tracker.Tracker }); stored {
		return true
	}
	return cfg.Tracker.Kind == "local" || cfg.Tracker.Kind == "memory"
}

// wireRelatedWork gives the related-work index its outside inputs
// (relatedSources). A no-op with related.enabled off.
func wireRelatedWork(orch *orchestrator.Orchestrator, cfg *config.Config, tr tracker.Tracker, listsLocally bool, store *issueplan.Store) {
	if !cfg.Related.Enabled {
		return
	}
	src := relatedSources(cfg, tr, listsLocally, store, orch.TrackerStatesCfg)
	// The answers log (manager.md §4.2): read once here so its in-memory
	// copy, the only thing Answered reads, holds the answers kept so far.
	if l := orch.AnswersLog(); l != nil {
		if _, err := l.Read(); err != nil {
			slog.Warn("related work: the answers log could not be read", "error", logging.RedactString(err.Error()))
		}
		src.Answers = relatedAnswers{log: orch.AnswersLog}
	}
	orch.SetRelatedSources(src)
}

// relatedSources are the index's outside inputs: every tracked issue
// (backlog, active and terminal states) when tr lists from this machine,
// else none (the index covers the issues each poll returns), and the plans
// in store. states reads the cfgMu-guarded tracker states.
func relatedSources(cfg *config.Config, tr tracker.Tracker, listsLocally bool, store *issueplan.Store,
	states func() (active, terminal []string, completion string)) orchestrator.RelatedSources {
	src := orchestrator.RelatedSources{Plans: relatedPlans(store)}
	if !listsLocally {
		slog.Info("related work: the tracker lists issues remotely, so related work covers the issues each poll returns; " +
			"turn on tracker.store to cover every state")
		return src
	}
	src.Issues = func(ctx context.Context) ([]domain.Issue, error) {
		active, terminal, completion := states()
		return tr.FetchIssuesByStates(ctx, deduplicateStates(cfg.Tracker.BacklogStates, active, terminal, completion))
	}
	return src
}

// relatedPlans lists every plan's step titles and files for the index. An
// unreadable plan file is skipped.
func relatedPlans(store *issueplan.Store) func() []related.Plan {
	return func() []related.Plan {
		plans, errs := store.List()
		for _, err := range errs {
			slog.Debug("related work: plan file skipped", "error", logging.RedactString(err.Error()))
		}
		out := make([]related.Plan, 0, len(plans))
		for _, p := range plans {
			rp := related.Plan{Identifier: p.Identifier, UpdatedAt: p.UpdatedAt}
			for _, st := range p.Steps {
				rp.StepTitles = append(rp.StepTitles, st.Title)
				rp.Files = append(rp.Files, st.Files...)
			}
			out = append(out, rp)
		}
		return out
	}
}

// relatedAdapter serves GET /api/v1/issues/{identifier}/related from the
// orchestrator's index (work is Orchestrator.RelatedWork), off the event
// loop.
type relatedAdapter struct {
	work func(ctx context.Context, identifier string) orchestrator.RelatedWorkResult
}

var _ server.RelatedClient = relatedAdapter{}

// Related implements server.RelatedClient: the items a run of the issue
// dispatched now would get, each field as the prompt prints it.
func (a relatedAdapter) Related(ctx context.Context, identifier string) server.RelatedResponse {
	res := a.work(ctx, identifier)
	out := server.RelatedResponse{Enabled: res.Enabled, Ready: res.Ready, Items: make([]server.RelatedItemView, 0, len(res.Items))}
	for _, it := range res.Items {
		c := it.Clean()
		v := server.RelatedItemView{Identifier: c.Identifier, Title: c.Title, State: c.State, URL: c.URL,
			Live: c.Live, Kind: c.Kind, Reason: c.Reason}
		if c.PR != nil {
			v.PRURL, v.PRState = c.PR.URL, c.PR.State
		}
		out.Items = append(out.Items, v)
	}
	return out
}
