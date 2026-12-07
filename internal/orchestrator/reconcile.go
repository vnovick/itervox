package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
)

// ReconcileStalls checks all running sessions for stall timeout violations.
// If stall_timeout_ms <= 0 and no run has its own (byRun), stall
// detection is disabled and this is a no-op.
// The optional logBuf receives a stall-warning entry before the worker is killed.
//
// cfg.Agent.StallTimeoutMs is read without cfgMu because it is set only once at
// startup — there is no HTTP setter for this field, so there is no concurrent
// writer and no data race. See CLAUDE.md "cfgMu scope" for the full list of
// fields that require locking.
// cfg.Agent.MaxRetryBackoffMs is also read without cfgMu for the same reason:
// no HTTP setter exists for this field.
// CleanupWorker cancels and de-registers a worker by identifier. Provided by
// the orchestrator (`o.cancelAndCleanupWorker`) so reconcile can release the
// cancel func from workerCancels even if the EventWorkerExited send drops
// under load. Tests may pass nil, in which case reconcile falls back to the
// entry's local WorkerCancel and the workerCancels-map cleanup is skipped
// (acceptable in tests because tests don't populate the map).
type CleanupWorker = func(identifier string)

func cancelOrFallback(cleanup CleanupWorker, identifier string, fallback context.CancelFunc) {
	if cleanup != nil {
		cleanup(identifier)
		return
	}
	if fallback != nil {
		fallback()
	}
}

// ReconcileStalls (see the comment above CleanupWorker): its byRun holds
// per-run stall timeouts, keyed like state.Running: a running entry in it
// uses that value (milliseconds; <= 0 skips it) instead of
// agent.stall_timeout_ms, so its profile's own stall_timeout_ms (or the
// longer model-server default) applies even when the agent level turned
// stall detection off. The event loop passes Orchestrator.runStallTimeouts;
// nil uses the agent level for every run.
func ReconcileStalls(state State, cfg *config.Config, byRun map[string]int, now time.Time, events chan OrchestratorEvent, cleanup CleanupWorker, logBuf ...*logbuffer.Buffer) State {
	if cfg.Agent.StallTimeoutMs <= 0 && len(byRun) == 0 {
		return state
	}
	stallFor := func(id string) time.Duration {
		ms, ok := byRun[id]
		if !ok {
			ms = cfg.Agent.StallTimeoutMs
		}
		return time.Duration(ms) * time.Millisecond
	}

	var buf *logbuffer.Buffer
	if len(logBuf) > 0 {
		buf = logBuf[0]
	}

	for id, entry := range state.Running {
		// A finishing run is wrapping up and about to deliver its own exit;
		// killing it now would race that exit (#125).
		if entry.observeFinishing() {
			continue
		}
		// A run waiting for an operator's guardrail approval is silent by
		// design: its agent is blocked in a shim until a human answers. That
		// is not a stall; resolveGuardrailApproval restarts the clock once
		// the answer arrives. agent.turn_timeout_ms still bounds the wait.
		if awaitingGuardrailApproval(state, entry) {
			continue
		}
		stallDur := stallFor(id)
		if stallDur <= 0 {
			continue
		}
		var elapsed time.Duration
		if entry.LastEventAt != nil {
			elapsed = now.Sub(*entry.LastEventAt)
		} else {
			elapsed = now.Sub(entry.StartedAt)
		}
		if elapsed > stallDur {
			slog.Warn("stall detected: killing worker",
				"issue_id", id,
				"issue_identifier", entry.Issue.Identifier,
				"elapsed_ms", elapsed.Milliseconds(),
			)
			// Emit stall warning to per-issue log buffer before killing (#6).
			if buf != nil {
				msg := fmt.Sprintf("worker: ⚠ stall detected — no output for %.0fs, killing worker", elapsed.Seconds())
				buf.Add(entry.Issue.Identifier, makeBufLine("WARN", msg))
			}
			cancelOrFallback(cleanup, entry.Issue.Identifier, entry.WorkerCancel)
			markRunStopped(state, id, entry.RunID) // #127
			delete(state.Running, id)
			delete(state.Claimed, id)
			prevAttempt := 0
			if re, ok := state.RetryAttempts[id]; ok {
				prevAttempt = re.Attempt
			}
			state = ScheduleRetry(state, id, prevAttempt+1, entry.Issue.Identifier, "stall_timeout", now, BackoffMs(prevAttempt+1, cfg.Agent.MaxRetryBackoffMs))
			if entry.Kind == "reviewer" {
				retryAs(state, id, entry.ProfileName) // #127: the retry is the reviewer
			}
			// Include the RunEntry so handleEvent can record stall history.
			// Claim and retry management have already been performed inline above;
			// the event loop will see TerminalStalled and only call recordHistory.
			stalledEntry := RunEntry{
				Issue:          entry.Issue,
				RunID:          entry.RunID,
				StartedAt:      entry.StartedAt,
				TurnCount:      entry.TurnCount,
				TotalTokens:    entry.TotalTokens,
				InputTokens:    entry.InputTokens,
				OutputTokens:   entry.OutputTokens,
				SessionID:      entry.SessionID,
				WorkerHost:     entry.WorkerHost,
				Backend:        entry.Backend,
				ProfileName:    entry.ProfileName,
				TerminalReason: TerminalStalled,
				// #157/#186: the stalled run's history keeps what it ran with.
				RulesHash:    entry.RulesHash,
				RuleIDs:      entry.RuleIDs,
				PromptDigest: entry.PromptDigest,
				PromptParts:  entry.PromptParts,
				Playbook:     entry.Playbook,
				// packs §8: the stalled run keeps the pack it ran.
				Pack:                    entry.Pack,
				PackLockHash:            entry.PackLockHash,
				PackOverridePermissions: entry.PackOverridePermissions,
				Steers:                  entry.Steers,
				SteersDropped:           entry.SteersDropped,
				// The stalled run's history keeps the review it continued.
				ContinuedFromReview: entry.ContinuedFromReview,
				ReviewComments:      entry.ReviewComments,
				// The run's handle carries its gate outcomes (evidence
				// report); recordHistory reads them from it.
				run: entry.run,
			}
			select {
			case events <- OrchestratorEvent{Type: EventWorkerExited, IssueID: id, RunID: entry.RunID, RunEntry: &stalledEntry}:
			case <-time.After(100 * time.Millisecond):
				slog.Warn("orchestrator: event send timed out in reconcile", "issue_id", id)
			}
		}
	}
	return state
}

// runningRunIDs is the reconcile read's work order (#187): every running
// issue's ID mapped to the run it belongs to, captured when the read starts.
// applyTrackerStates later acts only on runs that are still the issue's
// current one, so a run that ended or was replaced while the read was in
// flight is never stopped on a state read taken before it started.
func runningRunIDs(state State) map[string]string {
	if len(state.Running) == 0 {
		return nil
	}
	ids := make(map[string]string, len(state.Running))
	for id, entry := range state.Running {
		runID := ""
		if entry != nil {
			runID = entry.RunID
		}
		ids[id] = runID
	}
	return ids
}

// applyTrackerStates reconciles running workers against refreshed, the
// tracker's current states for the issues in fetched (runningRunIDs at the
// read's start): terminal→cleanup, active→update snapshot, neither→stop no
// cleanup, absent→stop. Runs on the event loop with the state it has when
// the read's result is applied; an issue whose run is no longer the one the
// read was taken for is skipped (#187).
// The optional buf receives per-issue explanatory messages when workers are stopped.
// State.ActiveStates and State.TerminalStates are used for comparison; these are
// snapshotted from cfg under cfgMu at the start of each tick, so no lock is needed here.
func applyTrackerStates(state State, fetched map[string]string, refreshed []domain.Issue, events chan OrchestratorEvent, cleanup CleanupWorker, buf *logbuffer.Buffer) State {
	if len(fetched) == 0 || len(state.Running) == 0 {
		return state
	}
	byID := make(map[string]string, len(refreshed))
	for _, issue := range refreshed {
		byID[issue.ID] = issue.State
	}

	// A kept run's issue state is refreshed, but its LastEventAt is not: a
	// tracker poll is not agent activity, and LastEventAt is the clock
	// ReconcileStalls measures silence against. Stamping it here reset the
	// stall clock on every poll, so a silent agent never stalled.
	for id, runID := range fetched {
		entry := state.Running[id]
		if entry == nil || entry.RunID != runID {
			// The run the read was taken for ended (or was replaced) while
			// the read was in flight; its exit already settled it.
			continue
		}
		// A finishing run settles with its own exit (#125). A worker that
		// moved its issue to a terminal completion_state and finished was
		// otherwise stopped here first, and its own success exit then found
		// no Running entry, so no review was started and the workspace was
		// cleared. Checked after the fetch: the worker marks the run before
		// it moves the issue, so a fetch that sees the move sees the mark.
		if entry.observeFinishing() {
			continue
		}
		refreshedState, found := byID[id]
		if !found {
			slog.Info("reconciliation: issue not found in tracker, stopping worker",
				"issue_id", id, "issue_identifier", entry.Issue.Identifier)
			if buf != nil {
				buf.Add(entry.Issue.Identifier, makeBufLine("WARN", "worker: ⚠ issue no longer found in tracker — worker stopped"))
			}
			cancelOrFallback(cleanup, entry.Issue.Identifier, entry.WorkerCancel)
			markRunStopped(state, id, entry.RunID) // #127
			delete(state.Running, id)
			delete(state.Claimed, id)
			select {
			case events <- OrchestratorEvent{Type: EventWorkerExited, IssueID: id, RunID: entry.RunID}:
			case <-time.After(100 * time.Millisecond):
				slog.Warn("orchestrator: event send timed out in reconcile", "issue_id", id)
			}
			continue
		}

		// Automation-dispatched workers (Kind=="automation") run by design on
		// non-active and terminal-state issues — see CRIT-3 invariant in
		// automation.go and event_loop.go:1031. The isActiveState gate that
		// reconciles regular workers must NOT apply to them: triggers like
		// issue_moved_to_backlog or input_required scheduled on Backlog/Done
		// issues need the worker to keep running until it finishes naturally.
		// Without this guard, ReconcileTrackerStates races automation
		// dispatch and clears state.Running before the worker exits,
		// stranding the AutomationID/TriggerType from history (F-1).
		if entry.Kind == "automation" {
			entry.Issue.State = refreshedState
			continue
		}
		// A run started to continue from an operator review without a
		// tracker move runs outside the active states by design; only a
		// terminal state other than completion_state stops it.
		if entry.NoTrackerMove && inPlaceReviewRunContinues(refreshedState, state) {
			entry.Issue.State = refreshedState
			continue
		}
		// A reviewer runs, by design, on an issue the implementer just moved to
		// tracker.completion_state. That state may itself be terminal ("Done"),
		// so it is checked before the terminal stop below; otherwise every
		// reconcile tick killed the review before it finished.
		if entry.Kind == "reviewer" && isReviewState(refreshedState, state) {
			entry.Issue.State = refreshedState
			continue
		}
		if isTerminalState(refreshedState, state) {
			slog.Info("reconciliation: terminal state, stopping worker",
				"issue_id", id, "issue_identifier", entry.Issue.Identifier, "state", refreshedState)
			if buf != nil {
				buf.Add(entry.Issue.Identifier, makeBufLine("INFO", fmt.Sprintf("worker: issue moved to terminal state %q — worker stopped", refreshedState)))
			}
			cancelOrFallback(cleanup, entry.Issue.Identifier, entry.WorkerCancel)
			markRunStopped(state, id, entry.RunID) // #127
			delete(state.Running, id)
			delete(state.Claimed, id)
			select {
			case events <- OrchestratorEvent{
				Type:    EventWorkerExited,
				IssueID: id,
				RunID:   entry.RunID,
				RunEntry: &RunEntry{
					Issue: entry.Issue,
					RunID: entry.RunID,
					// Kind is carried for the event's own consumers (history,
					// automations). The exit handler identifies the run by
					// its record (#127), which markRunStopped above flags so
					// a stopped run's late success never starts a review.
					Kind:           entry.Kind,
					ProfileName:    entry.ProfileName,
					BranchName:     entry.BranchName,
					TerminalReason: TerminalCanceledByReconciliation,
				},
			}:
			case <-time.After(100 * time.Millisecond):
				slog.Warn("orchestrator: event send timed out in reconcile", "issue_id", id)
			}
		} else if isActiveState(refreshedState, state) {
			entry.Issue.State = refreshedState
		} else {
			slog.Info("reconciliation: non-active state, stopping worker without cleanup",
				"issue_id", id, "issue_identifier", entry.Issue.Identifier, "state", refreshedState)
			if buf != nil {
				buf.Add(entry.Issue.Identifier, makeBufLine("WARN", fmt.Sprintf("worker: ⚠ issue state changed to %q (not in active_states) — worker stopped", refreshedState)))
			}
			cancelOrFallback(cleanup, entry.Issue.Identifier, entry.WorkerCancel)
			markRunStopped(state, id, entry.RunID) // #127
			delete(state.Running, id)
			delete(state.Claimed, id)
			select {
			case events <- OrchestratorEvent{Type: EventWorkerExited, IssueID: id, RunID: entry.RunID}:
			case <-time.After(100 * time.Millisecond):
				slog.Warn("orchestrator: event send timed out in reconcile", "issue_id", id)
			}
		}
	}
	return state
}

// isReviewState reports whether s is tracker.completion_state, where a
// reviewer runs (#79). Any other non-active state (an operator moving the
// issue to backlog or cancelling it) still stops the reviewer.
func isReviewState(s string, state State) bool {
	return state.CompletionState != "" && strings.EqualFold(s, state.CompletionState)
}
