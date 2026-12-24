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

// refreshSplitHold is the one writer of the orchestrator's split hold for
// identifier (#388). Under holdMu, held across the decision and the send,
// so no caller's decision can arrive after a newer one, it holds the
// parent when a split of it is running under parent_after_split: hold,
// when a store write that recorded an owed hold write failed during a
// split (holdWriteFailed), when its plan owes a hold write, or when its
// plan cannot be read (fail closed). It reports whether the loop recorded
// the decision (false before Run starts or after it ends; true without an
// orchestrator).
func (s *planService) refreshSplitHold(identifier string) bool {
	if s.orch == nil {
		return true
	}
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	held := s.holdWriteFailed[identifier]
	if s.cfg.Agent.PlanSplit.HoldParent() {
		s.mu.Lock()
		held = held || s.splitting[identifier]
		s.mu.Unlock()
	}
	if !held {
		p, ok, err := s.store.Load(identifier)
		switch {
		case err != nil:
			s.logger.Warn("planner: plan unreadable; its parent stays held", "issue_identifier", identifier, "error", err)
			held = true
		case ok:
			held = issueplan.HoldPending(p)
		}
	}
	if s.holdDecided != nil {
		s.holdDecided(identifier, held)
	}
	return s.orch.SetSplitHold(s.ctx, identifier, held)
}

// setHoldWriteFailed records (or clears) that a store write recording an
// owed hold write for identifier failed, so the parent stays held while
// the plan file cannot say so.
func (s *planService) setHoldWriteFailed(identifier string, failed bool) {
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	if !failed {
		delete(s.holdWriteFailed, identifier)
		return
	}
	if s.holdWriteFailed == nil {
		s.holdWriteFailed = map[string]bool{}
	}
	s.holdWriteFailed[identifier] = true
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
// approval back. Always, labels or not: a task created with "Create and
// plan" waits on it too.
func (s *planService) syncPlanApproval(p issueplan.Plan) {
	if s.orch == nil {
		return
	}
	// The split hold (#388) applies with or without the plan gate.
	s.refreshSplitHold(p.Identifier)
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
