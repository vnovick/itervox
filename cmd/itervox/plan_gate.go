package main

import (
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// The plan gate's daemon side (agent.plan_required_labels): the plan
// service tells the orchestrator which issues have an approved plan, and
// drafts a plan for an issue the gate holds. The orchestrator keeps the set
// as event-loop state (State.PlanApprovals); the plan files are the record.

// planStoreFor is the plan store of the project at workflowPath.
func planStoreFor(workflowPath string) *issueplan.Store {
	return issueplan.NewStore(filepath.Join(filepath.Dir(workflowPath), ".itervox", issueplan.DirName))
}

// planApprovalSeed reads the issues the plan files approve, for
// Orchestrator.SeedPlanApprovals. An unreadable plan approves nothing.
func planApprovalSeed(store *issueplan.Store) []string {
	plans, errs := store.List()
	for _, err := range errs {
		slog.Warn("planner: plan file ignored", "error", err)
	}
	var ids []string
	for _, p := range plans {
		ids = append(ids, issueplan.ApprovedIdentifiers(p)...)
	}
	return ids
}

// seedPlanGate seeds the orchestrator's plan gate before Run: the
// approvals serve labelled issues and the tasks created with "Create and
// plan" alike, so they are seeded whatever agent.plan_required_labels says.
func seedPlanGate(orch *orchestrator.Orchestrator, labels []string, store *issueplan.Store) {
	ids := planApprovalSeed(store)
	orch.SeedPlanApprovals(ids)
	if len(labels) > 0 {
		slog.Info("planner: plan gate on", "labels", labels, "approved", len(ids))
	}
}

// planChecksSource is the orchestrator's plan-checks source
// (Orchestrator.SetPlanChecksSource): the checks of identifier's approved
// plan in store, nil when its plan is not approved (a draft, a split, none)
// or cannot be read. Read here, never from the worktree's plan-checks.json,
// which the agent can delete or edit.
func planChecksSource(store *issueplan.Store) func(identifier string) []string {
	return func(identifier string) []string {
		p, ok, err := store.Load(identifier)
		if err != nil {
			slog.Warn("planner: the approved plan's checks could not be read", "identifier", identifier, "error", err)
			return nil
		}
		if !ok || p.Status != issueplan.StatusApproved {
			return nil
		}
		return p.Checks
	}
}

// syncPlanApproval tells the plan gate what p approves now: the issue
// (and a split's sub-issues), or nothing, which takes the issue's
// approval back.
func (s *planService) syncPlanApproval(p issueplan.Plan) {
	if s.orch == nil {
		return
	}
	if ids := issueplan.ApprovedIdentifiers(p); len(ids) > 0 {
		s.orch.SetPlanApproval(s.ctx, true, ids...)
		return
	}
	s.orch.SetPlanApproval(s.ctx, false, p.Identifier)
}

// planRequired is the orchestrator's plan-required hook: the gate holds
// issue and, unless agent.plan_auto_draft is off, it gets a plan drafted
// when it has none yet. A task created with "Create and plan" asked for
// its plan, so it gets one either way (its draft normally started at
// creation; this covers a draft that could not start then). Called on the
// event loop, so it only starts a goroutine.
func (s *planService) planRequired(issue domain.Issue) {
	id := issue.Identifier
	if !s.cfg.Agent.PlanAutoDraft && (s.orch == nil || !s.orch.TaskWaitsForPlan(id)) {
		return
	}
	// Add under mu, after the closed check, so Close's Wait never races it.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer orchestrator.RecoverGoroutine("planner-auto", id, nil)
		defer s.wg.Done()
		if _, exists, err := s.store.Load(id); err != nil || exists {
			// A plan (any status, a failed draft included) is the
			// operator's to act on; an unreadable one too.
			if err != nil {
				s.logger.Warn("planner: plan unreadable; not drafting", "issue_identifier", id, "error", err)
			}
			return
		}
		_, err := s.StartPlan(s.ctx, id, server.PlanDraftRequest{})
		switch {
		case err == nil:
			s.logger.Info("planner: drafting a plan the plan gate needs", "issue_identifier", id)
		case errors.Is(err, issueplan.ErrDrafting):
		default:
			s.logger.Warn("planner: cannot draft the plan the plan gate needs", "issue_identifier", id, "error", err)
		}
	}()
}
