package orchestrator

import (
	"context"
	"log/slog"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/metrics"
)

// The plan gate (agent.plan_required_labels). An issue carrying one of
// those labels is not dispatched until it has an approved plan
// (internal/issueplan): the tick holds it with IneligiblePlanRequired and,
// once per issue per session, hands it to the plan-required hook, which
// drafts a plan off the loop. State.PlanApprovals is event-loop state: the
// identifiers whose plan is approved or split, and the sub-issues a split
// created. cmd/itervox seeds it from the plan files before Run
// (SeedPlanApprovals) and the plan service updates it through
// SetPlanApproval → EventPlanApproval. It is not persisted: the plan files
// are the record.

// IneligiblePlanRequired is the ineligible reason for an issue that needs
// an approved plan first.
const IneligiblePlanRequired = "plan_required"

// EventPlanApproval is sent by SetPlanApproval.
const EventPlanApproval EventType = "PlanApproval"

// planApprovalUpdate is EventPlanApproval's payload.
type planApprovalUpdate struct {
	identifiers []string
	approved    bool
}

// planRequired reports whether issue is held by the plan gate under cfg:
// a task created with "Create and plan", or an issue with one of
// agent.plan_required_labels, without an approved plan.
func planRequired(issue domain.Issue, state State, cfg *config.Config) bool {
	if state.PlanApprovals[issue.Identifier] {
		return false
	}
	if state.PlanFirstTasks[issue.Identifier] {
		return true
	}
	if cfg == nil || len(cfg.Agent.PlanRequiredLabels) == 0 {
		return false
	}
	for _, l := range issue.Labels {
		for _, want := range cfg.Agent.PlanRequiredLabels {
			if strings.EqualFold(strings.TrimSpace(l), want) {
				return true
			}
		}
	}
	return false
}

// SeedPlanApprovals sets the identifiers with an approved plan before Run
// starts; ignored once it has. cmd/itervox reads them from the plan files.
func (o *Orchestrator) SeedPlanApprovals(identifiers []string) {
	if o.started.Load() {
		return
	}
	o.seedPlanApprovals = append([]string(nil), identifiers...)
}

// seededPlanApprovals turns the seed into the State map. Run start.
func (o *Orchestrator) seededPlanApprovals() map[string]bool {
	if len(o.seedPlanApprovals) == 0 {
		return nil
	}
	m := make(map[string]bool, len(o.seedPlanApprovals))
	for _, id := range o.seedPlanApprovals {
		if id != "" {
			m[id] = true
		}
	}
	o.seedPlanApprovals = nil
	return m
}

// SetPlanApproval records that the plans of identifiers are approved (an
// approval or split: the parent and its sub-issues) or no longer are
// (discarded, redrafted, the approval taken back). Safe from any
// goroutine; blocks until the loop takes the event, the loop exits or ctx
// ends, and reports whether the loop took it (false before Run: the seed,
// read from the plan files, covers that time).
func (o *Orchestrator) SetPlanApproval(ctx context.Context, approved bool, identifiers ...string) bool {
	if len(identifiers) == 0 {
		return true
	}
	done := o.loopExitedCh()
	if done == nil {
		return false
	}
	ev := OrchestratorEvent{Type: EventPlanApproval, Identifier: identifiers[0],
		planApproval: &planApprovalUpdate{identifiers: append([]string(nil), identifiers...), approved: approved}}
	select {
	case o.events <- ev:
		return true
	case <-done:
	case <-ctx.Done():
	}
	metrics.EventDropped()
	slog.Warn("orchestrator: plan approval not recorded", "identifier", identifiers[0], "approved", approved)
	return false
}

// applyPlanApproval handles EventPlanApproval. Event loop only.
func applyPlanApproval(state *State, ev OrchestratorEvent) {
	u := ev.planApproval
	if u == nil {
		return
	}
	for _, id := range u.identifiers {
		if id == "" {
			continue
		}
		switch {
		case u.approved:
			if state.PlanApprovals == nil {
				state.PlanApprovals = map[string]bool{}
			}
			state.PlanApprovals[id] = true
			delete(state.PlanDraftsRequested, id)
		case state.PlanApprovals[id]:
			// The gate closes again (a discarded or redrafted plan): the
			// hook is asked again. Taking back an approval that was never
			// recorded (a first draft) changes nothing.
			delete(state.PlanApprovals, id)
			delete(state.PlanDraftsRequested, id)
		}
	}
}

// SetPlanRequiredHook sets the function the loop calls, once per issue per
// session, for an issue the plan gate holds. It must not block: the plan
// service starts the draft on its own goroutine. Set before Run.
func (o *Orchestrator) SetPlanRequiredHook(fn func(domain.Issue)) {
	o.onPlanRequired = fn
}

// notePlanRequiredCandidates hands each candidate the plan gate holds to
// the plan-required hook, the first time a tick sees it. It runs ahead of
// the slot gate, so a plan is drafted while every slot is busy. Event loop
// only.
func (o *Orchestrator) notePlanRequiredCandidates(state *State, issues []domain.Issue) {
	if o.onPlanRequired == nil || (len(o.cfg.Agent.PlanRequiredLabels) == 0 && len(state.PlanFirstTasks) == 0) {
		return
	}
	if state.DispatchPaused.Halt { // #375: noted (and drafted) once the halt ends
		return
	}
	for _, issue := range issues {
		if issue.Identifier == "" || state.PlanDraftsRequested[issue.Identifier] ||
			!isActiveState(issue.State, *state) || !planRequired(issue, *state, o.cfg) {
			continue
		}
		if state.PlanDraftsRequested == nil {
			state.PlanDraftsRequested = map[string]bool{}
		}
		state.PlanDraftsRequested[issue.Identifier] = true
		slog.Info("orchestrator: issue needs an approved plan", "identifier", issue.Identifier)
		o.onPlanRequired(issue)
	}
}
