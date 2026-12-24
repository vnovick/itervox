package orchestrator

import (
	"sort"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// IneligibleBackendLimited is the ineligible reason for an issue the
// dispatch gate refused because its target backend (and every fallback) is
// limited by the backend circuit breaker (CORE-053).
const IneligibleBackendLimited = "backend_limited"

// IneligibleReason returns a short string explaining why an issue cannot be
// dispatched by the normal reconcile loop, or "" if it is eligible. Useful for
// diagnostic logging.
//
// Normal dispatch requires the issue to be in one of the configured active
// states; automation dispatch deliberately targets non-active states too (e.g.
// issue_moved_to_backlog) — callers in that path must use
// ineligibleReasonForAutomation instead.
func IneligibleReason(issue domain.Issue, state State, cfg *config.Config) string {
	if issue.ID == "" || issue.Identifier == "" || issue.Title == "" || issue.State == "" {
		return "missing_fields"
	}
	if !isActiveState(issue.State, state) {
		return "not_active_state"
	}
	// #177: the issue's last run left a state move to apply; starting it
	// again before that lands would redo finished work.
	if _, pending := state.DeferredStateMoves[issue.Identifier]; pending {
		return IneligibleStateMovePending
	}
	// The plan gate: a labelled issue waits for an approved plan. Before
	// the slot gate, so a saturated tick still names it.
	if planRequired(issue, state, cfg) {
		return IneligiblePlanRequired
	}
	return ineligibleReasonShared(issue, state, cfg, false)
}

// IneligibleReasonForAutomation applies the same dispatch guards as
// IneligibleReason EXCEPT the isActiveState gate. This is the correct check
// for EventDispatchAutomation, whose trigger types include issue_moved_to_backlog
// and arbitrary issue_entered_state targets that may be outside ActiveStates.
// isTerminalState is still enforced — a terminal issue should never be the
// target of an automation worker.
//
// This is the canonical automation-dispatch eligibility check. Both the
// automation watcher pre-filter (cmd/itervox/automations.go) and the event
// loop's TOCTOU re-check (event_loop.go) call this so they cannot drift.
// Adding a new dispatch guard? Add it once here.
func IneligibleReasonForAutomation(issue domain.Issue, state State, cfg *config.Config) string {
	if issue.ID == "" || issue.Identifier == "" || issue.Title == "" || issue.State == "" {
		return "missing_fields"
	}
	return ineligibleReasonShared(issue, state, cfg, true)
}

// ineligibleReasonForAutomation is the lowercase alias preserved for any
// internal-package callers that haven't migrated to the exported name yet.
// Deprecated: use IneligibleReasonForAutomation.
func ineligibleReasonForAutomation(issue domain.Issue, state State, cfg *config.Config) string {
	return IneligibleReasonForAutomation(issue, state, cfg)
}

// ineligibleReasonShared holds every guard common to reconcile dispatch and
// automation dispatch. Callers layer their own pre-conditions (active-state or
// not) on top.
func ineligibleReasonShared(issue domain.Issue, state State, cfg *config.Config, allowInputRequired bool) string {
	if isTerminalState(issue.State, state) {
		return "terminal_state"
	}
	if _, paused := state.PausedIdentifiers[issue.Identifier]; paused {
		return "paused"
	}
	// #388: a split parent whose sub-issues do not all block it in the
	// tracker yet (a hold write failed) waits, for automations too.
	if state.SplitHolds[issue.Identifier] {
		return IneligibleSplitHoldPending
	}
	if _, discarding := state.DiscardingIdentifiers[issue.Identifier]; discarding {
		return "discarding"
	}
	if _, inputReq := state.InputRequiredIssues[issue.Identifier]; inputReq && !allowInputRequired {
		return "input_required"
	}
	if _, pendingResume := state.PendingInputResumes[issue.Identifier]; pendingResume {
		return "pending_input_resume"
	}
	if _, running := state.Running[issue.ID]; running {
		return "already_running"
	}
	if _, claimed := state.Claimed[issue.ID]; claimed {
		return "claimed"
	}
	// #187: picked by a poll; its claim read is in flight off the loop.
	if _, pending := state.ClaimChecks[issue.ID]; pending {
		return IneligibleClaimCheckPending
	}
	// #193: the worktree branch is checked out in another worktree. Checked
	// before the slot gate so a saturated tick still names it.
	if _, held := state.BranchInUseHolds[issue.Identifier]; held {
		return IneligibleBranchInUse
	}
	if state.DispatchPaused.Active { // #213: named before no_slots, which it implies
		return IneligibleDispatchPaused
	}
	if AvailableSlots(state) <= 0 {
		return "no_slots"
	}
	if pauseState, paused := pausedByAnyInState(state); paused {
		return "paused_by_state:" + pauseState
	}
	stateKey := strings.ToLower(issue.State)
	if limit, ok := cfg.Agent.MaxConcurrentAgentsByState[stateKey]; ok {
		if countRunningInState(state, issue.State) >= limit {
			return "per_state_limit"
		}
	}
	if blocker, blocked := firstUnresolvedBlocker(issue, state); blocked && !reviewStackAdmits(issue, state) {
		return IneligibleBlockedByPrefix + blockerIdentifier(blocker)
	}
	for _, entry := range state.InferredDeps[issue.Identifier] {
		if entry.Gating {
			return IneligibleInferredBlockedByPrefix + entry.Source
		}
	}
	// CORE-053: the dispatch gate held this issue because its target
	// backend (and every backend_fallback target) is limited. Checked last:
	// it is the most transient reason, and it is recorded only after the
	// resolver chose (backend, host), which this function cannot do.
	if backendHoldActive(state, issue.Identifier) {
		if h := state.BackendLimitedHolds[issue.Identifier]; strings.HasPrefix(h.Key, systemicHoldPrefix) {
			return IneligibleSystemicFault // #390
		}
		return IneligibleBackendLimited
	}
	return ""
}

// IsEligible returns true when an issue passes all dispatch eligibility checks.
func IsEligible(issue domain.Issue, state State, cfg *config.Config) bool {
	return IneligibleReason(issue, state, cfg) == ""
}

// SortForDispatch sorts issues: priority ASC (nil last), then created_at oldest first,
// then identifier lexicographic.
func SortForDispatch(issues []domain.Issue) []domain.Issue {
	out := make([]domain.Issue, len(issues))
	copy(out, issues)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Priority == nil && b.Priority == nil:
			// fall through
		case a.Priority == nil:
			return false
		case b.Priority == nil:
			return true
		case *a.Priority != *b.Priority:
			return *a.Priority < *b.Priority
		}
		switch {
		case a.CreatedAt == nil && b.CreatedAt == nil:
			// fall through
		case a.CreatedAt == nil:
			return false
		case b.CreatedAt == nil:
			return true
		case !a.CreatedAt.Equal(*b.CreatedAt):
			return a.CreatedAt.Before(*b.CreatedAt)
		}
		return a.Identifier < b.Identifier
	})
	return out
}

// AvailableSlots returns how many more agents can be dispatched globally.
// It reads state.MaxConcurrentAgents (snapshotted from cfg at the start of
// each tick under cfgMu) rather than cfg directly, so the event loop can call
// it lock-free throughout a tick.
//
// A draining loop (CORE-057) and a loop with all dispatch paused (#213)
// have no slots: every slot-gated admission path (tick dispatch, retries,
// pending-input resumes, automations, the pending-review replay) holds its
// work.
func AvailableSlots(state State) int {
	if state.Draining || state.DispatchPaused.Active {
		return 0
	}
	// #187: a pick whose claim read is in flight off the loop holds its slot.
	n := state.MaxConcurrentAgents - len(state.Running) - len(state.ClaimChecks)
	if n < 0 {
		return 0
	}
	return n
}

func isActiveState(s string, state State) bool {
	for _, a := range state.ActiveStates {
		if strings.EqualFold(s, a) {
			return true
		}
	}
	return false
}

// isTerminalState applies the shared domain.IsTerminalState contract
// (CORE-111) to the loop's terminal-state list.
func isTerminalState(s string, state State) bool {
	return domain.IsTerminalState(s, state.TerminalStates)
}

func countRunningInState(state State, issueState string) int {
	count := 0
	for _, entry := range state.Running {
		if strings.EqualFold(entry.Issue.State, issueState) {
			count++
		}
	}
	return count
}
