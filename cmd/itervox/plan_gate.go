package main

import (
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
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

// seedPlanGate seeds the orchestrator's plan gate before Run. A no-op
// when no label needs a plan.
func seedPlanGate(orch *orchestrator.Orchestrator, labels []string, store *issueplan.Store) {
	if len(labels) == 0 {
		return
	}
	ids := planApprovalSeed(store)
	orch.SeedPlanApprovals(ids)
	slog.Info("planner: plan gate on", "labels", labels, "approved", len(ids))
}

// holdingSplit reports whether a split of identifier is in progress under
// parent_after_split: hold.
func (s *planService) holdingSplit(identifier string) bool {
	if !s.cfg.Agent.PlanSplit.HoldParent() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.splitting[identifier]
}

// syncSplitHoldAfterSplit settles the split hold when a split of
// identifier ends: released only when its plan owes no hold write. A plan
// that cannot be read leaves the hold as it is (fail closed).
func (s *planService) syncSplitHoldAfterSplit(identifier string) {
	if s.orch == nil {
		return
	}
	p, ok, err := s.store.Load(identifier)
	if err != nil {
		s.logger.Warn("planner: plan unreadable after a split; the parent stays held", "issue_identifier", identifier, "error", err)
		return
	}
	held := ok && issueplan.HoldPending(p)
	s.orch.SetSplitHold(s.ctx, identifier, held)
}

// splitHoldSeed reads the split parents whose plan still owes a hold
// write, for Orchestrator.SeedSplitHolds (#388). An unreadable plan file
// is logged; it holds nothing it cannot name.
func splitHoldSeed(store *issueplan.Store) []string {
	plans, errs := store.List()
	for _, err := range errs {
		slog.Warn("planner: plan file ignored for the split hold", "error", err)
	}
	var ids []string
	for _, p := range plans {
		if issueplan.HoldPending(p) {
			ids = append(ids, p.Identifier)
		}
	}
	return ids
}

// seedSplitHolds seeds the orchestrator's split hold before Run.
func seedSplitHolds(orch *orchestrator.Orchestrator, store *issueplan.Store) {
	if ids := splitHoldSeed(store); len(ids) > 0 {
		orch.SeedSplitHolds(ids)
		slog.Info("planner: split parents held until their sub-issues block them", "parents", ids)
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
	// The split hold (#388) applies with or without the plan gate; a split
	// in progress under hold keeps it until it ends.
	s.orch.SetSplitHold(s.ctx, p.Identifier, issueplan.HoldPending(p) || s.holdingSplit(p.Identifier))
	if len(s.cfg.Agent.PlanRequiredLabels) == 0 {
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
// when it has none yet. Called on the event loop, so it only starts a
// goroutine.
func (s *planService) planRequired(issue domain.Issue) {
	if !s.cfg.Agent.PlanAutoDraft {
		return
	}
	id := issue.Identifier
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
		// A split in progress may be recording this issue as one of its
		// sub-issues: wait for it, then leave a sub-issue alone (its
		// approval reaches the gate with the split, #388).
		s.splitsMu.Lock()
		s.splitsMu.Unlock() //nolint:staticcheck // SA2001: an empty critical section waits for the splits holding it
		if s.isSplitChild(id) {
			return
		}
		if _, exists, err := s.store.Load(id); err != nil || exists {
			// A plan (any status, a failed draft included) is the
			// operator's to act on; an unreadable one too.
			if err != nil {
				s.logger.Warn("planner: plan unreadable; not drafting", "issue_identifier", id, "error", err)
			}
			return
		}
		_, err := s.StartPlan(s.ctx, id, "")
		switch {
		case err == nil:
			s.logger.Info("planner: drafting a plan the plan gate needs", "issue_identifier", id)
		case errors.Is(err, issueplan.ErrDrafting):
		default:
			s.logger.Warn("planner: cannot draft the plan the plan gate needs", "issue_identifier", id, "error", err)
		}
	}()
}
