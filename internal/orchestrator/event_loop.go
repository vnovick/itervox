package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// Run executes the orchestrator event loop until ctx is cancelled.
func (o *Orchestrator) Run(ctx context.Context) error {
	o.started.Store(true) // guard SetHistoryFile / SetHistoryKey against post-Run calls
	o.runCtx.Store(&ctx)
	loopExited := make(chan struct{})
	o.loopExited.Store(&loopExited)
	o.loadHistoryFromDisk()
	state := NewState(o.cfg)
	// CORE-046: the ring survives a WORKFLOW.md reload via cmd/itervox.
	state.RecentFailures = o.seedFailures
	state.PlanApprovals = o.seededPlanApprovals()
	state.PlanFirstTasks = o.seededPlanFirstTasks()
	state.SplitHolds = o.seededSplitHolds() // #388
	o.seedFailures = nil
	// M6-close V3: the acks for that ring come with it.
	state.FailureAcks = o.seedFailureAcks
	o.seedFailureAcks = nil
	pruneFailureAcks(&state)
	// #178: itervox's tmux sessions survive a WORKFLOW.md reload too.
	seedTmuxState(&state, o.seedTmux)
	o.seedTmux = nil
	state = o.loadPausedFromDisk(state)
	state = o.loadPauseReasonsFromDisk(state)
	state = o.loadPauseNotesFromDisk(state) // #375
	state = o.loadAutoSwitchedFromDisk(state)
	state = o.loadBackendHealthFromDisk(state)
	state = o.loadInputRequiredFromDisk(state)
	state = o.loadAutomationQueueFromDisk(state)
	state = o.loadDepsOverridesFromDisk(state)
	state = o.loadPlaybookOverridesFromDisk(state) // #218
	state = o.loadPushLanesFromDisk(state)         // guardrails.lanes
	state = o.loadStackSplitsFromDisk(state)       // guardrails.lanes.split
	state = o.loadPendingReviewsFromDisk(state)
	state = o.loadSpendFromDisk(state)
	state = o.loadPREventsFromDisk(state)           // #173
	state = o.loadPRLanesFromDisk(state)            // #389
	state = o.loadNeedsPersonFromDisk(state)        // #389
	state = o.loadPROutcomesFromDisk(state)         // outcome visibility
	state = o.loadDeferredStateMovesFromDisk(state) // #177
	state = o.loadLabelWatchFromDisk(state)         // #368
	state = o.loadReviewContinuationsFromDisk(state)
	state = o.loadFeedFromDisk(state)          // #213
	state = o.loadDispatchPauseFromDisk(state) // #213
	o.replayPersistedInputRequiredAutomations(ctx, &state, time.Now())
	// CORE-038: ledger writes run on per-ledger workers for the lifetime of
	// the loop; the shutdown flush below lands the final storeSnap's versions.
	o.startPersistence()
	o.startExternalSessionDiscovery(ctx) // #178 step 3
	o.warmMemoryAtStart(ctx)             // hybrid memory search: off-loop embeddings warm-up
	o.startRelatedIndex(ctx)             // related work: the off-loop index (manager.md §3.3)
	tick := time.NewTimer(0)
	defer tick.Stop()

	// CORE-043: the loop is live from here; /ready's startup grace ends.
	o.markLoopIdle()
	var loopErr error
	for {
		// Prioritize cancellation over any pending tick/event/refresh. Without
		// this pre-check, Go's select is non-deterministic when ctx.Done() is
		// ready concurrently with another channel — a trailing event can run
		// AFTER cancel, mutate state (e.g. EventWorkerUpdate clearing
		// PendingInputResumes at line ~791 via progress flags), and storeSnap
		// persist the post-mutation state to disk. That breaks the
		// provide-input durability contract: a user's queued reply must
		// survive a cancel/restart cycle even if their worker was mid-turn.
		if err := ctx.Err(); err != nil {
			loopErr = err
			break
		}
		// M4-close D2: a drain requested before this iteration (for example
		// before the first, immediate tick) closes admission before the
		// select can pick a tick over the queued EventDrain.
		if !state.Draining && o.drainRequested.Load() {
			o.syncDrainRequest(&state)
			o.storeSnap(state)
		}
		select {
		case <-ctx.Done():
			loopErr = ctx.Err()
		case <-tick.C:
			began := o.markLoopBusy()
			ictx, end := o.beginLoopIteration(ctx)
			state = o.startTick(ictx, state)
			end()
			o.storeSnap(state)
			o.noteSlowLoopIteration("tick", began)
			tick.Reset(time.Duration(state.PollIntervalMs) * time.Millisecond)
		case <-o.refresh:
			// Immediate re-poll triggered by the web dashboard refresh button.
			began := o.markLoopBusy()
			ictx, end := o.beginLoopIteration(ctx)
			state = o.startTick(ictx, state)
			end()
			o.storeSnap(state)
			o.noteSlowLoopIteration("refresh", began)
			tick.Reset(time.Duration(state.PollIntervalMs) * time.Millisecond)
		case ev := <-o.events:
			began := o.markLoopBusy()
			// #187: every tracker read this event makes shares one deadline.
			ictx, end := o.beginLoopIteration(ctx)
			o.eventLeftStateUnchanged = false
			state = o.handleEvent(ictx, state, ev)
			end()
			if !o.eventLeftStateUnchanged { // else nothing to store or announce (#210)
				o.storeSnap(state)
			}
			o.noteSlowLoopIteration(string(ev.Type), began)
		}
		// CORE-057: a drain ends once no worker is left running.
		o.observeDrained(state)
		// CORE-043: an iteration (tick or event, including storeSnap) ended.
		o.markLoopIdle()
		if loopErr != nil {
			break
		}
	}
	// CORE-026 / M4-close D1: one bound covers both the exit collection
	// below and the worker join after it.
	grace := o.workerJoinGraceOrDefault()
	deadline := time.Now().Add(grace)
	// M4-close D1: the ctx cancel that ended the loop also cancelled every
	// worker (their contexts derive from ctx), which SIGKILLs the agents.
	// Keep consuming their EventWorkerExited — and nothing else — until no
	// worker is left running or the deadline passes, so a forced stop still
	// records the killed turn (history, retry, pause, partial handoff) and
	// the flush below persists it.
	state = o.collectExitsAfterCancel(ctx, state, deadline)
	// #387: needs-person answer outcomes are the loop's until here, then
	// their posting goroutines' (exactly once; see handOverNeedsPersonOutcome).
	state = o.settleNeedsPersonAnswersAtStop(state, deadline)
	if o.testHookAfterNeedsPersonHandOver != nil {
		o.testHookAfterNeedsPersonHandOver()
	}
	o.storeSnap(state)
	// CORE-038: synchronous shutdown flush, after the loop's final storeSnap
	// and before the worker join / cleanup WaitGroups. Workers only send
	// events (never write ledgers) and no event is processed after the loop
	// exits, so nothing the joins do can produce a newer ledger version. A
	// reload awaits Run's return (cmd/itervox joinRun) before the next
	// generation loads these files, so it reads exactly what this wrote.
	o.stopPersistence()
	close(loopExited)
	// CORE-026: join the agent workers first — they are the long pole (the
	// agent's kill window, post-run tracker writes) — bounded, so a stuck
	// worker cannot hold shutdown or reload. See worker_join.go.
	if still := o.workersWg.Wait(max(time.Until(deadline), minWorkerJoinAfterCollect)); len(still) > 0 {
		slog.Warn("orchestrator: worker join grace expired; returning with workers still running",
			"grace", grace.String(), "identifiers", still)
	}
	o.autoClearWg.Wait()
	o.discardWg.Wait()
	o.commentWg.Wait()
	o.needsPersonPostsWg.Wait() // #387: answer posts (they settle the ledger themselves now)
	o.prRetargetWg.Wait()
	o.memoryWg.Wait()    // #202: memory usage writes
	o.answersWg.Wait()   // answers log appends (recordAnswer)
	o.lessonWg.Wait()    // #203: lesson drafting
	o.knowledgeWg.Wait() // project brief refreshes
	o.relatedWg.Wait()   // the related-work index (manager.md §3.3)
	o.depsRefreshWg.Wait()
	o.trackerReadsWg.Wait() // #187: off-loop polls and claim reads (ctx cancelled)
	o.extSessionsWg.Wait()
	return loopErr
}

// startTick is the poll tick as Run drives it (#187): the on-loop prelude,
// then this tick's tracker poll started off the loop. The poll's result
// arrives as EventTrackerPolled and is applied by applyTrackerPoll. A tick
// that finds the previous poll still running (or the tracker breaker open)
// starts none.
func (o *Orchestrator) startTick(ctx context.Context, state State) State {
	now := time.Now()
	o.applyNeedsPersonOutcomes(&state, now) // #387: a lost nudge loses nothing
	state = o.tickPrelude(ctx, state, now)
	if req := o.planTrackerPoll(&state, now); req != nil {
		o.startTrackerPoll(ctx, &state, req)
	}
	return state
}

// tickPrelude is the part of a tick that needs no tracker list read: the cfg
// snapshot, the watchdogs, the backend breakers, due retries and stall
// detection. Event loop.
func (o *Orchestrator) tickPrelude(ctx context.Context, state State, now time.Time) State {

	// Snapshot runtime-mutable cfg fields into the event-loop State so that
	// AvailableSlots and dispatch helpers read a stable, lock-free copy for
	// the entire tick (no need to hold cfgMu inside the hot dispatch path).
	o.expireDispatchPause(ctx, &state, now) // #213: a pause ends at its until

	o.cfgMu.RLock()
	state.MaxConcurrentAgents = o.cfg.Agent.MaxConcurrentAgents
	state.ActiveStates = append([]string{}, o.cfg.Tracker.ActiveStates...)
	state.TerminalStates = append([]string{}, o.cfg.Tracker.TerminalStates...)
	state.CompletionState = o.cfg.Tracker.CompletionState
	state.StackOnReviewState = stackOnReviewState(o.cfg)
	o.cfgMu.RUnlock()

	// Gap D (Task 6 review): run the dependency-refresh watchdog before the
	// candidate fetch, not just inside reconcileDependencyRefresh further
	// down. onTick returns early below when FetchCandidateIssues errors,
	// which would otherwise skip reconcileDependencyRefresh — and with it the
	// watchdog — for exactly the tracker-outage scenario the watchdog exists
	// to recover from. Safe to also run again inside reconcileDependencyRefresh
	// on the success path below; it is idempotent.
	o.reclaimStuckDependencyRefresh(&state, now)
	// #187: the off-loop poll and claim reads' watchdog.
	o.reclaimStuckTrackerReads(&state, now)

	// 1. Revert expired auto-switch overrides before retries or fresh
	// dispatch can reuse a stale fallback profile/backend.
	o.revertExpiredAutoSwitchesForTick(&state, now)
	// CORE-053/054: half-open expired breakers, free stale probe
	// reservations, then switch backend_fallback overrides back at reset.
	advanced := advanceBackendHealth(&state, now)
	if pruned := o.pruneOrphanBreakers(&state); advanced || pruned { // BH-M3-6
		o.saveBackendHealthToDisk(&state)
	}
	o.revertBackendFallbackSwitches(&state, now)
	o.advanceSystemicFaults(&state, now) // #390

	// 2. Fire any retries whose DueAt has passed.
	state = o.fireRetries(ctx, state, now)
	// 2b. #389: start the PR lane runs whose coalesce window has passed.
	o.pumpPRLanes(ctx, &state, now)

	// 3. Stall detection. Tracker-state reconciliation runs on the poll's
	// result (applyTrackerPoll). Pass the orchestrator's
	// cancelAndCleanupWorker so stall-driven cancels release the
	// workerCancels-map entry even if the EventWorkerExited send drops under
	// load (T-09).
	state = ReconcileStalls(state, o.cfg, o.runStallTimeouts(state), now, o.events, o.cancelAndCleanupWorker, o.logBuf)
	o.maybeScanReverts(&state, now)      // #217: off the loop, paced
	o.maybeRefreshKnowledge(&state, now) // project brief: off the loop, paced
	return state
}

// applyTrackerPoll applies one tracker poll's result with the state the loop
// has now (#187): tracker-state reconciliation of the runs the poll read,
// then — unless the poll shed its list read — the candidate list: outbox
// overlay, dependency graph, auto-resume, reply checks, queued resumes and
// reviews, the automation queue, dispatch and the janitors. claims says where
// dispatch picks' #116 claim reads run. Event loop.
func (o *Orchestrator) applyTrackerPoll(ctx context.Context, state State, res *trackerPollResult, claims claimMode) State {
	now := time.Now()
	if !o.acceptTrackerPoll(&state, res, now) {
		return state
	}
	req := res.Req
	endedDuringPoll := state.TrackerPoll.EndedDuringPoll
	state.TrackerPoll.EndedDuringPoll = nil

	// Reconcile the runs the poll read, skipping any that ended or were
	// replaced while it was in flight (applyTrackerStates).
	if res.RefreshRan {
		if res.RefreshErr != nil {
			slog.Warn("reconciliation: tracker refresh failed, keeping workers", "error", res.RefreshErr)
		} else {
			state = applyTrackerStates(state, req.Running, res.Refreshed, o.events, o.cancelAndCleanupWorker, o.logBuf)
		}
	}

	// 4. Candidates and dispatch.
	//
	// #42-E — write priority. When the tracker budget has fallen into the
	// write reserve, the poll skipped its polling reads so the remaining
	// requests are available for WRITES: state transitions, comments, and the
	// resume-path detail fetch below. Reads and writes drew on one budget, so
	// the polling loops exhausted the hour early and then every operation
	// that would have drained the queue failed — and those loops scale with
	// the number of stuck issues, which is what made it self-sustaining.
	//
	// Skipping the poll is safe: dispatch simply does not advance until the
	// budget resets, whereas continuing to poll guarantees the writes fail.
	if req.Shed {
		logReadShedding(o.tracker)
		// BH-M2-6: no poll this tick — say so, or /ready keeps reporting
		// the last real poll's result for as long as shedding lasts.
		o.publishPollShedding(state)
		// processPendingInputResumes still runs below: its FetchIssueDetail is
		// the read that UNSTICKS the backlog, and starving it is precisely
		// the deadlock #42 documents.
		state = o.processPendingInputResumes(ctx, state, now)
		return state
	}
	if res.FetchErr != nil {
		state = o.recordPollFailure(state, res.FetchErr, now)
		return state
	}
	state = o.recordPollSuccess(state, now)
	o.noteRelatedPoll(res) // related work: this accepted poll's issues, then a build soon
	issues := res.Issues
	observeKnowledgeProjects(&state, issues, now) // project brief
	// #368: the watched issues' tracker states, before the outbox overlay
	// below lays pending moves over them.
	o.observeLabelCandidates(&state, issues, now)

	// outbox Task 3 — reconcile pending write-ahead-outbox entries against
	// this tick's freshly polled issues, then overlay each surviving
	// pending update_state entry's TargetState onto its issue in `issues`.
	// Must run BEFORE ReconcileInferredDeps/CandidateSeen/BuildTickGraph
	// and the dispatch-eligibility loop below, all of which read `issues`:
	// this is what keeps a completed-but-unflushed issue out of the ready
	// set (never re-dispatched) and lets its dependents' blockers resolve
	// optimistically. See outbox_overlay.go for the full rationale
	// (including why reconciliation runs before the overlay) and
	// docs/superpowers/specs/2026-08-06-write-ahead-outbox-design.md's
	// "Overlay"/"Reconciliation" sections. Nil-safe: o.outbox is nil
	// whenever cfg.Tracker.Outbox is false (the kill switch), in which
	// case this returns an empty set and mutates nothing.
	state.OutboxSyncing = o.reconcileAndOverlayOutbox(issues, now)
	pruneStackUnavailable(&state, issues)
	releaseBranchInUseHolds(&state, issues) // #193
	// #182: running issues the scoped poll no longer offers (reassigned
	// away, moved out of the project) finish, but start nothing new.
	o.observeOutOfScope(&state, issues)

	// unified-dependency-graph Task 4 — recompute the inferred-dependency
	// gating layer against this tick's candidate set before the audit/dispatch
	// loop below reads it. Pure function; the sidecar read is a local mtime
	// stat via o.sidecarEdges(), nil-safe when no sidecar path is configured.
	// state.DepsOverrides (Task 6) carries operator dismissals through so
	// overridden targets report Overridden=true / Gating=false here too —
	// this is a superset recompute of the same-tick patch the
	// EventSetDepsOverride handler applies, so the two never disagree once a
	// tick has run.
	state.InferredDeps = ReconcileInferredDeps(o.sidecarEdges(), issues, state.DepsOverrides, o.cfg, state, now)

	// analyzer-autonomy Task 4 fix round — snapshot "what tracker polling saw
	// this tick" right where issues is in hand, alongside InferredDeps/
	// BuildTickGraph. Pure function, no state read; see candidate_seen.go.
	state.CandidateSeen = candidateSeenRows(issues)

	// critical-path-ordering Task 3 — build the tick graph once, right after
	// InferredDeps is reconciled, so both dispatch ordering (below) and Task
	// 4's cycle/attention alerting reuse the same graph value instead of
	// recomputing it. tickGraph itself is not consumed yet outside this tick;
	// Task 4 wires ExtractCycles / attention surfacing off of it here.
	tickGraph := BuildTickGraph(issues, state.InferredDeps, state)

	// critical-path-ordering Task 4 — cycles and attention items are
	// event-loop-owned derived state: recomputed every tick from the graph
	// just built above, never persisted, no events raised. prev = the
	// previous tick's state.DependencyCycles, which is how ExtractCycles
	// carries DetectedAt forward for a repeating member set.
	//
	// wave-2 polish Task 4 — ComputeGraphMetrics and ExtractCycles each ran
	// their own Tarjan SCC pass over the identical tickGraph; they're fused
	// here into one ComputeTickGraphAnalysis call that computes the SCC
	// decomposition once and feeds both consumers from it. See
	// ComputeTickGraphAnalysis's doc comment.
	tickGraphMetrics, cycles := ComputeTickGraphAnalysis(tickGraph, state.DependencyCycles, now)
	state.DependencyCycles = cycles
	state.DependencyAttention = DeriveDependencyAttention(tickGraph, state.DependencyCycles, state, o.cfg, now)

	for i := range issues {
		o.auditFetchedIssueDependenciesAndDispatch(ctx, &state, issues[i], now)
	}
	// Dependency-audit tracker fetches run off-loop. This call selects a batch
	// and returns immediately; results arrive as EventDependencyAuditRefreshed.
	o.reconcileDependencyRefresh(ctx, &state, now)

	// v0.2.0 audit P1-1 — build a lookup table over the candidate fetch so
	// drainAutomationQueue can reuse the snapshots instead of issuing a
	// per-entry tracker fetch. Indexed by both ID and Identifier so queue
	// entries can match either shape (Linear uses ID, GitHub uses Identifier).
	candidateIssues := make(map[string]domain.Issue, len(issues)*2)
	for i := range issues {
		if issues[i].ID != "" {
			candidateIssues[issues[i].ID] = issues[i]
		}
		if issues[i].Identifier != "" {
			candidateIssues[issues[i].Identifier] = issues[i]
		}
	}

	// Build the current active-identifier set for this tick. We compare it
	// against the previous tick's set in the auto-resume guard below, then
	// store it for the next tick.
	currentActive := make(map[string]struct{}, len(issues))
	for i := range issues {
		currentActive[issues[i].Identifier] = struct{}{}
	}

	// Auto-resume any paused issue that the tracker has moved back to an active
	// state (e.g. user manually set it back to "Todo"). A tracker-side state
	// change is treated as an implicit resume — clear the daemon-side pause so
	// the issue can be dispatched on this tick without requiring a manual resume
	// from the TUI.
	//
	// Guard: only auto-resume if the issue was NOT active on the previous tick.
	// If the issue was already active last tick it was active when the user
	// paused it (e.g. GitHub "todo" label stays throughout an agent run).
	// In that case we must not auto-resume — we wait until the issue leaves
	// active_states and then comes back.
	for i := range issues {
		issue := &issues[i]
		if _, paused := state.PausedIdentifiers[issue.Identifier]; paused {
			if _, wasActive := state.PrevActiveIdentifiers[issue.Identifier]; wasActive {
				// Was already active last tick — user paused it while it was
				// in active_states. Don't auto-resume.
				continue
			}
			delete(state.PausedIdentifiers, issue.Identifier)
			clearPauseReason(&state, issue.Identifier)
			// Keep PausedSessions so that auto-resume from a tracker state change
			// can also reuse the captured session ID. Dispatch will consume it.
			slog.Info("orchestrator: auto-resumed issue re-activated in tracker",
				"identifier", issue.Identifier, "state", issue.State)
			if o.logBuf != nil {
				o.logBuf.Add(issue.Identifier, makeBufLine("INFO",
					fmt.Sprintf("worker: issue moved to %q in tracker — auto-resumed", issue.State)))
			}
		}
	}

	// gaps_11 G-2 — capture the prior tick's poll set BEFORE overwriting it.
	// pruneAbsentTrackerIssues (below) needs the genuinely-previous set for
	// its two-tick grace window; reading state.PrevActiveIdentifiers after
	// this assignment would compare the current set against itself.
	prevActive := state.PrevActiveIdentifiers
	state.PrevActiveIdentifiers = currentActive

	// Apply the poll's tracker comment reads for input-required issues.
	// If a user replied via Linear/GitHub, auto-resume the agent. The reply
	// check is a polling read (a shed poll skips it); processPendingInputResumes
	// is not — its fetch is the one that lets a queued resume proceed — so it
	// runs regardless of the reserve.
	state = o.applyReplyChecks(ctx, state, res)
	state = o.processPendingInputResumes(ctx, state, now)
	// M4-close BH-M4-2: reviews refused by a drain run before new work.
	o.resumePendingReviews(ctx, &state, now)
	// An operator review continued without a tracker move starts its run
	// here, under the same gates, before new work.
	o.resumeReviewContinuations(ctx, &state)
	// #177: moves deferred for a worker that has exited (or loaded after a
	// restart) are applied before new work.
	o.applyPendingDeferredStateMoves(&state, now)
	// #368: watched issues this poll did not offer, then the owed label
	// edits; both off the loop.
	o.maybeReadLabelWatch(&state, issues, now)
	o.applyOwedLabelTransitions(&state, now)
	o.drainAutomationQueueWithCandidates(ctx, &state, now, candidateIssues)

	slots := AvailableSlots(state)
	slog.Debug("orchestrator: tick",
		"fetched", len(issues),
		"running", len(state.Running),
		"slots", slots,
		"max_concurrent", state.MaxConcurrentAgents,
	)

	dispatched, held := 0, 0
	var picks []domain.Issue
	claimGen := state.TrackerPoll.ClaimGeneration + 1
	// critical-path-ordering Task 3 — dependencies.ordering is read-only
	// config (validated/defaulted at load time in internal/config), so no
	// cfgMu is needed here. "simple" keeps legacy priority/created_at/
	// identifier order; "critical_path" (the default) and
	// "critical_path_strict" both sort by fan-out/chain-length via the tick
	// graph built above, differing only in whether the priority band
	// outranks that graph leverage (critical_path) or is outranked by it
	// (critical_path_strict).
	var sorted []domain.Issue
	switch o.cfg.Dependencies.Ordering {
	case config.DependenciesOrderingSimple:
		sorted = SortForDispatch(issues)
	case config.DependenciesOrderingCriticalPathStrict:
		sorted = SortForDispatchCriticalPathStrict(issues, tickGraphMetrics)
	default:
		// Includes the "critical_path" default. Config validation already
		// normalizes unrecognized values, so this arm is only reachable for
		// critical_path itself or a State assembled outside the loader.
		sorted = SortForDispatchCriticalPath(issues, tickGraphMetrics)
	}
	// The plan gate drafts ahead: every held candidate is noted, whether or
	// not a slot is free.
	o.notePlanRequiredCandidates(&state, sorted)
	for _, issue := range sorted {
		if AvailableSlots(state) <= 0 {
			slog.Debug("orchestrator: no slots available, stopping dispatch",
				"running", len(state.Running),
				"max_concurrent", state.MaxConcurrentAgents,
			)
			break
		}
		// CORE-053: the tick re-evaluates every backend hold through the
		// dispatch gate (the target may have changed: a pin, a reroute, a
		// reset); dispatch records the hold again when it still applies.
		clearBackendHold(&state, issue.Identifier)
		if !IsEligible(issue, state, o.cfg) {
			reason := IneligibleReason(issue, state, o.cfg)
			slog.Info("orchestrator: issue not eligible, skipping",
				"identifier", issue.Identifier,
				"state", issue.State,
				"reason", reason,
			)
			continue
		}
		// #187: the poll's list may predate a state move the issue's run
		// made before it ended; the next poll decides on a fresh list.
		if _, ended := endedDuringPoll[issue.ID]; ended {
			slog.Info("orchestrator: issue's run ended while the poll was in flight; not dispatching from its list",
				"identifier", issue.Identifier)
			continue
		}
		// #251: a New task with this title is still being created; its
		// instructions are recorded before any run of it starts.
		if o.taskCreationPending(issue.Title) {
			slog.Info("orchestrator: a task with this title is being created; dispatching it on a later tick",
				"identifier", issue.Identifier)
			continue
		}
		// #116 claim check: the list may come from the local store, so read
		// the issue from the tracker before starting it. The same read
		// serves the input-required recovery. Off the loop (#187), the pick
		// holds its slot until the read comes back.
		if claims == claimsOffLoop {
			reserveClaimCheck(&state, issue, claimGen, now)
			picks = append(picks, issue)
			continue
		}
		rctx, cancel := loopReadCtx(ctx)
		detailed, err := o.tracker.FetchIssueDetail(rctx, issue.ID)
		cancel()
		if d, h := o.admitClaimRead(ctx, &state, issue, detailed, err, now); d {
			dispatched++
		} else if h {
			held++
		}
	}
	o.startClaimChecks(ctx, &state, picks, claimGen)
	o.forgetLoggedHolds(state)
	if dispatched > 0 || len(issues) > 0 {
		slog.Info("orchestrator: dispatch complete",
			"fetched", len(issues),
			"dispatched", dispatched,
			"held", held,
			"running", len(state.Running),
			"slots_remaining", AvailableSlots(state),
		)
	}

	// Record which constraint was binding on this tick. Must run AFTER the
	// dispatch loop so issues started above count as running rather than as
	// waiting on capacity. Pure function; the only mutation is this
	// assignment, on the event-loop goroutine.
	if !state.Draining && !state.DispatchPaused.Active { // CORE-057 / #213: neither is slot- nor dependency-bound
		state.DispatchPressure = observeDispatchPressure(state.DispatchPressure, state, issues, o.cfg)
	}
	// Gap §1.1 + §1.2 — opportunistic janitor for the rate-limit
	// switch-history + cooldown maps. Cheap: one pass per tick over
	// typically <100 entries, and short-circuits when the cap is 0.
	if o.pruneRateLimitedMaps(&state, now) > 0 {
		o.saveAutoSwitchedToDisk(&state)
	}

	// v0.2.0 audit P0-1 + P0-2 — bound long-lived runtime maps so a daemon
	// observing 10k+ issues over months does not pay snapshot/SSE bandwidth
	// for every issue it has ever seen. `currentActive` is already built
	// above as the live candidate set; the dependency-audit janitor uses
	// terminal-state + queue/Running membership instead.
	statusRemoved, prevRemoved := pruneIssueStatusHistory(&state, currentActive, now, issueStatusHistoryRetention)
	auditRemoved := pruneTerminalDependencyAudit(&state)

	// Sweep ledgers for identifiers whose last-observed
	// tracker state is terminal (agent moved issue to "Done" via direct API),
	// and also sweep ledgers for identifiers absent from
	// the tracker entirely (deleted / hard-trashed / archived issues).
	// Running workers are not cancelled — they complete naturally.
	terminalIdents := buildTerminalIdentifierSet(&state)
	terminalCounts := pruneTerminalRuntimeLedgers(&state, terminalIdents)
	o.prunePushLanes(&state, func(ident string) bool { _, t := terminalIdents[ident]; return !t })   // guardrails.lanes
	o.pruneStackSplits(&state, func(ident string) bool { _, t := terminalIdents[ident]; return !t }) // guardrails.lanes.split
	absentCounts := pruneAbsentTrackerIssues(&state, currentActive, prevActive)
	// CORE-109 — a discard marker whose completion event was lost.
	discardsExpired := expireDiscardMarkers(&state, now)
	// CORE-175 — acks whose failures left the RecentFailures ring.
	pruneFailureAcks(&state)
	// M6-close CORE-091 c — cost baselines of sessions nothing can resume.
	pruneSessionCost(&state)
	untracked := untrackedIdentifierPredicate(terminalIdents, currentActive, prevActive)
	// CORE-034 — review ledgers for untracked issues, never mid-chain.
	reviewRemoved := pruneReviewLedgers(&state, untracked, o.reviewMidChainPredicate(&state))
	// CORE-035 — free the log rings of untracked, idle issues whatever their
	// last outcome (the worker frees only on success).
	logBufsEvicted := o.evictIdleLogBuffers(&state, untracked)
	ledger := LedgerJanitorCounts{
		InputRequired: terminalCounts.InputRequired + absentCounts.InputRequired,
		Retry:         terminalCounts.Retry + absentCounts.Retry,
		Queue:         terminalCounts.Queue + absentCounts.Queue,
		Paused:        terminalCounts.Paused + absentCounts.Paused,
		Profile:       absentCounts.Profile,
		Backend:       absentCounts.Backend,
	}

	if statusRemoved > 0 || prevRemoved > 0 || auditRemoved > 0 ||
		ledger.InputRequired > 0 || ledger.Retry > 0 || ledger.Queue > 0 ||
		ledger.Paused > 0 || ledger.Profile > 0 || ledger.Backend > 0 || reviewRemoved > 0 || logBufsEvicted > 0 ||
		discardsExpired > 0 {
		slog.Debug("orchestrator: janitor pass",
			"status_history_removed", statusRemoved,
			"prev_states_removed", prevRemoved,
			"dependency_audit_removed", auditRemoved,
			"input_required_removed", ledger.InputRequired,
			"retry_removed", ledger.Retry,
			"automation_queue_removed", ledger.Queue,
			"paused_removed", ledger.Paused,
			"profile_removed", ledger.Profile,
			"backend_removed", ledger.Backend,
			"review_entries_removed", reviewRemoved,
			"log_buffers_evicted", logBufsEvicted,
			"discard_markers_expired", discardsExpired,
		)
	}
	return state
}

// buildTerminalIdentifierSet walks PrevIssueStates and returns identifiers
// whose last-observed state is terminal. The terminal predicate matches the
// completion-state path used elsewhere in the orchestrator (case-insensitive
// against CompletionState / FailedState / TerminalStates).
func buildTerminalIdentifierSet(state *State) map[string]struct{} {
	if len(state.PrevIssueStates) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(state.PrevIssueStates))
	for ident, lastState := range state.PrevIssueStates {
		if lastState == "" {
			continue
		}
		if isTerminalState(lastState, *state) {
			out[ident] = struct{}{}
		}
	}
	return out
}

// fireRetries processes all RetryAttempts whose DueAt <= now.
func (o *Orchestrator) fireRetries(ctx context.Context, state State, now time.Time) State {
	// Collect IDs first to avoid non-deterministic behaviour when ScheduleRetry
	// writes back to the same map key during iteration.
	ids := make([]string, 0, len(state.RetryAttempts))
	for id := range state.RetryAttempts {
		ids = append(ids, id)
	}
	for _, issueID := range ids {
		entry, ok := state.RetryAttempts[issueID]
		if !ok {
			continue // removed by an earlier iteration (e.g. CancelRetry)
		}
		// Skip retries for paused issues and release the claim.
		if _, paused := state.PausedIdentifiers[entry.Identifier]; paused {
			state = CancelRetry(state, issueID)
			continue
		}
		// ORCH-2 belt-and-braces: never dispatch a retry over a live worker.
		// The claim/running maps are authoritative; if the issue is already
		// Running (e.g. a late Canceled exit raced with this retry being
		// scheduled), skip without cancelling — the retry should fire later
		// once the running worker actually exits and clears state.Running.
		if _, running := state.Running[issueID]; running {
			continue
		}
		if now.Before(entry.DueAt) {
			continue
		}
		// #182: the issue left the tracker's scope while its run was going
		// (reassigned away, moved out of the project). The by-ID read below
		// is unscoped and would admit it, so release the claim here.
		if _, out := state.OutOfScope[entry.Identifier]; out {
			slog.Info("retry: issue left the tracker scope, releasing claim",
				"issue_id", issueID, "identifier", entry.Identifier)
			state = CancelRetry(state, issueID)
			delete(state.OutOfScope, entry.Identifier)
			continue
		}
		// #177: not before the move the last run deferred has landed (or
		// been dropped); the retry stays due and fires on a later tick.
		if _, pending := state.DeferredStateMoves[entry.Identifier]; pending {
			continue
		}

		// #187: while the tracker breaker is open the retry stays due and
		// spends no read (and no attempt); a later tick fires it. #213: so
		// does a retry while all dispatch is paused.
		if trackerReadsBlocked(state, now) || state.DispatchPaused.Active {
			continue
		}
		rctx, cancel := loopReadCtx(ctx)
		refreshed, err := o.tracker.FetchIssueStatesByIDs(rctx, []string{issueID})
		cancel()
		if err != nil {
			slog.Warn("retry: tracker fetch failed, rescheduling",
				"issue_id", issueID, "error", err)
			state = ScheduleRetry(state, issueID, entry.Attempt+1, entry.Identifier,
				"retry poll failed", now, BackoffMs(entry.Attempt+1, o.cfg.Agent.MaxRetryBackoffMs))
			retryAs(state, issueID, entry.ReviewerProfile)
			continue
		}

		if len(refreshed) == 0 {
			slog.Info("retry: issue no longer active, releasing claim", "issue_id", issueID)
			state = CancelRetry(state, issueID)
			continue
		}
		// #198: the by-ID read is unscoped. An issue that left the tracker
		// filter while its retry waited (a label added that the filter
		// excludes, reassigned, moved) is released, by the same predicate
		// the scoped reads compile.
		if leftTrackerScope(o.tracker, refreshed[0]) {
			slog.Info("retry: issue no longer matches the tracker filter, releasing claim",
				"issue_id", issueID, "identifier", entry.Identifier)
			state = CancelRetry(state, issueID)
			continue
		}
		// #116: the read above is the claim check's; pending local writes a
		// person's later change superseded are dropped.
		// A reviewer's retry is admitted where a reviewer is (#116): its
		// issue may wait in a non-active completion state.
		eligible := claimActive(&state)
		if entry.ReviewerProfile != "" {
			eligible = o.claimNotTerminal(&state, true)
		}
		issue, verdict := o.claimCheck(ctx, &state, refreshed[0], &refreshed[0], admitRetry, eligible, now)
		if verdict != claimAdmit {
			slog.Info("retry: issue no longer active, releasing claim", "issue_id", issueID)
			state = CancelRetry(state, issueID)
			continue
		}
		o.auditFetchedIssueDependenciesAndDispatch(ctx, &state, issue, now)

		if AvailableSlots(state) <= 0 {
			slog.Debug("retry: no slots, rescheduling", "issue_id", issueID)
			state = ScheduleRetry(state, issueID, entry.Attempt, entry.Identifier,
				"no available orchestrator slots", now, 1000)
			retryAs(state, issueID, entry.ReviewerProfile)
			continue
		}

		delete(state.RetryAttempts, issueID)
		state = o.dispatchRun(ctx, state, issue, entry.Attempt, entry.ReviewerProfile)
		// CORE-053: a retry the backend gate held keeps its attempt and its
		// claim; it is due again when the breaker can admit it.
		if hold, held := state.BackendLimitedHolds[entry.Identifier]; held {
			if _, running := state.Running[issueID]; !running {
				state = ScheduleRetry(state, issueID, entry.Attempt, entry.Identifier,
					"backend limited: "+describeHold(hold), now, holdRetryDelay(state, hold, now))
				retryAs(state, issueID, entry.ReviewerProfile)
			}
		}
	}
	return state
}

// itervoxCommentPrefix is the prefix used by Itervox when posting input-required
// question comments. Used to identify and skip own comments when detecting user replies.
const itervoxCommentPrefix = "🤖 **Agent needs your input**"

func buildInputRequiredComment(entry *InputRequiredEntry, inlineInput bool) string {
	if entry == nil {
		return ""
	}
	footer := "_Reply in the tracker or via the Itervox dashboard to continue._"
	if inlineInput {
		// The dashboard reply box is hidden in inline mode; do not send the
		// human looking for it.
		footer = "_Reply to this comment to continue._"
	}
	return fmt.Sprintf("🤖 **Agent needs your input**\n\n%s\n\n---\n%s", boundInputRequiredContext(entry.Context), footer)
}

// maxInputRequiredCommentBytes bounds the agent text in an input-required
// question comment (CORE-123). The explicit result.InputRequired path passes
// the agent's text through verbatim, and the question is a never-give-up
// outbox entry at the head of the issue's FIFO: a body the tracker rejects as
// too large (GitHub caps a comment at 65,536 characters and answers 422)
// would block the reply and the completion transition behind it. 8 KiB is
// well under every tracker's limit and still twice the 4,000-byte cap the
// sentinel/fallback paths already apply (trimInputRequiredContext).
const maxInputRequiredCommentBytes = 8 * 1024

// boundInputRequiredContext keeps the TAIL of an over-long context — the
// question is normally the last thing the agent wrote — cut forward to a rune
// boundary, behind a note pointing at the dashboard, which shows the full
// text for the session (InputRequiredEntry.Context is not truncated).
func boundInputRequiredContext(text string) string {
	if len(text) <= maxInputRequiredCommentBytes {
		return text
	}
	const note = "_… earlier text truncated; the full text is in the Itervox dashboard._\n\n"
	cut := len(text) - (maxInputRequiredCommentBytes - len(note))
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return note + text[cut:]
}

// postInputRequiredComment delivers one comment of the input-required
// conversation (what: "question" or "reply") under key.
//
// With an outbox-backed sink the call only enqueues to a local file, so it
// runs synchronously HERE, on the event loop. That is deliberate: the event
// loop is the one serialised writer, so the question is always enqueued before
// any reply, and the outbox's per-issue FIFO then delivers them in that order.
// Two goroutines racing to enqueue would hand the FIFO an arbitrary order.
//
// With a direct sink (tracker.outbox: false) the call is network I/O, which
// must never run on the event loop, so it stays a commentWg-tracked goroutine.
// Ordering between question and reply is not guaranteed on that path.
//
// Returns the enqueue error on the outbox path, so the caller can recover
// (CORE-121); the direct path reports its outcome only in the log and returns
// nil.
func (o *Orchestrator) postInputRequiredComment(issueID, identifier, key, body, what string) error {
	if o.sinkEnqueuesLocally() {
		// #115: a person waits on the question (and the agent on the
		// reply), so neither waits for the push interval.
		if err := o.writeSink().CreateKeyedComment(urgentWrite(context.Background()), issueID, identifier, key, body); err != nil {
			return fmt.Errorf("orchestrator: enqueue input-required %s: %w", what, err)
		}
		return nil
	}
	// CORE-008: one-shot tracker write — recovered, nothing to reconcile.
	goSafe(&o.commentWg, "input-required-comment", identifier, func() {
		postCtx, cancel := context.WithTimeout(context.Background(), postRunTimeout)
		defer cancel()
		if err := o.writeSink().CreateKeyedComment(postCtx, issueID, identifier, key, body); err != nil {
			slog.Warn("orchestrator: failed to post input-required comment",
				"identifier", identifier, "what", what, "error", err)
		}
	}, o.withPanicFailure("input-required-comment", identifier, nil))
	return nil
}

// newInputRequiredCommentKey returns a fresh idempotency key, or "" when the
// comment cannot be posted under one — the comment is then posted without a
// key and reply detection falls back to the legacy id/prefix match.
//
// "" is returned when:
//   - the active sink does NOT enqueue locally (the direct sink). A key on
//     the entry is authoritative — findTrackedQuestionComment never falls
//     back once one is recorded. That is only safe when a durable outbox
//     Retry stands behind the post: an outbox entry that fails to deliver is
//     retried until it either lands under its key or is dropped, and either
//     way the entry's key still matches what eventually reaches the tracker
//     (or the entry is explicitly abandoned). The direct sink has no retry —
//     a single failed CreateCommentWithKey attempt would strand the entry
//     with a key the tracker will never carry, and reply detection would
//     wait forever. So on the direct path the question/reply is always
//     posted keyless, exactly as it was before keys existed.
//   - key generation fails.
//   - the tracker cannot key comments at all (no tracker.IdempotentCommenter).
//     A key the tracker will never carry would make reply detection wait
//     forever for a comment that was posted without it.
func (o *Orchestrator) newInputRequiredCommentKey(identifier string) string {
	if !o.sinkEnqueuesLocally() {
		return ""
	}
	if _, ok := o.tracker.(tracker.IdempotentCommenter); !ok {
		return ""
	}
	key, err := outbox.NewCommentKey()
	if err != nil {
		slog.Warn("orchestrator: could not generate input-required comment key",
			"identifier", identifier, "error", err)
		return ""
	}
	return key
}

func buildPendingInputResumeEntry(entry *InputRequiredEntry, userMessage string) *PendingInputResumeEntry {
	if entry == nil {
		return nil
	}
	return &PendingInputResumeEntry{
		IssueID:            entry.IssueID,
		Identifier:         entry.Identifier,
		SessionID:          entry.SessionID,
		Context:            entry.Context,
		UserMessage:        userMessage,
		BranchName:         entry.BranchName,
		Backend:            entry.Backend,
		Command:            entry.Command,
		WorkerHost:         entry.WorkerHost,
		ProfileName:        entry.ProfileName,
		Reviewer:           entry.Reviewer,
		QuestionCommentKey: entry.QuestionCommentKey,
		QuestionCommentID:  entry.QuestionCommentID,
		QuestionAuthorID:   entry.QuestionAuthorID,
		QuestionAuthorName: entry.QuestionAuthorName,
		QueuedAt:           time.Now(),
	}
}

func inputRequiredEntryFromPending(entry *PendingInputResumeEntry) *InputRequiredEntry {
	if entry == nil {
		return nil
	}
	return &InputRequiredEntry{
		IssueID:            entry.IssueID,
		Identifier:         entry.Identifier,
		SessionID:          entry.SessionID,
		Context:            entry.Context,
		BranchName:         entry.BranchName,
		Backend:            entry.Backend,
		Command:            entry.Command,
		WorkerHost:         entry.WorkerHost,
		ProfileName:        entry.ProfileName,
		Reviewer:           entry.Reviewer,
		QuestionCommentKey: entry.QuestionCommentKey,
		QuestionCommentID:  entry.QuestionCommentID,
		QuestionAuthorID:   entry.QuestionAuthorID,
		QuestionAuthorName: entry.QuestionAuthorName,
		QueuedAt:           entry.QueuedAt,
	}
}

func findLatestItervoxQuestionComment(comments []domain.Comment) (int, domain.Comment, bool) {
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.HasPrefix(comments[i].Body, itervoxCommentPrefix) {
			return i, comments[i], true
		}
	}
	return -1, domain.Comment{}, false
}

// findTrackedQuestionComment locates the agent's question among comments.
//
// A QuestionCommentKey is AUTHORITATIVE: the question is the comment whose id
// equals the key (Linear sends the key as the comment id) or whose body
// carries the key's hidden marker (GitHub). If no comment matches, the
// question is still pending in the outbox and the answer is "not found" —
// falling through to the prefix match would select an OLDER question from a
// previous input-required round on the same issue, and the human reply under
// that old question would resume the agent with a stale answer.
//
// Entries without a key (persisted before keys existed, or keyless because key
// generation failed) keep the legacy resolution: recorded comment id, then the
// latest comment with the Itervox question prefix.
func findTrackedQuestionComment(comments []domain.Comment, entry *InputRequiredEntry) (int, domain.Comment, bool) {
	if entry != nil && entry.QuestionCommentKey != "" {
		key := entry.QuestionCommentKey
		for i, comment := range comments {
			if comment.ID == key || tracker.CommentHasKey(comment.Body, key) {
				return i, comment, true
			}
		}
		return -1, domain.Comment{}, false
	}
	if entry != nil && entry.QuestionCommentID != "" {
		for i, comment := range comments {
			if comment.ID == entry.QuestionCommentID {
				return i, comment, true
			}
		}
	}
	return findLatestItervoxQuestionComment(comments)
}

func sameCommentAuthor(a, b domain.Comment) bool {
	if a.AuthorID != "" && b.AuthorID != "" {
		return a.AuthorID == b.AuthorID
	}
	if a.AuthorName != "" && b.AuthorName != "" {
		return strings.EqualFold(a.AuthorName, b.AuthorName)
	}
	return false
}

func findReplyAfterQuestion(comments []domain.Comment, questionIdx int, question domain.Comment) (domain.Comment, bool) {
	for i := questionIdx + 1; i < len(comments); i++ {
		comment := comments[i]
		if strings.HasPrefix(comment.Body, itervoxCommentPrefix) {
			continue
		}
		if tracker.IsManagedComment(comment) {
			// Everything Itervox writes (including the dashboard's own reply,
			// posted through the outbox) carries the managed-comment marker;
			// human comments never do. sameCommentAuthor alone is not enough:
			// it returns false when BOTH comments have empty author fields —
			// which is exactly what a Linear OAuth-application comment looks
			// like (`user: null`) — so without this check Itervox's own reply
			// would be read as the human answer and the agent would
			// self-resume on its own comment.
			continue
		}
		if sameCommentAuthor(comment, question) {
			continue
		}
		return comment, true
	}
	return domain.Comment{}, false
}

// findReplySince returns the earliest human comment created strictly after
// since — the answer to a question that was QUEUED at since but may not have
// reached the tracker yet. Position cannot find such a reply: while the
// question is in the outbox there is no question to be "after", and once it
// lands (trackers order comments by creation time) the early reply sits ABOVE
// it, where findReplyAfterQuestion never looks.
//
// Only comments with a reported CreatedAt qualify. An unknown time is not
// "after": it is ambiguous, and an ambiguous comment waits for the positional
// match rather than resuming the agent on a guess. CreatedAt is the tracker's
// clock and since is ours; the comparison is strict, so skew can only delay a
// genuine early reply until the positional match catches it, never promote
// an older comment (which would need skew wider than the gap between the
// previous round's reply and this question). The same exclusions as
// findReplyAfterQuestion apply (Itervox prefix, managed marker, and the
// question's own author when the question is known — pass a zero Comment
// when it is not, which disables the author check).
func findReplySince(comments []domain.Comment, since time.Time, question domain.Comment) (domain.Comment, bool) {
	if since.IsZero() {
		return domain.Comment{}, false
	}
	for _, comment := range comments {
		if comment.CreatedAt == nil || !comment.CreatedAt.After(since) {
			continue
		}
		if strings.HasPrefix(comment.Body, itervoxCommentPrefix) || tracker.IsManagedComment(comment) {
			continue
		}
		if sameCommentAuthor(comment, question) {
			continue
		}
		return comment, true
	}
	return domain.Comment{}, false
}

// recoverInputRequired fetches the full issue detail (with comments) and checks
// if the latest comment is an unresolved Itervox input-required question.
// If so, returns an InputRequiredEntry reconstructed from the comment,
// preventing a wasteful fresh dispatch. This path is intentionally best-effort:
// session/backend/host continuity comes from the locally persisted
// InputRequiredIssues file, not tracker comment metadata.
//
// dismissed is the question the operator dismissed for this issue (nil when
// none): that same comment is not rehydrated again, so a dismissal sticks
// when the issue returns to an active state; a newer question still is.
func recoverInputRequired(issue domain.Issue, detailed *domain.Issue, dismissed *DismissedInputQuestion) *InputRequiredEntry {
	if detailed == nil || len(detailed.Comments) == 0 {
		return nil
	}
	// Walk comments in reverse to find the last Itervox question.
	lastItervoxIdx, questionComment, ok := findLatestItervoxQuestionComment(detailed.Comments)
	if !ok {
		return nil // no Itervox question comment found
	}
	// Check if there's a non-Itervox comment after it (= user replied).
	if _, replied := findReplyAfterQuestion(detailed.Comments, lastItervoxIdx, questionComment); replied {
		return nil // user already replied — safe to dispatch fresh
	}
	// Extract the question context from the comment body.
	body := questionComment.Body
	questionCtx := strings.TrimPrefix(body, itervoxCommentPrefix)
	questionCtx = strings.TrimSpace(questionCtx)
	// Strip the trailing instruction line.
	if idx := strings.LastIndex(questionCtx, "\n---\n"); idx >= 0 {
		questionCtx = strings.TrimSpace(questionCtx[:idx])
	}
	if dismissed != nil && dismissed.matches(questionComment, questionCtx) {
		slog.Info("orchestrator: unanswered input-required question was dismissed, not rehydrating it",
			"identifier", issue.Identifier, "question_comment_id", questionComment.ID)
		return nil
	}
	// Rehydration path: local input_required.json state was lost (daemon
	// restart + missing file, stale cache, or new installation), but the
	// tracker still carries the Itervox question comment. We can reconstruct
	// identity and context from the tracker, but NOT the agent session ID,
	// backend, command, profile, or worker host — those were only ever in
	// worker-local state. On resume, hasResumeSession will be false, so the
	// worker will take the fresh-dispatch-with-context branch rather than
	// `claude --resume <sid>`. Users should know this has happened because
	// their "resume the exact paused session" expectation is being
	// downgraded to "start fresh with the question + your reply as context".
	slog.Warn("orchestrator: rehydrating input-required entry from tracker — session context lost, resume will start a fresh agent session",
		"identifier", issue.Identifier,
		"question_comment_id", questionComment.ID,
	)
	entry := &InputRequiredEntry{
		IssueID:            issue.ID,
		Identifier:         issue.Identifier,
		Context:            questionCtx,
		BranchName:         branchNameValue(issue.BranchName),
		ProjectSlug:        issue.ProjectSlug,
		QuestionCommentID:  questionComment.ID,
		QuestionAuthorID:   questionComment.AuthorID,
		QuestionAuthorName: questionComment.AuthorName,
		QueuedAt:           rehydratedQueuedAt(questionComment, time.Now()),
	}
	return entry
}

// rehydratedQueuedAt is when a question rehydrated from the tracker started
// waiting: the question comment's own time, so the "Needs you" wait does not
// restart on every daemon restart; now when the tracker gave no usable time.
func rehydratedQueuedAt(c domain.Comment, now time.Time) time.Time {
	if c.CreatedAt == nil || c.CreatedAt.IsZero() || c.CreatedAt.After(now) {
		return now
	}
	return *c.CreatedAt
}

func branchNameValue(branchName *string) string {
	if branchName == nil {
		return ""
	}
	return *branchName
}

// applyReplyChecks applies the poll's tracker comment reads for the
// input-required entries it selected (selectReplyTargets). If a non-Itervox
// comment appeared after the agent's question, treat it as the user's reply
// and resume the agent — same as ProvideInput from the dashboard. An entry
// answered, dismissed or replaced while the read was in flight is skipped:
// the read was taken for the entry it selected, not for its successor (#187).
// Event loop.
func (o *Orchestrator) applyReplyChecks(ctx context.Context, state State, res *trackerPollResult) State {
	if res == nil || res.Req == nil {
		return state
	}
	for _, target := range res.Req.Replies {
		identifier := target.Identifier
		entry := state.InputRequiredIssues[identifier]
		if entry == nil || entry != target.entry {
			continue
		}
		if err := res.ReplyErrs[target.IssueID]; err != nil {
			slog.Warn("orchestrator: tracker-reply check failed",
				"identifier", identifier, "error", err)
			continue
		}
		detailed := res.ReplyDetails[target.IssueID]
		if detailed == nil {
			continue
		}
		o.auditFetchedIssueDependenciesAndDispatch(ctx, &state, *detailed, time.Now())
		questionIdx, questionComment, ok := findTrackedQuestionComment(detailed.Comments, entry)
		var replyComment domain.Comment
		var replied bool
		if ok {
			replyComment, replied = findReplyAfterQuestion(detailed.Comments, questionIdx, questionComment)
		}
		if !replied && entry.QuestionCommentKey != "" {
			// A keyed entry's QueuedAt was stamped by the worker the moment
			// it saw the sentinel, at or just before the question entered
			// the outbox — so a human comment created after that instant was
			// written after the agent asked, and is a reply to THIS question
			// even if the question has not landed yet (or landed below it).
			// Keyless entries (direct sink, legacy files, recoverInputRequired
			// rebuilds) have a QueuedAt that says nothing about delivery, so
			// they keep the positional match only.
			replyComment, replied = findReplySince(detailed.Comments, entry.QueuedAt, questionComment)
		}
		if !ok && !replied {
			// The key is authoritative (see findTrackedQuestionComment): the
			// question is still in the outbox and nothing has been written
			// since it was queued. Debug level because this fires on every
			// tick the question is in flight — normally one flusher tick
			// (~5s), longer while the tracker is rate-limiting.
			if entry.QuestionCommentKey != "" {
				slog.Debug("orchestrator: input-required question not on the tracker yet, waiting",
					"identifier", identifier, "comment_key", entry.QuestionCommentKey)
			}
			continue // no question comment found — wait
		}
		if !replied || strings.TrimSpace(replyComment.Body) == "" {
			continue // no reply yet
		}
		if entry.GuardrailApprovalID != "" { // #204: the reply decides the approval
			o.resolveGuardrailApproval(&state, entry, replyComment.Body, "tracker", trackerActor(replyComment))
			continue
		}
		slog.Info("orchestrator: tracker comment reply detected, queuing pending resume",
			"identifier", identifier, "reply_length", len(replyComment.Body))
		if o.logBuf != nil {
			o.logBuf.Add(identifier, makeBufLine("INFO",
				"worker: user replied via tracker comment — awaiting resumed worker"))
		}
		delete(state.InputRequiredIssues, identifier)
		state.PendingInputResumes[identifier] = buildPendingInputResumeEntry(entry, replyComment.Body)
		o.emitFeed(&state, FeedInputAnswered, identifier, FeedPayload{Via: "tracker", Actor: trackerActor(replyComment)}) // #213
		o.recordAnswer(entry, replyComment.Body, "tracker")
		o.observeInputReply(&state, entry, replyComment.Body) // #203
	}
	return state
}

func (o *Orchestrator) processPendingInputResumes(ctx context.Context, state State, now time.Time) State {
	if len(state.PendingInputResumes) == 0 || AvailableSlots(state) <= 0 {
		return state
	}

	identifiers := make([]string, 0, len(state.PendingInputResumes))
	for identifier := range state.PendingInputResumes {
		identifiers = append(identifiers, identifier)
	}
	slices.Sort(identifiers)

	// Which entries may spend a tracker request this tick, least-recently-
	// attempted first. Computed once, before the loop, so the cheap
	// bookkeeping below stays unbudgeted.
	fetchAllowed := make(map[string]struct{}, trackerReplyCheckPerTickBudget)
	resumeIDs := make([]string, 0, trackerReplyCheckPerTickBudget)
	budget := trackerReplyCheckPerTickBudget
	if trackerReadsBlocked(state, now) {
		// #187: the tracker breaker is open; every resume keeps its reply
		// and waits for the tracker, spending no read.
		budget = 0
	}
	for _, identifier := range selectPendingResumeFetchBatch(state.PendingInputResumes, budget) {
		fetchAllowed[identifier] = struct{}{}
		if e := state.PendingInputResumes[identifier]; e != nil {
			resumeIDs = append(resumeIDs, e.IssueID)
		}
	}
	// One request for the whole budgeted set where the tracker supports it
	// (issue #42: this loop was ~11% of the measured budget). Prefetching
	// exactly the fetchAllowed set — not every pending entry — keeps the
	// budget's meaning intact: entries this tick will not read are not read.
	// #187: this loop's reads block the event loop, so they share the
	// iteration's read deadline.
	rctx, cancelReads := loopReadCtx(ctx)
	defer cancelReads()
	resumePrefetched := tracker.PrefetchDetails(rctx, o.tracker, resumeIDs)

	for _, identifier := range identifiers {
		o.syncDrainRequest(&state)      // M4-close D2
		if AvailableSlots(state) <= 0 { // 0 while draining (CORE-057)
			break
		}
		entry := state.PendingInputResumes[identifier]
		if entry == nil {
			delete(state.PendingInputResumes, identifier)
			continue
		}
		if _, running := state.Running[entry.IssueID]; running {
			continue
		}
		if _, claimed := state.Claimed[entry.IssueID]; claimed {
			continue
		}
		if _, paused := state.PausedIdentifiers[identifier]; paused {
			delete(state.PendingInputResumes, identifier)
			slog.Info("orchestrator: dropping pending input resume for paused issue",
				"identifier", identifier)
			continue
		}
		// #136: an issue at its budget is paused instead of resumed; like
		// any paused issue it then drops the pending resume.
		if o.refuseOverBudget(&state, entry.IssueID, identifier) {
			delete(state.PendingInputResumes, identifier)
			continue
		}
		if _, discarding := state.DiscardingIdentifiers[identifier]; discarding {
			delete(state.PendingInputResumes, identifier)
			slog.Info("orchestrator: dropping pending input resume for discarding issue",
				"identifier", identifier)
			continue
		}

		// Bound the tracker requests this loop can spend per tick. The
		// AvailableSlots check above already caps the SUCCESS path, but a
		// fetch that fails costs a request without consuming a slot — so
		// when the tracker is the thing that is failing, every pending entry
		// was retried every tick. That is the self-sustaining half of issue
		// #42: the resume path needs a successful read to drain the backlog,
		// and its own retries were consuming the budget that read needed.
		//
		// Membership, not a counter: a plain per-tick count still spent the
		// whole budget on the same lexically-first entries every tick, so a
		// permanently unfetchable issue at the head starved everything
		// behind it. The bookkeeping above this point stays unbudgeted — it
		// costs no tracker request.
		if _, mayFetch := fetchAllowed[identifier]; !mayFetch {
			continue
		}
		// CORE-053: the resumed session belongs to entry.Backend on
		// entry.WorkerHost (never rerouted: a session id cannot cross
		// backends). While that breaker is closed to it, keep the reply and
		// spend no tracker request.
		profileName := o.resumeProfileName(state, identifier, entry)
		resumePool := o.profilePool(profileName, entry.Backend)
		resumeKey := BackendHealthKey(entry.Backend, resumePool, entry.WorkerHost)
		if blocked, until := backendKeyBlocked(state, resumeKey, identifier, now); blocked {
			setBackendHold(&state, identifier, BackendHold{Key: resumeKey, Until: until})
			continue
		}
		// Stamp before the fetch so a failing entry still yields its place;
		// otherwise it would monopolise the budget forever.
		entry.LastResumeAttemptAt = now
		detailed := resumePrefetched[entry.IssueID]
		if detailed == nil {
			// Absent from the batch is not proof the issue is gone — confirm
			// authoritatively before acting on it, since the branches below
			// delete state on terminal/non-active.
			var err error
			detailed, err = o.tracker.FetchIssueDetail(rctx, entry.IssueID)
			if err != nil {
				slog.Warn("orchestrator: pending input resume detail fetch failed",
					"identifier", identifier, "error", err)
				continue
			}
		}
		if detailed == nil {
			continue
		}
		// #116 claim check, on the read above: pending local writes a
		// person's later change superseded are dropped before the state
		// checks below decide.
		claimed := o.claimView(&state, domain.Issue{}, *detailed, admitInputResume, now)
		detailed = &claimed
		o.auditFetchedIssueDependenciesAndDispatch(ctx, &state, *detailed, now)
		if isTerminalState(detailed.State, state) {
			delete(state.PendingInputResumes, identifier)
			slog.Info("orchestrator: dropping pending input resume for terminal issue",
				"identifier", identifier, "state", detailed.State)
			continue
		}
		if !isActiveState(detailed.State, state) {
			delete(state.PendingInputResumes, identifier)
			slog.Info("orchestrator: dropping pending input resume for non-active issue",
				"identifier", identifier, "state", detailed.State)
			continue
		}

		resumeIssue := *detailed
		if resumeIssue.BranchName == nil && entry.BranchName != "" {
			branchName := entry.BranchName
			resumeIssue.BranchName = &branchName
		}
		if !admitBackendKey(&state, resumeKey, identifier, now) {
			continue
		}
		clearBackendHold(&state, identifier)
		o.saveBackendHealthToDisk(&state)
		workerCtx, workerCancel := context.WithCancel(ctx)
		state.Claimed[entry.IssueID] = struct{}{}
		state.Running[entry.IssueID] = &RunEntry{
			Issue:              resumeIssue,
			Kind:               reviewerKind(entry.Reviewer),
			AgentSessionID:     entry.SessionID,
			WorkerHost:         entry.WorkerHost,
			Backend:            entry.Backend,
			Pool:               resumePool,
			ProfileName:        profileName,
			PendingInputResume: true,
			BranchName:         branchNameValue(resumeIssue.BranchName),
			StartedAt:          now,
		}
		workerCtx = o.startRun(workerCtx, &state, state.Running[entry.IssueID])
		o.workerCancelsMu.Lock()
		o.workerCancels[identifier] = workerCancel
		o.workerCancelsMu.Unlock()
		resumeTarget := inputRequiredEntryFromPending(entry)
		resumeTarget.ProfileName = profileName
		runnerCommand := o.resumeRunnerCommand(resumeTarget)
		o.workersWg.Add(resumeIssue.Identifier)
		go o.runWorker(workerCtx, resumeIssue, 0, entry.WorkerHost, runnerCommand, entry.Backend, profileName, false, &ResumeContext{
			SessionID:    entry.SessionID,
			UserMessage:  entry.UserMessage,
			InputContext: entry.Context,
		}, nil, nil)
	}
	return state
}

// resumeProfileName is the profile a pending input resume runs. A
// reviewer's resume keeps its own reviewer profile (#127) and never takes
// the issue's override. A worker's resume without an agent session (a
// rehydrated entry, or one whose session was lost) starts a fresh agent,
// so it runs the issue's effective profile (issueProfileForDispatch: the
// operator's override, else an automatic switch), else the run's own. A
// worker's resume that continues a session keeps the run's own profile —
// the session belongs to it — and falls back to the effective profile only
// when the entry recorded none. Event loop.
func (o *Orchestrator) resumeProfileName(state State, identifier string, entry *PendingInputResumeEntry) string {
	if entry.Reviewer {
		return entry.ProfileName
	}
	effective := o.enabledProfileOrEmpty(o.issueProfileForDispatch(state, cmp.Or(entry.Identifier, identifier)))
	if entry.SessionID == "" {
		return cmp.Or(effective, entry.ProfileName)
	}
	return cmp.Or(entry.ProfileName, effective)
}

func (o *Orchestrator) dispatch(ctx context.Context, state State, issue domain.Issue, attempt int) State {
	return o.dispatchRun(ctx, state, issue, attempt, "")
}

// dispatchRun is dispatch for a run that continues a reviewer when
// reviewerProfile is set (#127): a reviewer's retry, a re-dispatch after its
// backend was limited, or the resume of a paused reviewer. The run is a
// reviewer under that profile, not the issue's implementer profile. A paused
// reviewer is recognised from its PausedSessions entry.
func (o *Orchestrator) dispatchRun(ctx context.Context, state State, issue domain.Issue, attempt int, reviewerProfile string) State {
	o.syncDrainRequest(&state) // M4-close D2
	if state.Draining {        // CORE-057: no new worker while draining
		slog.Info("orchestrator: dispatch refused, daemon is draining",
			"issue_identifier", issue.Identifier, "attempt", attempt)
		return state
	}
	if state.DispatchPaused.Active { // #213: held as a retry, due once the pause ends
		slog.Info("orchestrator: dispatch deferred, all dispatch is paused",
			"issue_identifier", issue.Identifier, "attempt", attempt)
		state = ScheduleRetry(state, issue.ID, attempt, issue.Identifier, "dispatch paused", time.Now(), 0)
		retryAs(state, issue.ID, reviewerProfile)
		return state
	}
	if o.refuseOverBudget(&state, issue.ID, issue.Identifier) { // #136
		return state
	}
	workerCtx, workerCancel := context.WithCancel(ctx)

	// Check if this issue has been queued for forced re-analysis (bypasses open-PR guard).
	skipPRCheck := false
	if _, forced := state.ForceReanalyze[issue.Identifier]; forced {
		skipPRCheck = true
		delete(state.ForceReanalyze, issue.Identifier)
		if o.logBuf != nil {
			o.logBuf.Add(issue.Identifier, makeBufLine("INFO", "worker: forced re-analysis requested"))
		}
	}

	// SSH host selection. Empty string = run locally.
	// SSHHosts and DispatchStrategy are now runtime-mutable so they must be
	// read under cfgMu, same as the other runtime-mutable cfg fields below.
	o.cfgMu.RLock()
	hosts := append([]string{}, o.cfg.Agent.SSHHosts...)
	dispatchStrategy := o.cfg.Agent.DispatchStrategy
	agentCommand := o.cfg.Agent.Command
	defaultBackend := o.cfg.Agent.Backend
	o.cfgMu.RUnlock()

	workerHost := o.selectWorkerHost(hosts, dispatchStrategy, state)

	// Resolve the issue's profile (clearing it if not found / disabled), then
	// compute the effective (cmd, runnerCmd, backend) via the shared helper.
	// The same resolver powers reviewer and automation dispatch — see
	// resolveDispatchTarget (CORE-115).
	if paused := state.PausedSessions[issue.Identifier]; reviewerProfile == "" && paused != nil && paused.Reviewer {
		reviewerProfile = paused.ProfileName
	}
	reviewerRun := reviewerProfile != ""
	profileName := reviewerProfile
	if !reviewerRun {
		profileName = o.issueProfileForDispatch(state, issue.Identifier)
	}
	var profilePtr *config.AgentProfile
	if profileName != "" {
		o.cfgMu.RLock()
		profile, ok := o.cfg.Agent.Profiles[profileName]
		o.cfgMu.RUnlock()
		switch {
		case !ok:
			slog.Warn("orchestrator: profile not found, using default",
				"identifier", issue.Identifier, "profile", profileName)
			profileName = "" // worker will not reference a missing profile
		case !config.ProfileEnabled(profile):
			slog.Warn("orchestrator: profile disabled, using default",
				"identifier", issue.Identifier, "profile", profileName)
			profileName = ""
		default:
			profilePtr = &profile
		}
	}
	issueBackend := o.issueBackendForDispatch(state, issue.Identifier)

	// CORE-053/054: the backend circuit breaker gates the resolved target
	// (CORE-115 resolver inside gateDispatch) before anything is claimed.
	// A limited target is rerouted through agent.backend_fallback, or the
	// issue is held with the backend_limited reason. A reviewer run
	// reroutes per run; an implementer reroute is a sticky, cap-counted
	// switch.
	now := time.Now()
	req := gateRequest{
		identifier: issue.Identifier,
		in: dispatchTargetInput{
			DefaultCommand: agentCommand,
			DefaultBackend: defaultBackend,
			Profile:        profilePtr,
			IssueBackend:   issueBackend,
		},
		profileName:  profileName,
		host:         workerHost,
		hosts:        hosts,
		allowReroute: o.operatorPinnedBackend(issue.Identifier) == "",
	}
	if !reviewerRun {
		req.rerouteAllowed = func() bool { return o.allowRateLimitSwitch(&state, issue.ID, now) }
	}
	gate := o.gateDispatch(&state, req, now)
	if gate.held {
		workerCancel()
		o.logDispatchHeld(issue.Identifier, gate.hold)
		return state
	}
	target := gate.target
	workerHost = gate.host
	if gate.rerouted {
		profileName = gate.profileName
		if !reviewerRun {
			o.recordFallbackSwitch(&state, issue, gate, now)
		}
	}
	o.saveBackendHealthToDisk(&state)
	agentCommand, runnerCommand, backend := target.Command, target.RunnerCommand, target.Backend
	o.logRefusedBackend(issue.Identifier, "worker", target)
	if profilePtr != nil {
		slog.Info("orchestrator: using profile",
			"identifier", issue.Identifier, "profile", profileName, "command", agentCommand, "backend", backend)
	}
	if issueBackend != "" {
		slog.Info("orchestrator: using per-issue backend override",
			"identifier", issue.Identifier, "backend", issueBackend)
	}

	if o.DryRun {
		workerCancel()
		slog.Info("orchestrator: [DRY-RUN] would dispatch agent",
			"identifier", issue.Identifier, "issue_id", issue.ID,
			"command", agentCommand, "worker_host", workerHost, "backend", backend)
		state.Claimed[issue.ID] = struct{}{} // claim so it doesn't re-dispatch this tick
		return state
	}

	state.Claimed[issue.ID] = struct{}{}
	state.Running[issue.ID] = &RunEntry{
		Issue:        issue,
		Kind:         reviewerKind(reviewerRun),
		WorkerHost:   workerHost,
		Backend:      backend,
		Pool:         target.Pool,
		ProfileName:  profileName,
		StartedAt:    time.Now(),
		RetryAttempt: &attempt,
		WorkerCancel: workerCancel,
	}
	workerCtx = o.startRun(workerCtx, &state, state.Running[issue.ID])

	// Register the cancel func in the concurrent-safe map so CancelIssue (called
	// from HTTP handler goroutines) can reach it without going through the snapshot,
	// which intentionally omits WorkerCancel to avoid unsafe cross-goroutine sharing.
	o.workerCancelsMu.Lock()
	o.workerCancels[issue.Identifier] = workerCancel
	o.workerCancelsMu.Unlock()

	if o.OnDispatch != nil {
		o.OnDispatch(issue.ID)
	}

	// Note: we intentionally do NOT clear the log buffer here. Every log entry is
	// tagged with a per-run runLogID (set by runWorker), so the client can filter
	// by session ID to isolate each run's logs. Clearing here would destroy the
	// log history of cancelled/terminated runs before users can inspect them.

	// If this issue is being resumed from manual pause and we captured a session
	// ID, pass it through so the agent continues the same session via --resume.
	var resumeCtx *ResumeContext
	if entry, ok := state.PausedSessions[issue.Identifier]; ok && entry != nil {
		// CORE-033: a session id only resumes on the backend that created it.
		// Compare against the backend MultiRunner will actually select for
		// runnerCommand; an empty stored backend (legacy disk entry) or any
		// backend outside {claude, codex} is a mismatch, because MultiRunner
		// silently falls back to its default runner for those.
		resolved := agent.BackendFromCommand(runnerCommand)
		switch {
		case entry.SessionID == "":
			// A paused reviewer is recorded even without a session (#127),
			// so it resumes as the reviewer; it starts a fresh session.
		case resumeBackendMatches(entry.Backend, resolved):
			resumeCtx = &ResumeContext{SessionID: entry.SessionID}
		default:
			slog.Info("orchestrator: paused session belongs to a different backend, starting a fresh session",
				"identifier", issue.Identifier, "stored_backend", entry.Backend, "resolved_backend", resolved)
		}
		// Consume the entry — once dispatched, the session info is no longer
		// needed (the worker now owns the session via its RunEntry).
		delete(state.PausedSessions, issue.Identifier)
	}
	if resumeCtx == nil { // #252: `itervox run --answer/--approve` continues the previous run
		resumeCtx = o.takeOneShotResume(reviewerRun)
	}
	o.workersWg.Add(issue.Identifier)
	switchNotice := o.backendSwitchNotice(&state, issue.Identifier, backend, profileName, nil) // CORE-101
	go o.runWorker(workerCtx, issue, attempt, workerHost, runnerCommand, backend, profileName, skipPRCheck, resumeCtx, nil, switchNotice)
	return state
}

// resumeBackendMatches reports whether a session paused on stored may be
// resumed by the runner for resolved (CORE-033). Only an exact match on a
// backend MultiRunner routes explicitly counts.
func resumeBackendMatches(stored, resolved string) bool {
	return config.IsSupportedBackend(stored) && stored == resolved
}

// issueProfileForDispatch is the issue's effective profile: the operator's
// override, unless an automatic switch recorded after it supersedes it
// (autoSwitchSupersedes), else the automatic switch, else "" (default).
func (o *Orchestrator) issueProfileForDispatch(state State, identifier string) string {
	profileName := state.IssueProfiles[identifier]
	o.issueProfilesMu.RLock()
	if override, ok := o.issueProfiles[identifier]; ok && !autoSwitchSupersedes(state, identifier, o.issueProfileSetAt[identifier]) {
		profileName = override
	}
	o.issueProfilesMu.RUnlock()
	return profileName
}

// issueBackendForDispatch is issueProfileForDispatch for the backend pin.
func (o *Orchestrator) issueBackendForDispatch(state State, identifier string) string {
	backend := state.IssueBackends[identifier]
	o.issueBackendsMu.RLock()
	if override, ok := o.issueBackends[identifier]; ok && !autoSwitchSupersedes(state, identifier, o.issueBackendSetAt[identifier]) {
		backend = override
	}
	o.issueBackendsMu.RUnlock()
	return backend
}

// dispatchReviewerForIssue dispatches a reviewer worker for the given issue
// using the specified profile. The reviewer enters the regular worker queue with
// Kind="reviewer" and gets full retry/pause/resume support.
func (o *Orchestrator) dispatchReviewerForIssue(ctx context.Context, state *State, issue domain.Issue, profileName string, now time.Time) {
	o.dispatchReviewer(ctx, state, issue, nil, profileName, now)
}

// dispatchReviewer is dispatchReviewerForIssue with fresh, the caller's own
// read of the issue by ID in this admission, for the claim check (nil: it
// reads one).
func (o *Orchestrator) dispatchReviewer(ctx context.Context, state *State, issue domain.Issue, fresh *domain.Issue, profileName string, now time.Time) {
	if o.refuseOverBudget(state, issue.ID, issue.Identifier) { // #136
		return
	}
	o.syncDrainRequest(state) // M4-close D2
	if state.Draining {       // CORE-057
		// M4-close BH-M4-2: keep the review, not just a log line. The
		// marker is persisted and resumePendingReviews dispatches it once
		// admission reopens (after the restart); the worktree is kept for it.
		o.recordPendingReview(state, issue, profileName, "", now)
		slog.Warn("orchestrator: reviewer not started, daemon is draining; recorded as a pending review for the restart",
			"issue_identifier", issue.Identifier, "profile", profileName)
		return
	}
	if state.DispatchPaused.Active { // #213: the review waits for the resume
		o.recordPendingReview(state, issue, profileName, IneligibleDispatchPaused, now)
		slog.Info("orchestrator: reviewer deferred, all dispatch is paused; recorded as a pending review",
			"issue_identifier", issue.Identifier, "profile", profileName)
		return
	}
	// Resolve the reviewer profile's command and backend.
	o.cfgMu.RLock()
	profile, ok := o.cfg.Agent.Profiles[profileName]
	defaultCommand := o.cfg.Agent.Command
	defaultBackend := o.cfg.Agent.Backend
	hosts := append([]string{}, o.cfg.Agent.SSHHosts...)
	dispatchStrategy := o.cfg.Agent.DispatchStrategy
	o.cfgMu.RUnlock()

	if !ok {
		slog.Warn("orchestrator: reviewer profile not found, skipping auto-review",
			"issue_identifier", issue.Identifier, "profile", profileName)
		return
	}
	if !config.ProfileEnabled(profile) {
		slog.Warn("orchestrator: reviewer profile disabled, skipping auto-review",
			"issue_identifier", issue.Identifier, "profile", profileName)
		return
	}
	// #116 claim check: a person may have closed or deleted the issue since
	// it was last read. A reviewer is admitted anywhere but a terminal state
	// other than tracker.completion_state.
	claimed, verdict := o.claimCheck(ctx, state, issue, fresh, admitReviewer, o.claimNotTerminal(state, true), now)
	switch verdict {
	case claimUnreachable:
		// Deferred, never dropped: a reviewer retry reads the issue again.
		*state = ScheduleRetry(*state, issue.ID, 0, issue.Identifier,
			"claim check: the tracker could not be read", now, int(claimRetryDelay.Milliseconds()))
		retryAs(*state, issue.ID, profileName) // #127: the retry is this reviewer
		return
	case claimRefuse:
		return
	}
	issue = claimed

	// Same per-issue backend lookup as worker and automation dispatch
	// (operator pin, else auto-switch) and the same resolver (CORE-115).
	issueBackend := o.issueBackendForDispatch(*state, issue.Identifier)
	workerHost := o.selectWorkerHost(hosts, dispatchStrategy, *state)
	// CORE-053/054: gate the reviewer's target. A limited reviewer backend
	// is rerouted through the reviewer's own profile_map entry (per run: no
	// per-issue override, so the implementer's profile is untouched), or the
	// review is held: a reviewer retry is scheduled for when the breaker can
	// admit it, exactly like a failed reviewer turn's retry.
	gate := o.gateDispatch(state, gateRequest{
		identifier: issue.Identifier,
		in: dispatchTargetInput{
			DefaultCommand: defaultCommand,
			DefaultBackend: defaultBackend,
			Profile:        &profile,
			IssueBackend:   issueBackend,
		},
		profileName:  profileName,
		host:         workerHost,
		hosts:        hosts,
		allowReroute: o.operatorPinnedBackend(issue.Identifier) == "",
	}, now)
	if gate.held {
		*state = ScheduleRetry(*state, issue.ID, 0, issue.Identifier,
			"backend limited: "+describeHold(gate.hold), now, holdRetryDelay(*state, gate.hold, now))
		retryAs(*state, issue.ID, profileName) // #127: the retry is this reviewer
		o.logger().Info("orchestrator: reviewer held, backend limited",
			"identifier", issue.Identifier, "profile", profileName, "hold", describeHold(gate.hold))
		return
	}
	o.saveBackendHealthToDisk(state)
	target := gate.target
	workerHost = gate.host
	if gate.rerouted {
		profileName = gate.profileName
	}
	runnerCommand, backend := target.RunnerCommand, target.Backend
	o.logRefusedBackend(issue.Identifier, "reviewer", target)
	if issueBackend != "" {
		slog.Info("orchestrator: using per-issue backend override for reviewer",
			"identifier", issue.Identifier, "backend", issueBackend)
	}

	workerCtx, workerCancel := context.WithCancel(ctx)

	if o.DryRun {
		workerCancel()
		slog.Info("orchestrator: [DRY-RUN] would dispatch reviewer",
			"identifier", issue.Identifier, "profile", profileName, "worker_host", workerHost)
		return
	}

	state.Claimed[issue.ID] = struct{}{}
	attempt := 0
	state.Running[issue.ID] = &RunEntry{
		Issue:        issue,
		Kind:         "reviewer",
		WorkerHost:   workerHost,
		Backend:      backend,
		Pool:         target.Pool,
		ProfileName:  profileName,
		StartedAt:    now,
		RetryAttempt: &attempt,
		WorkerCancel: workerCancel,
	}
	workerCtx = o.startRun(workerCtx, state, state.Running[issue.ID])

	o.workerCancelsMu.Lock()
	o.workerCancels[issue.Identifier] = workerCancel
	o.workerCancelsMu.Unlock()
	o.clearPendingReview(state, issue.Identifier) // M4-close BH-M4-2: the review is running

	// The reviewer's profile is this run's own (RunEntry.ProfileName and the
	// runWorker argument); the issue's profile override is the operator's and
	// is left alone (#127).
	slog.Info("orchestrator: dispatching reviewer",
		"issue_identifier", issue.Identifier, "profile", profileName, "backend", backend, "worker_host", workerHost)

	o.workersWg.Add(issue.Identifier)
	go o.runWorker(workerCtx, issue, attempt, workerHost, runnerCommand, backend, profileName, false, nil, nil, nil)
}

func (o *Orchestrator) selectWorkerHost(hosts []string, dispatchStrategy string, state State) string {
	if len(hosts) == 0 {
		return ""
	}
	if dispatchStrategy == "least-loaded" {
		return selectLeastLoadedHost(hosts, state.Running)
	}
	// Default: round-robin.
	workerHost := hosts[o.sshHostIdx%len(hosts)]
	o.sshHostIdx++
	return workerHost
}

// transitionToWorking moves the issue to the configured working state (e.g. "In Progress").
// Called in the dispatch goroutine after claiming; errors are logged and ignored.
func (o *Orchestrator) transitionToWorking(ctx context.Context, issue domain.Issue) {
	target := o.cfg.Tracker.WorkingState
	if target == "" || strings.EqualFold(issue.State, target) {
		return
	}
	if err := o.tracker.UpdateIssueState(ctx, issue.ID, target); err != nil {
		slog.Warn("orchestrator: state transition failed (ignored)",
			"issue_id", issue.ID, "issue_identifier", issue.Identifier,
			"target_state", target, "error", err)
		return
	}
	slog.Info("orchestrator: issue transitioned",
		"issue_id", issue.ID, "issue_identifier", issue.Identifier,
		"from", issue.State, "to", target)
	o.RecordIssueStatusChange(IssueStatusChange{
		Identifier: issue.Identifier,
		FromState:  issue.State,
		ToState:    target,
		Source:     StatusSourceWorkerLifecycle,
	})
	if o.logBuf != nil {
		o.logBuf.Add(issue.Identifier, makeBufLine("INFO", fmt.Sprintf("worker: → %s", target)))
	}
}

func (o *Orchestrator) handleEvent(ctx context.Context, state State, ev OrchestratorEvent) (ret State) {
	drainAfter := shouldDrainAutomationQueueAfterEvent(ev.Type)
	defer func() {
		if drainAfter {
			o.drainAutomationQueue(ctx, &ret, time.Now())
			// #389: a lane's follow-up run starts as soon as admission
			// frees (its own run's exit among these events).
			o.pumpPRLanes(ctx, &ret, time.Now())
		}
	}()
	if o.expireDispatchPause(ctx, &state, time.Now()) { // #213
		// The pause ended: store and announce this turn's snapshot even when
		// the event itself changed nothing (#210's skip).
		defer func() { o.eventLeftStateUnchanged = false }()
	}
	switch ev.Type {
	case EventWorkerUpdate:
		if entry, ok := state.Running[ev.IssueID]; ok && ev.RunEntry != nil && !entry.isStaleFor(ev.RunID) {
			if entry.Phase == RunDispatched {
				entry.Phase = RunRunning
			}
			// CORE-091: fold the update into the session totals before the
			// entry takes the new counts.
			// #136: and into the issue's spend, which agent.budget caps.
			added := state.Totals.accountRunUpdate(entry, ev.RunEntry)
			state.Spend.record(entry.Issue.Identifier, time.Now(), added)
			o.stopOverBudgetRun(&state, entry)
			if ev.RunEntry.CostUSD != nil {
				c := *ev.RunEntry.CostUSD
				entry.CostUSD = &c
			}
			now := time.Now()
			entry.LastEventAt = &now
			if ev.RunEntry.TurnCount > 0 {
				entry.TurnCount = ev.RunEntry.TurnCount
			}
			if ev.RunEntry.TotalTokens > 0 {
				entry.TotalTokens = ev.RunEntry.TotalTokens
				entry.InputTokens = ev.RunEntry.InputTokens
				entry.OutputTokens = ev.RunEntry.OutputTokens
			}
			if ev.RunEntry.LastMessage != "" {
				entry.LastMessage = ev.RunEntry.LastMessage
			}
			if ev.RunEntry.SessionID != "" {
				entry.SessionID = ev.RunEntry.SessionID
			}
			if ev.RunEntry.AgentSessionID != "" {
				entry.AgentSessionID = ev.RunEntry.AgentSessionID
			}
			if ev.RunEntry.Isolation != "" { // #258
				entry.Isolation = ev.RunEntry.Isolation
			}
			if entry.PendingInputResume && (ev.RunEntry.TurnCount > 0 || ev.RunEntry.TotalTokens > 0 || ev.RunEntry.LastMessage != "") {
				delete(state.PendingInputResumes, entry.Issue.Identifier)
				entry.PendingInputResume = false
			}
			// CORE-053: an advisory api_retry rate_limit/overloaded signal
			// forwarded mid-turn counts against the run's breaker; repeated
			// ones open it (the run itself keeps going).
			if ev.Limit != nil && o.recordBackendThrottle(&state, entry.Backend, entry.Pool, entry.WorkerHost, entry.Issue.Identifier, ev.Limit, now) {
				o.saveBackendHealthToDisk(&state)
				if o.OnStateChange != nil {
					o.OnStateChange()
				}
			}
		}

	case EventForceReanalyze:
		// Runs in the event loop goroutine — safe to mutate state maps directly.
		if _, isPaused := state.PausedIdentifiers[ev.Identifier]; isPaused {
			delete(state.PausedIdentifiers, ev.Identifier)
			clearPauseReason(&state, ev.Identifier)
			// Force-reanalyze starts fresh — drop any captured session so dispatch
			// runs runWorker without --resume.
			delete(state.PausedSessions, ev.Identifier)
			state.ForceReanalyze[ev.Identifier] = struct{}{}
			// Persist immediately so a crash between ticks doesn't re-pause the issue.
			o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
			o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
			slog.Info("orchestrator: issue un-paused for forced re-analysis",
				"identifier", ev.Identifier)
			if o.OnStateChange != nil {
				o.OnStateChange()
			}
		}

	case EventResumeIssue:
		if _, isPaused := state.PausedIdentifiers[ev.Identifier]; isPaused {
			delete(state.PausedIdentifiers, ev.Identifier)
			clearPauseReason(&state, ev.Identifier)
			o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
			o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
			slog.Info("orchestrator: issue resumed", "identifier", ev.Identifier)
			if o.OnStateChange != nil {
				o.OnStateChange()
			}
		}

	case EventTerminatePaused:
		if _, isPaused := state.PausedIdentifiers[ev.Identifier]; isPaused {
			delete(state.PausedIdentifiers, ev.Identifier)
			clearPauseReason(&state, ev.Identifier)
			// Terminate discards the issue entirely; drop any captured session.
			delete(state.PausedSessions, ev.Identifier)
			o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
			o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
			slog.Info("orchestrator: paused issue terminated (claim released)", "identifier", ev.Identifier)
			// Move the issue back to Backlog (or first active state if no backlog
			// is configured) to remove the in-progress label and prevent it from
			// being immediately re-dispatched or left with a stale working label.
			// Skip if we don't have the issue UUID (legacy disk entry).
			if ev.IssueID != "" {
				state = o.asyncDiscardAndTransition(state, ev.IssueID, ev.Identifier)
			}
			if o.OnStateChange != nil {
				o.OnStateChange()
			}
		}

	case EventTerminateRunning:
		// Find the running worker and atomically mark it as user-terminated
		// before cancelling its context. Because this executes in the same
		// event-loop goroutine as EventWorkerExited, it is impossible for the
		// exit event to arrive and be processed between the state.Running check
		// and the userTerminatedIDs write — the TOCTOU window from GO-R5-3 is
		// gone. If the worker already exited naturally and EventWorkerExited was
		// queued before this event, state.Running will no longer contain the
		// entry and we take the no-op path below.
		for _, entry := range state.Running {
			if entry.Issue.Identifier == ev.Identifier && entry.WorkerCancel != nil {
				o.userTerminatedMu.Lock()
				o.userTerminatedIDs[ev.Identifier] = struct{}{}
				o.userTerminatedMu.Unlock()
				entry.WorkerCancel()
				slog.Info("orchestrator: running worker terminated by user",
					"identifier", ev.Identifier)
				return state
			}
		}
		// Worker already exited before this event was processed — natural exit
		// won the race; no flag to set, no cancel needed.
		slog.Debug("orchestrator: EventTerminateRunning — worker already exited",
			"identifier", ev.Identifier)

	case EventCancelRetry:
		// Remove the retry entry and claim, then pause the issue so it won't be
		// automatically re-dispatched until the user explicitly resumes it.
		state = CancelRetry(state, ev.IssueID)
		state.PausedIdentifiers[ev.Identifier] = ev.IssueID
		setPauseReason(&state, ev.Identifier, PauseReasonUserCancelled)
		o.recordStopNote(&state, ev.Identifier, false) // #375
		o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
		o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
		slog.Info("orchestrator: retry-queue issue cancelled and paused", "identifier", ev.Identifier)
		if o.OnStateChange != nil {
			o.OnStateChange()
		}

	case EventProvideInput:
		entry, ok := state.InputRequiredIssues[ev.Identifier]
		if !ok {
			slog.Warn("orchestrator: provide-input for unknown identifier", "identifier", ev.Identifier)
			return state
		}
		if entry.GuardrailApprovalID != "" { // #204
			if ev.FromAgent {
				slog.Warn("guardrails: an agent tried to answer a guardrail approval; ignored",
					"identifier", ev.Identifier)
				return state
			}
			o.resolveGuardrailApproval(&state, entry, ev.Message, cmp.Or(ev.Via, "dashboard"), ev.Actor)
			return state
		}
		delete(state.InputRequiredIssues, ev.Identifier)
		state.PendingInputResumes[ev.Identifier] = buildPendingInputResumeEntry(entry, ev.Message)
		via := cmp.Or(ev.Via, "dashboard") // #230: "slack" for the hub's Slack app
		if ev.FromAgent {
			via = answers.ViaAgent // never a person's: no precedent, no evidence
		}
		actor := ev.Actor
		if ev.FromAgent {
			actor = ""
		}
		o.emitFeed(&state, FeedInputAnswered, ev.Identifier, FeedPayload{Via: via, Actor: actor})
		o.recordAnswer(entry, ev.Message, via)
		slog.Info("orchestrator: user provided input, queued pending resume",
			"identifier", ev.Identifier, "session_id", entry.SessionID)
		if !ev.FromAgent { // #203: an agent's answer is not a human correction
			o.observeInputReply(&state, entry, ev.Message)
		}
		// Post the user's reply so the conversation is visible in the
		// tracker. Enqueued after the question (see postInputRequiredComment).
		// A failed reply enqueue only loses the tracker mirror: the resume
		// is already queued above and the reply's key is never stored.
		if err := o.postInputRequiredComment(entry.IssueID, ev.Identifier,
			o.newInputRequiredCommentKey(ev.Identifier), tracker.MarkManagedComment(ev.Message), "reply"); err != nil {
			slog.Warn("orchestrator: input-required reply not mirrored to the tracker; the agent resumes anyway",
				"identifier", ev.Identifier, "error", err)
		}
		state = o.processPendingInputResumes(ctx, state, time.Now())
		if o.OnStateChange != nil {
			o.OnStateChange()
		}

	case EventInputSuggested:
		o.handleInputSuggested(&state, ev)

	case EventDismissInput:
		entry, ok := state.InputRequiredIssues[ev.Identifier]
		if !ok {
			slog.Warn("orchestrator: dismiss-input for unknown identifier", "identifier", ev.Identifier)
			return state
		}
		if entry.GuardrailApprovalID != "" { // #204: dismissing rejects; the run keeps going
			o.resolveGuardrailApproval(&state, entry, "dismissed", "dismiss", ev.Actor)
			return state
		}
		delete(state.InputRequiredIssues, ev.Identifier)
		recordDismissedInputQuestion(&state, entry, time.Now()) // not rehydrated from this comment again
		state.PausedIdentifiers[ev.Identifier] = entry.IssueID
		setPauseReason(&state, ev.Identifier, PauseReasonUserDismissedInput)
		o.emitFeed(&state, FeedInputAnswered, ev.Identifier, FeedPayload{Via: "dismiss", Outcome: "dismissed", Actor: ev.Actor}) // #213
		o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
		o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
		slog.Info("orchestrator: input-required issue dismissed and paused", "identifier", ev.Identifier)
		if o.OnStateChange != nil {
			o.OnStateChange()
		}

	case EventInputQuestionFallback:
		state = o.handleInputQuestionFallback(state, ev)

	case EventReviewContinue:
		if req := ev.reviewContinue; req != nil {
			err := o.handleReviewContinue(&state, req)
			if req.reply != nil {
				req.reply <- err
			}
		}
		return state

	case EventReviewContinueDelivered:
		if ev.reviewDelivered != nil {
			o.handleReviewDelivered(&state, ev.reviewDelivered)
		}
		return state

	case EventDeferStateMove: // #177
		deferred := o.handleDeferStateMove(&state, ev, time.Now())
		if ev.deferReply != nil {
			ev.deferReply <- deferred
		}

	case EventDeferredStateMoveSettled: // #177
		o.handleDeferredStateMoveSettled(&state, ev, time.Now())

	case EventLabelWatchRead: // #368
		o.handleLabelWatchRead(&state, ev, time.Now())

	case EventLabelTransitionSettled: // #368
		o.handleLabelTransitionSettled(&state, ev, time.Now())

	case EventDismissNeedsPerson: // #389
		applyDismissNeedsPerson(&state, ev, time.Now())

	case EventAnswerNeedsPerson: // #387
		o.applyAnswerNeedsPerson(&state, ev, time.Now())

	case EventNeedsPersonAnswerPosted: // #387: the mailbox is the delivery
		if ev.NeedsPersonKey != "" {
			settleNeedsPersonAnswer(&state, ev.NeedsPersonKey, ev.Message, ev.Error, time.Now())
		}
		o.applyNeedsPersonOutcomes(&state, time.Now())

	case EventAckFailures: // CORE-175
		applyFailureAck(&state, ev.Identifier, ev.AckUpTo)
		if o.OnStateChange != nil {
			o.OnStateChange()
		}

	case EventDiscardComplete:
		// CORE-109: only the completion of the discard that set the current
		// marker releases it. A late completion of an older discard (its
		// marker expired and a new discard started) is ignored; its tracker
		// write outcome is still recorded below.
		if marker, ok := state.DiscardingIdentifiers[ev.Identifier]; ok {
			if marker.Gen == ev.DiscardGen {
				delete(state.DiscardingIdentifiers, ev.Identifier)
			} else {
				slog.Info("orchestrator: stale discard completion ignored",
					"identifier", ev.Identifier, "completion_gen", ev.DiscardGen, "marker_gen", marker.Gen)
			}
		}
		// CORE-044: a failed tracker move reported by the discard goroutine.
		state = recordTrackerWriteFailure(state, TrackerErrorOpUpdateState, ev.Error, time.Now())
		if ev.Error != nil {
			// CORE-046: the same failure in the RecentFailures ring.
			appendRecentFailure(&state, FailureRecord{
				Kind:       FailureKindTrackerWrite,
				Identifier: ev.Identifier,
				Source:     TrackerErrorOpUpdateState,
				Message:    ev.Error.Error(),
			}, time.Now())
		}
		slog.Info("orchestrator: discard complete, issue released", "identifier", ev.Identifier)

	case EventDispatchReviewer:
		// Manual reviewer dispatch via API. Fetch the issue and dispatch.
		if ev.ReviewerProfile == "" {
			slog.Warn("orchestrator: dispatch-reviewer event with empty profile", "identifier", ev.Identifier)
			return state
		}
		// Check if issue is already running.
		for _, entry := range state.Running {
			if entry.Issue.Identifier == ev.Identifier {
				slog.Warn("orchestrator: cannot dispatch reviewer — issue already running", "identifier", ev.Identifier)
				return state
			}
		}
		// Fetch the issue from tracker.
		o.cfgMu.RLock()
		allStates := append(append([]string{}, o.cfg.Tracker.ActiveStates...), o.cfg.Tracker.TerminalStates...)
		if o.cfg.Tracker.CompletionState != "" {
			allStates = append(allStates, o.cfg.Tracker.CompletionState)
		}
		o.cfgMu.RUnlock()
		rctx, cancel := loopReadCtx(ctx) // #187
		issues, err := o.tracker.FetchIssuesByStates(rctx, allStates)
		cancel()
		if err != nil {
			slog.Warn("orchestrator: reviewer fetch failed", "identifier", ev.Identifier, "error", err)
			return state
		}
		for i := range issues {
			o.auditFetchedIssueDependenciesAndDispatch(ctx, &state, issues[i], time.Now())
		}
		var found *domain.Issue
		for i := range issues {
			if issues[i].Identifier == ev.Identifier {
				found = &issues[i]
				break
			}
		}
		if found == nil {
			slog.Warn("orchestrator: reviewer issue not found", "identifier", ev.Identifier)
			return state
		}
		// #135: a manual review is a fresh review by the configured
		// reviewers — the whole chain from its first reviewer, judged on its
		// own verdicts, exactly like an auto-review. Not while a retry (a
		// reviewer's included) is waiting: that run is still the issue's.
		if _, retrying := state.RetryAttempts[found.ID]; retrying {
			slog.Warn("orchestrator: cannot dispatch reviewer — a retry is pending", "identifier", ev.Identifier)
			return state
		}
		o.startReview(ctx, &state, *found, ev.ReviewerProfile, time.Now())

	case EventDispatchAutomation:
		if ev.Issue == nil || ev.Automation == nil {
			return state
		}
		o.dispatchOrQueueAutomation(ctx, &state, *ev.Issue, *ev.Automation, time.Now())

	case EventDispatchCronBatch:
		if ev.CronBatch != nil {
			o.dispatchCronAutomationBatch(ctx, &state, *ev.CronBatch, time.Now())
		}

	case EventIssueStatusChanged:
		if ev.StatusChange != nil {
			appendIssueStatusChange(&state, *ev.StatusChange)
		}

	case EventDependencyAuditRefreshed:
		o.applyDependencyRefreshResult(ctx, &state, ev.DependencyRefresh, time.Now())

	case EventSetDepsOverride:
		state = o.applyDepsOverrideEvent(state, ev)

	case EventPlanApproval:
		applyPlanApproval(&state, ev)
	case EventTaskPlanFirst:
		applyTaskPlanFirst(&state, ev)
	case EventSplitHold: // #388
		applySplitHold(&state, ev)
	case EventSetPlaybookOverride: // #218
		o.applyPlaybookOverrideEvent(&state, ev)

	case EventDrain:
		o.applyDrain(&state)

	case EventFailureRecorded:
		// CORE-046: an off-loop producer's failure (RecordFailure).
		if ev.Failure != nil {
			appendRecentFailure(&state, *ev.Failure, time.Now())
			if ev.Failure.Kind == FailureKindGuardrail { // #213: a shim or hook refused
				o.emitFeed(&state, FeedGuardrailBlocked, ev.Failure.Identifier, FeedPayload{Kind: ev.Failure.Source})
				noteRunContextGuardrail(&state, ev.Failure.Identifier, ev.Failure.Source, time.Now()) // #215
			}
		}

	case EventFeedRecorded: // #213
		o.applyFeedRecorded(&state, ev)

	case EventPolicyFilesChanged: // approval integrity
		o.applyPolicyFilesChanged(&state, ev)

	case EventRunContext: // #215
		o.applyRunContext(&state, ev.runContext)

	case EventSetDispatchPause: // #213
		o.applySetDispatchPause(ctx, &state, ev.dispatchPause, time.Now())

	case EventClearBackendBreaker:
		o.applyClearBackendBreaker(&state, ev.Identifier)

	case EventSessionMessage: // #178
		o.applySessionMessage(&state, ev)

	case EventExternalSessionsDiscovered: // #178 step 3
		// #210: a pass that found what the last one did changes nothing,
		// so it neither re-stores the snapshot nor wakes the dashboards.
		if ev.ExternalScan == nil || !applyDiscoveryScan(&state, *ev.ExternalScan) {
			o.eventLeftStateUnchanged = true
		}

	case EventTmuxSessionReserve, EventTmuxSessionStarted, EventTmuxSessionEnded: // #178 tmux
		applyTmuxSessionEvent(&state, ev.Type, ev.Tmux, time.Now())

	case EventSessionMessageDelivered: // #178
		now := time.Now()
		applySessionDelivery(&state, ev.SessionDelivery, now)
		recordRunSteers(state, ev.RunID, ev.SessionDelivery, now) // #186
		o.observeSteers(&state, ev.RunID, ev.SessionDelivery)     // #203

	case EventMemoryUsed: // #202
		o.applyMemoryUsed(ev)

	case EventLessonDrafted: // #203
		o.applyLessonDrafted(&state, ev)

	case EventKnowledgeRefreshed: // project brief
		o.applyKnowledgeRefreshed(&state, ev.Knowledge)

	case EventKnowledgeRefreshRequested: // project brief
		// Recorded only when a refresh can run: maybeRefreshKnowledge is
		// the only reader that drains Requested.
		if o.knowledgeRefreshable() && !state.Knowledge.Unsupported {
			requestKnowledgeRefresh(&state, ev.Identifier)
		}

	case EventRevertsScanned: // #217
		o.applyRevertsScanned(&state, ev.Reverts)

	case EventPROutcome: // outcome visibility: a PR merged, closed or reopened
		applyPROutcome(&state, ev.PROutcome, time.Now())

	case EventTrackerPolled: // #187
		return o.applyTrackerPoll(ctx, state, ev.TrackerPoll, claimsOffLoop)
	case EventClaimChecked: // #187
		return o.applyClaimBatch(ctx, state, ev.ClaimBatch, time.Now())
	case EventGuardrailApproval: // #204
		o.handleGuardrailApproval(&state, ev)
	case EventGuardrailLane: // guardrails.lanes
		o.handleGuardrailLane(&state, ev, time.Now())
	case EventMergeLaneCheck: // guardrails.lanes
		o.handleMergeLaneCheck(state, ev)
	case EventStackSplit: // guardrails.lanes.split
		o.handleStackSplit(&state, ev, time.Now())
	case EventWorkerExited:
		// #187: a poll in flight may have listed this issue before its run
		// moved it; that list must not dispatch it again.
		noteRunEndedDuringPoll(&state, ev.IssueID)
		// Capture the live entry before deletion so we can record history.
		liveEntry := state.Running[ev.IssueID]
		// #178: whatever this run did not deliver, nothing will.
		settleSessionMessagesOnExit(&state, exitIdentifier(liveEntry, ev), ev.RunID)
		if current, superseded := supersededRun(state, liveEntry, ev); superseded {
			// #125: the exit of a run that is no longer the issue's current
			// one (reconcile or stall detection already stopped it, and the
			// issue was dispatched again). It must not touch the new run,
			// whether that run is still going or has already exited and left
			// a retry behind.
			o.handleStaleExit(ev, current)
			// #389: the heads its worker measured are still itervox's own
			// (and may settle the round its stall exit left open).
			o.notePRLaneExitHeads(&state, ev.RunID, ev.RunEntry, time.Now())
			return state
		}
		// #204: an approval the run was waiting for dies with it.
		o.dropGuardrailApprovals(&state, exitIdentifier(liveEntry, ev))
		if liveEntry != nil {
			liveEntry.Phase = RunExited
		}
		// #127: which run finished, and what it was, comes from the run
		// itself: its live entry, or its record when reconcile or stall
		// detection already deleted the entry.
		finished, finishedKnown := finishedRun(state, liveEntry, ev)
		delete(state.Running, ev.IssueID)
		// #177: a state move deferred for this run is settled by its exit.
		o.settleDeferredMoveOnExit(&state, ev, liveEntry)
		// A review this run took but never wrote goes to the next run.
		releaseReviewContinuation(&state, exitIdentifier(liveEntry, ev), cmpRunID(ev.RunID, liveEntry))

		if ev.RunEntry == nil {
			// Emitted by ReconcileTrackerStates (not-found/non-active path);
			// claim and retry already managed by the reconcile function.
			return state
		}
		noteRunExit(liveEntry, ev.RunEntry) // #201: branch and PR for history
		o.notePolicyChangedOnExit(&state, liveEntry, ev)
		if ev.RunEntry.TerminalReason != TerminalCanceledByReconciliation {
			// Reconcile's own stop event precedes the run's exit; only the
			// run's exit closes its record.
			markRunExited(state, ev.IssueID, ev.RunID)
			// #389: the run's own exit ends a PR lane's run (and may count
			// a round); the head it left is itervox's own.
			o.settlePRLaneExit(&state, finished.PRLane, cmp.Or(finished.ID, ev.RunID), ev.RunEntry, time.Now())
		}
		// #387: the items the run's output left for a person; the issue
		// stays eligible to run.
		o.raiseRunNeedsPerson(&state, ev.RunEntry, cmp.Or(finished.ID, ev.RunID), time.Now())
		// #136: a run's spend is final at its exit. The exit carries the
		// run's final usage, which settles what the progress updates did not
		// (a failed turn sends none; a dropped update loses its counts) —
		// before anything below decides on a retry. accountRunUpdate adds
		// only what the run has not contributed yet, so usage its updates
		// already counted is not counted again. Without the live entry
		// (reconcile or stall detection deleted it) the run's baseline is
		// gone, and settling could double-count: it is skipped.
		if liveEntry != nil {
			settled := state.Totals.accountRunUpdate(liveEntry, ev.RunEntry)
			state.Spend.record(ev.RunEntry.Issue.Identifier, time.Now(), settled)
			if ev.RunEntry.TotalTokens > liveEntry.TotalTokens { // the run's record shows them
				liveEntry.TotalTokens = ev.RunEntry.TotalTokens
				liveEntry.InputTokens = ev.RunEntry.InputTokens
				liveEntry.OutputTokens = ev.RunEntry.OutputTokens
			}
			// Prompt-cache tokens reach the loop only on the exit entry.
			liveEntry.CacheReadTokens = max(liveEntry.CacheReadTokens, ev.RunEntry.CacheReadTokens)
			liveEntry.CacheWriteTokens = max(liveEntry.CacheWriteTokens, ev.RunEntry.CacheWriteTokens)
		}
		budgetStopped := ev.RunID != "" && state.BudgetStops[ev.RunEntry.Issue.Identifier] == ev.RunID
		if budgetStopped {
			delete(state.BudgetStops, ev.RunEntry.Issue.Identifier)
		}
		o.saveSpendToDisk(&state)
		// CORE-045: one count per processed worker exit, by terminal reason.
		metrics.WorkerExit(string(ev.RunEntry.TerminalReason))

		// Remove the cancel func from the concurrent-safe map now that the worker
		// has exited — CancelIssue will no longer find a cancel to invoke. Use
		// the same helper reconcile uses so cleanup is single-source-of-truth
		// (T-09). The cancel func itself was already invoked by the worker's
		// own exit path; calling cancelAndCleanupWorker here is redundant on
		// the cancel side but correct on the map-cleanup side.
		o.cancelAndCleanupWorker(ev.RunEntry.Issue.Identifier)

		now := time.Now()
		// #173: the PR this run created or continued is managed from now on.
		recordPROutcomeOpened(&state, ev.RunEntry, ev.RunID, now) // outcome visibility
		if recordManagedPR(&state, liveEntry, ev.RunEntry, now) { // #213: a PR new to itervox
			o.emitFeed(&state, FeedPROpened, ev.RunEntry.Issue.Identifier, FeedPayload{PRURL: ev.RunEntry.PRURL, RunID: ev.RunID})
		}
		issue := ev.RunEntry.Issue
		attempt := 0
		if ev.RunEntry.RetryAttempt != nil {
			attempt = *ev.RunEntry.RetryAttempt
		}
		// CORE-053: a probe that the backend served closes its breaker.
		if settleBackendProbe(&state, liveEntry, issue.Identifier, ev.RunEntry.TerminalReason) {
			o.saveBackendHealthToDisk(&state)
		}
		o.settleSystemicProbe(&state, issue.Identifier, ev.RunEntry.TerminalReason) // #390
		// #390: a failed run's fault class, on its record and its feed event.
		stampFault(o.classifyExit(ev), liveEntry, ev.RunEntry)

		// Check if this exit was caused by a user kill (CancelIssue → pause)
		// or a hard terminate (TerminateIssue → release claim, no pause).
		o.userCancelledMu.Lock()
		_, wasCancelledByUser := o.userCancelledIDs[issue.Identifier]
		if wasCancelledByUser {
			delete(o.userCancelledIDs, issue.Identifier)
		}
		o.userCancelledMu.Unlock()

		o.userTerminatedMu.Lock()
		_, wasTerminatedByUser := o.userTerminatedIDs[issue.Identifier]
		if wasTerminatedByUser {
			delete(o.userTerminatedIDs, issue.Identifier)
		}
		o.userTerminatedMu.Unlock()
		// #213: the run's exit, from its identity and terminal reason only.
		o.emitRunExitFeed(&state, liveEntry, ev.RunEntry, wasCancelledByUser || wasTerminatedByUser)
		finishRunContext(&state, liveEntry, ev.RunEntry, ev.RunID, now) // #215

		if wasCancelledByUser {
			state.PausedIdentifiers[issue.Identifier] = issue.ID
			// The worker signals a FAILED COMPLETION TRANSITION through the
			// same cancelled-IDs set it uses for a real user cancel, because
			// both must stop the dispatch loop. They are not the same event:
			// the transition failure means the agent's work succeeded and only
			// the tracker write did not, which is recoverable without a human.
			// #42-F.
			reason := PauseReasonUserCancelled
			halted := haltedRun(&state, issue.Identifier) // #375
			if o.takeTransitionFailed(issue.Identifier) {
				reason = PauseReasonTransitionFailed
			} else if budgetStopped {
				reason = PauseReasonBudgetExceeded // #136
			} else if halted {
				reason = PauseReasonHalted
			}
			setPauseReason(&state, issue.Identifier, reason)
			o.recordStopNote(&state, issue.Identifier, halted) // #375
			// Capture session info so resume can continue the same agent session
			// via --resume / `exec resume` instead of starting from scratch.
			// Only meaningful when the agent has actually established a session
			// (AgentSessionID is non-empty — set by the worker after the agent
			// reports its session ID on the first turn).
			if liveEntry != nil && liveEntry.AgentSessionID != "" {
				state.PausedSessions[issue.Identifier] = &PausedSessionInfo{
					IssueID:    issue.ID,
					SessionID:  liveEntry.AgentSessionID,
					WorkerHost: liveEntry.WorkerHost,
					Backend:    liveEntry.Backend,
					Reviewer:   finished.IsReviewer(),
				}
				// Resolve command for resume. The live RunEntry carries the
				// resolved profile name; command still comes from cfg so a resume
				// uses the same profile-specific runner where possible.
				o.cfgMu.RLock()
				resumeCommand := o.cfg.Agent.Command
				profiles := o.cfg.Agent.Profiles
				o.cfgMu.RUnlock()
				profileName := liveEntry.ProfileName
				if profileName == "" {
					profileName = state.IssueProfiles[issue.Identifier]
				}
				if profileName != "" {
					if profile, ok := profiles[profileName]; ok && profile.Command != "" {
						resumeCommand = profile.Command
					}
				}
				state.PausedSessions[issue.Identifier].Command = resumeCommand
				state.PausedSessions[issue.Identifier].ProfileName = profileName
			} else if finished.IsReviewer() {
				// #127: a paused reviewer resumes as the reviewer even with
				// no session to continue.
				state.PausedSessions[issue.Identifier] = &PausedSessionInfo{
					IssueID: issue.ID, ProfileName: finished.ProfileName, Reviewer: true,
				}
			}
			delete(state.Claimed, ev.IssueID)
			savedSession := ""
			if entry := state.PausedSessions[issue.Identifier]; entry != nil {
				savedSession = entry.SessionID
			}
			slog.Info("orchestrator: issue paused by user kill",
				"issue_id", ev.IssueID, "identifier", issue.Identifier,
				"session_id", savedSession)
			o.recordHistory(liveEntry, issue, now, "cancelled")
			return state
		}

		if wasTerminatedByUser {
			if liveEntry != nil && liveEntry.PendingInputResume {
				delete(state.PendingInputResumes, issue.Identifier)
				liveEntry.PendingInputResume = false
			}
			delete(state.Claimed, ev.IssueID)
			slog.Info("orchestrator: issue terminated by user (claim released)",
				"issue_id", ev.IssueID, "identifier", issue.Identifier)
			o.recordHistory(liveEntry, issue, now, "cancelled")
			o.abandonReviewerRun(&state, finished, issue.Identifier) // CORE-157

			// Move the issue to backlog so the working-state label is cleared and
			// the issue is not immediately re-dispatched on the next poll cycle.
			state = o.asyncDiscardAndTransition(state, ev.IssueID, issue.Identifier)
			return state
		}

		switch ev.RunEntry.TerminalReason {
		case TerminalCanceledByReconciliation:
			// Reconcile already released the claim; just log.
			delete(state.Claimed, ev.IssueID)
			slog.Info("orchestrator: worker canceled by reconciliation",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier)
			// Not recorded — the issue will be re-dispatched.

		case TerminalSucceeded:
			if liveEntry != nil && liveEntry.PendingInputResume {
				delete(state.PendingInputResumes, issue.Identifier)
				liveEntry.PendingInputResume = false
			}
			// Release the claim — the issue completed successfully.
			// Do NOT schedule a retry; successful completions must not appear in
			// the retry queue and must not cause infinite re-dispatch loops.
			delete(state.Claimed, ev.IssueID)
			delete(state.ExogenousRetries, issue.Identifier) // #390: a success resets the exogenous cap
			// #58 defect 1, #127 — a reviewer is identified by its own run
			// record, which survives reconcile deleting its Running entry
			// before its exit arrives. A reviewer never touched the issue's
			// profile override, so there is nothing to clear here.
			if finished.IsReviewer() {
				// #58 — collect this reviewer's verdict and either dispatch
				// the next reviewer in the chain or close the quorum.
				state = o.advanceReviewChainForIssue(ctx, state, issue, finished.ProfileName, ev.RunEntry.ReviewerBlockReason, now)
				stampVerdictBackend(&state, issue.Identifier, finished.ProfileName, finished.Backend) // guardrails.lanes
				noteReviewVerdict(state, liveEntry, issue.Identifier, finished.ProfileName)           // #201
				o.observeReviewerAsk(&state, liveEntry, issue, finished.ProfileName)                  // #217
			}
			// G-07 (gaps_280426_2): clear `issueBackends[identifier]` on terminal
			// completion to bound map growth across the daemon's lifetime. Unlike
			// `issueProfiles` (which has the reviewer-injected vs user-set
			// distinction handled above), every `issueBackends` entry is user-set
			// via the SetIssueBackend HTTP path. Discarding on terminal matches
			// what TerminateIssue (issue_control.go:95) already does on the
			// explicit-cancel path; without this, naturally-resolved issues
			// leave entries behind for the daemon's lifetime.
			o.issueBackendsMu.Lock()
			delete(o.issueBackends, issue.Identifier)
			delete(o.issueBackendSetAt, issue.Identifier)
			o.issueBackendsMu.Unlock()
			var turns, inTok, outTok int
			if liveEntry != nil {
				turns = liveEntry.TurnCount
				inTok = liveEntry.InputTokens
				outTok = liveEntry.OutputTokens
			}
			successArgs := []any{
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier,
				"turns", turns, "input_tokens", inTok, "output_tokens", outTok,
			}
			if ev.RunEntry != nil && ev.RunEntry.PRURL != "" {
				successArgs = append(successArgs, "pr_url", ev.RunEntry.PRURL)
			}
			o.logger().Info("orchestrator: worker succeeded, claim released", successArgs...)
			// Gap §1.3 — clear the rate_limited auto-switch override on
			// successful exit so the next dispatch reverts to the
			// natural profile. Operator-set overrides (not marked in
			// AutoSwitchedIdentifiers) are preserved.
			// CORE-054: a backend_fallback switch follows its switch_back
			// policy instead (at_reset: never on success — that flapped the
			// next dispatch back onto the still-limited backend).
			if _, autoSwitched := state.AutoSwitchedIdentifiers[issue.Identifier]; autoSwitched && o.clearAutoSwitchOnSuccess(state, issue.Identifier, now) {
				clearAutoSwitch(&state, issue.Identifier) // §6.2 keeps the maps in sync
				// Gap §5.3 — persist the cleared state so a restart
				// after the successful exit doesn't reload the stale
				// override.
				// Local file write — safe to call synchronously from the event
				// loop, consistent with the other saveXToDisk calls in this
				// file (savePausedToDisk, savePauseReasonsToDisk,
				// saveInputRequiredToDisk). Was previously fired via `go`,
				// making it an untracked goroutine; that only escaped
				// TestEventLoopGoroutinesAreWaitgroupTracked because an
				// unrelated `o.commentWg.Add(1)` earlier in this same
				// function (the now-removed input-required question-comment
				// goroutine) lexically preceded it. Removing that goroutine
				// in Task 3 of input_required_outbox_plan exposed this call
				// as genuinely untracked; making it synchronous is the fix,
				// not re-adding an unrelated Add(1).
				o.saveAutoSwitchedToDisk(&state)
			}
			o.recordHistory(liveEntry, issue, now, "succeeded")
			o.observeRunSucceeded(&state, liveEntry, issue) // #203
			// Auto-clear workspace if configured.
			//
			// New semantics (v0.2.0): clear only when the issue reaches a
			// terminal tracker state. For the success path that means we clear
			// when there is no further work pending on this workspace —
			// specifically: no reviewer will run after this worker. When an
			// auto-review is queued, defer the clear to the reviewer's own
			// TerminalSucceeded handler so the reviewer has the workspace
			// available. The TerminalFailed branch below clears on the
			// max-retries-exhausted-to-FailedState transition.
			o.cfgMu.RLock()
			autoClear := o.cfg.Workspace.AutoClearWorkspace
			reviewerProfile := o.cfg.Agent.ReviewerProfile
			autoReview := o.cfg.Agent.AutoReview
			o.cfgMu.RUnlock()
			reviewerWillRun := autoReview && reviewerProfile != "" && runStartsAReview(finished, finishedKnown)
			// #58 defect 2 — runStartsAReview answers "would a FRESH
			// review start?", not "is a review in progress?". For a reviewer's
			// own exit it is false by design (that is what stops review
			// loops), so with a multi-reviewer chain the workspace was cleared
			// out from under the NEXT reviewer, which then had no worktree to
			// read a verdict from. advanceReviewChainForIssue ran just above
			// and deletes ReviewChainIndex when the quorum closes, so a still
			// present index means another reviewer is genuinely pending.
			if autoClear && !reviewerWillRun && !reviewChainInFlight(state, issue.Identifier) &&
				!automationRunKeepsWorkspace(finished, issue.State, state) {
				// Use the actual worktree branch propagated via sendExitWithBranch.
				// PR-continuation runs use prCtx.Branch, which differs from
				// issue.BranchName; re-deriving the branch here would delete the
				// wrong branch and leak the PR branch permanently (GO-H2).
				bn := ev.RunEntry.BranchName
				if bn == "" {
					bn = workspace.ResolveWorktreeBranch(issue.BranchName, issue.Identifier)
				}
				o.scheduleWorkspaceClear(issue.Identifier, bn)
			}

			// Auto-review: if configured, dispatch a reviewer worker for this issue.
			// Only trigger when the completed worker was NOT itself a reviewer
			// (prevents infinite review loops).
			if reviewerWillRun {
				// #58 — start a fresh chain. ResetReviewChain clears any
				// verdicts from a previous review of this issue so a re-review
				// is judged on its own evidence, and seeds the index so
				// advanceReviewChainForIssue knows a chain is in flight. When
				// the chain has a single entry this is inert bookkeeping and
				// the reviewer behaves exactly as before.
				o.startReview(ctx, &state, issue, reviewerProfile, now)
			}

		case TerminalStalled:
			// ReconcileStalls already handled claim deletion and retry scheduling
			// inline. All we need to do here is record history so stall kills appear
			// in the run-history ring buffer. Use ev.RunEntry (not liveEntry, which
			// is nil because ReconcileStalls already deleted it from state.Running).
			o.recordHistory(ev.RunEntry, issue, now, "stalled")
			o.recordWorkerFailure(&state, ev, attempt, now) // CORE-046
			// CORE-157: a stall normally schedules a retry inline (the retry
			// re-runs the reviewer, #127); only a stall with no retry pending
			// abandons the reviewer run.
			if _, retryPending := state.RetryAttempts[ev.IssueID]; !retryPending {
				o.abandonReviewerRun(&state, finished, issue.Identifier)
			}
			// Mark any in-flight handoff file as .partial.md so subsequent
			// agents can see the stalled worker's partial deliverable without
			// confusing it for a clean handoff. Filesystem-driven (no need
			// to thread the run timestamp through the stall path, which the
			// orchestrator synthesizes itself).
			o.markStalledHandoffPartial(ev.RunEntry, issue)

		case TerminalInputRequired:
			delete(state.Claimed, ev.IssueID)
			if liveEntry != nil && liveEntry.PendingInputResume {
				delete(state.PendingInputResumes, issue.Identifier)
				liveEntry.PendingInputResume = false
			}
			entry := ev.InputRequiredEntry
			if entry == nil {
				break
			}
			entry.RunID = cmpRunID(ev.RunID, liveEntry) // the run that asked
			if liveEntry != nil && ev.RunEntry != nil {
				if ev.RunEntry.TurnCount > 0 {
					liveEntry.TurnCount = ev.RunEntry.TurnCount
				}
				if ev.RunEntry.TotalTokens > 0 {
					liveEntry.TotalTokens = ev.RunEntry.TotalTokens
					liveEntry.InputTokens = ev.RunEntry.InputTokens
					liveEntry.OutputTokens = ev.RunEntry.OutputTokens
				}
				if ev.RunEntry.SessionID != "" {
					liveEntry.SessionID = ev.RunEntry.SessionID
				}
			}
			// Post the agent's question as a tracker comment so it's visible
			// in Linear/GitHub. The dashboard shows a reply UI; user replies
			// are also posted as tracker comments before resuming the agent.
			// Record the question's key on the entry BEFORE storing it, so
			// reply detection can find the question by key no matter when
			// the outbox delivers it.
			entry.QuestionCommentKey = o.newInputRequiredCommentKey(issue.Identifier)
			questionBody := tracker.MarkManagedComment(o.inputRequiredCommentBody(entry))
			if err := o.postInputRequiredComment(entry.IssueID, issue.Identifier, entry.QuestionCommentKey,
				questionBody, "question"); err != nil {
				// CORE-121: the key stays until a keyless direct post is
				// confirmed (EventInputQuestionFallback).
				o.postQuestionKeyless(entry.IssueID, issue.Identifier, entry.QuestionCommentKey, questionBody, err)
			}
			state.InputRequiredIssues[issue.Identifier] = entry
			// Pass liveEntry so the B1 self-reentry guard can suppress dispatch
			// when the exiting worker was itself an input_required automation.
			o.dispatchMatchingInputRequiredAutomations(ctx, &state, issue, entry, now, liveEntry)
			slog.Info("orchestrator: issue queued for human input",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier)
			o.recordHistory(liveEntry, issue, now, "input_required")

		case TerminalStackUnavailable:
			// No agent ran. Remember the blocker so the dependent waits for
			// it instead of being admitted (and backing out) every tick.
			delete(state.Claimed, ev.IssueID)
			if state.StackUnavailable == nil {
				state.StackUnavailable = make(map[string]string)
			}
			if key := reviewStackKey(ev.RunEntry.Issue, state); key != "" {
				state.StackUnavailable[issue.Identifier] = key
			}
			slog.Info("orchestrator: dependent not stacked on its in-review blocker; waiting for the blocker",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier)
		case TerminalBranchInUse:
			// #193: no agent ran, and git refuses the branch the same way on
			// every retry until the other worktree frees it. Hold instead of
			// spending the retry budget; releaseBranchInUseHolds lets the
			// issue go once the branch is free.
			delete(state.Claimed, ev.IssueID)
			if hold, ok := branchInUseHoldFrom(ev.Error, now); ok {
				setBranchInUseHold(&state, issue.Identifier, hold)
				slog.Warn("orchestrator: worktree branch is checked out in another worktree; holding issue (branch_in_use), not retrying",
					"issue_id", ev.IssueID, "issue_identifier", issue.Identifier,
					"branch", hold.Branch, "holder", hold.Holder, "holder_path", hold.HolderPath)
			}
			o.recordWorkerFailure(&state, ev, attempt, now) // CORE-046: surfaced once
			o.abandonReviewerRun(&state, finished, issue.Identifier)
		case TerminalRateLimited:
			// CORE-051: a quota limit is classified on the first failure. The
			// rate_limited fallback is evaluated now, without consuming a retry;
			// with no eligible fallback it falls through to the failed path.
			state = o.handleFailedExit(ctx, state, ev, liveEntry, finished, now)
		default: // TerminalFailed (and any other unhandled terminal reasons)
			state = o.handleFailedExit(ctx, state, ev, liveEntry, finished, now)
		}
	}
	return state
}

// handleFailedExit handles a TerminalFailed or TerminalRateLimited worker
// exit on the event loop: claim release for an orchestrator cancellation,
// else the rate_limited first-failure fallback (TerminalRateLimited only,
// CORE-051), then a retry — delayed by the vendor's limit hint when the exit
// carries one — or, once retries are exhausted, the rate_limited recovery /
// failed state / pause.
func (o *Orchestrator) handleFailedExit(ctx context.Context, state State, ev OrchestratorEvent, liveEntry *RunEntry, finished RunRecord, now time.Time) State {
	issue := ev.RunEntry.Issue
	attempt := 0
	if ev.RunEntry.RetryAttempt != nil {
		attempt = *ev.RunEntry.RetryAttempt
	}
	// context.Canceled means the worker was stopped by the orchestrator
	// (stall timeout, reload, shutdown) — not a real failure. Release the
	// claim so the issue can be dispatched fresh on the next poll cycle.
	if ev.Error != nil && errors.Is(ev.Error, context.Canceled) {
		// ORCH-2: a reconcile kill path (e.g. ReconcileStalls) may have
		// already re-claimed this issue via ScheduleRetry before this
		// late exit arrived. Only release the claim when no pending
		// retry owns it — otherwise we'd orphan the retry's claim and
		// let the next poll cycle dispatch the issue fresh at attempt 0
		// while the retry later fires and overwrites state.Running.
		if _, retryPending := state.RetryAttempts[ev.IssueID]; !retryPending {
			delete(state.Claimed, ev.IssueID)
			slog.Info("orchestrator: worker context cancelled, claim released for re-dispatch",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier)
			// CORE-157: nothing will re-run this reviewer; its chain is
			// closed and the fresh re-dispatch is an implementer run.
			o.abandonReviewerRun(&state, finished, issue.Identifier)
		} else {
			slog.Info("orchestrator: worker context cancelled, claim retained for pending retry",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier)
		}
		if o.stoppingAfterCancel {
			// M4-close D1: a forced stop killed this turn. The next start
			// re-dispatches it from the tracker, but the run itself must
			// not vanish: record it, and mark any handoff it wrote as
			// partial so the next agent does not mistake it for finished
			// work. Both are persisted by the Run shutdown flush.
			o.markFailedHandoffPartial(ev.RunEntry, liveEntry, issue)
			o.recordHistory(liveEntry, issue, now, "cancelled")
		}
		// Otherwise not recorded — the issue will be re-dispatched.
	} else {
		o.recordWorkerFailure(&state, ev, attempt, now) // CORE-046
		// Mark any in-flight handoff file as .partial.md so subsequent
		// agents (this attempt's retry, the reviewer, or a downstream
		// pipeline profile) see the failed worker's partial deliverable
		// distinctly from a clean handoff. No-op if the agent never
		// wrote a handoff this turn.
		o.markFailedHandoffPartial(ev.RunEntry, liveEntry, issue)
		// #136: a failed run that has used the issue's budget is not run
		// again, by a retry or a fallback: the issue is paused with
		// budget_exceeded. Its spend was settled from the exit above.
		if o.refuseOverBudget(&state, ev.IssueID, issue.Identifier) {
			o.abandonReviewerRun(&state, finished, issue.Identifier) // CORE-157: nothing re-runs it
			o.recordHistory(liveEntry, issue, now, "failed")
			return state
		}
		errMsg := ""
		if ev.Error != nil {
			errMsg = ev.Error.Error()
		}
		nextAttempt := attempt + 1
		// #390: an exogenous failure uses no retry. The issue is retried at
		// the same attempt after a backoff, held by the gate while its
		// cause's systemic fault holds dispatch; past maxExogenousRetries
		// (until a success) it is handled as any failure. A quota limit
		// keeps its own path.
		fault := runFault(ev.RunEntry)
		if ev.RunEntry.TerminalReason == TerminalFailed {
			if streak, ok := exogenousRetry(&state, issue.Identifier, fault); ok {
				o.noteExogenousFailure(&state, fault, liveEntry, issue.Identifier, now)
				backoff := max(BackoffMs(streak, o.cfg.Agent.MaxRetryBackoffMs), vendorRetryDelayMs(ev.Limit, now))
				state = ScheduleRetry(state, ev.IssueID, attempt, issue.Identifier,
					"exogenous fault ("+fault.Cause+"); no retry used", now, backoff)
				retryAs(state, ev.IssueID, reviewerProfileOf(finished)) // #127
				o.logger().Warn("orchestrator: worker failed for a reason outside the run, retry scheduled without using one",
					"issue_id", ev.IssueID, "issue_identifier", issue.Identifier, "cause", fault.Cause,
					"attempt", attempt, "exogenous_retries", streak, "backoff_ms", backoff)
				o.recordHistory(liveEntry, issue, now, "failed")
				return state
			} else if fault.Exogenous() {
				o.logger().Warn("orchestrator: the issue's exogenous failures exceed the cap; this one uses a retry",
					"issue_identifier", issue.Identifier, "cause", fault.Cause, "bound", maxExogenousRetries)
			}
		}
		// CORE-051: a quota limit is classified on the FIRST failure. The
		// rate_limited fallback is evaluated now — through the same
		// dispatchMatchingRateLimitedAutomations, so the per-issue switch
		// cap, cooldown, cap-comment dedupe and the self-switch guard
		// (CORE-032) all apply — and a dispatched fallback consumes no
		// retry. Reviewers keep their normal path (CORE-031). When nothing
		// is dispatched the exit falls through to the retry path below.
		limitSwitchTried := false
		if ev.RunEntry.TerminalReason == TerminalRateLimited {
			limitSwitchTried = true
			// CORE-053: open the breaker for the run's (backend, host) so no
			// other issue rediscovers the limit.
			failedProfile, failedLane := "", ""
			if liveEntry != nil {
				failedProfile, failedLane = liveEntry.ProfileName, config.BackendLane(liveEntry.Backend, liveEntry.Pool)
				if o.recordBackendLimit(&state, liveEntry.Backend, liveEntry.Pool, liveEntry.WorkerHost, issue.Identifier, ev.Limit, now) {
					o.saveBackendHealthToDisk(&state)
				}
			}
			if liveEntry != nil && o.backendFallbackCovers(issue.Identifier, failedProfile, failedLane) {
				// CORE-054 precedence: a profile agent.backend_fallback maps
				// is handled by the fallback alone — the rate_limited rules
				// are not evaluated for this exit. Re-dispatch at the same
				// attempt (no retry consumed): the gate reroutes it, or holds
				// it with backend_limited when every target is limited.
				delete(state.Claimed, ev.IssueID)
				// #116 claim check before the re-dispatch.
				eligible := claimActive(&state)
				if reviewerProfileOf(finished) != "" {
					eligible = o.claimNotTerminal(&state, true)
				}
				claimed, verdict := o.claimCheck(ctx, &state, issue, nil, admitFallback, eligible, now)
				admit := verdict == claimAdmit
				if admit {
					state = o.dispatchRun(ctx, state, claimed, attempt, reviewerProfileOf(finished))
				} else if verdict == claimUnreachable && reviewerProfileOf(finished) != "" {
					// A worker is dispatched again by the next tick; a reviewer
					// is not, so it is deferred to a retry.
					state = ScheduleRetry(state, issue.ID, attempt, issue.Identifier,
						"claim check: the tracker could not be read", now, int(claimRetryDelay.Milliseconds()))
					retryAs(state, issue.ID, reviewerProfileOf(finished))
				}
				o.recordHistory(liveEntry, issue, now, "failed")
				_, running := state.Running[ev.IssueID]
				switch {
				case !admit:
					// The claim check logged why; nothing is re-dispatched.
				case running:
					o.logger().Warn("orchestrator: vendor limit, backend_fallback rerouted without consuming a retry",
						"issue_id", issue.ID, "issue_identifier", issue.Identifier, "attempt", attempt,
						"backend", state.Running[ev.IssueID].Backend, "profile", state.Running[ev.IssueID].ProfileName)
				default:
					o.logger().Warn("orchestrator: vendor limit, every backend limited; issue held",
						"issue_id", issue.ID, "issue_identifier", issue.Identifier,
						"hold", describeHold(state.BackendLimitedHolds[issue.Identifier]))
					// #127: a held reviewer continues as a reviewer retry,
					// which keeps the claim, so the next poll cannot
					// dispatch it as implementer work.
					if rp := reviewerProfileOf(finished); rp != "" {
						delay := BackoffMs(nextAttempt, o.cfg.Agent.MaxRetryBackoffMs)
						if hold, held := state.BackendLimitedHolds[issue.Identifier]; held {
							delay = holdRetryDelay(state, hold, now)
						}
						state = ScheduleRetry(state, ev.IssueID, attempt, issue.Identifier,
							"backend limited: "+describeHold(state.BackendLimitedHolds[issue.Identifier]), now, delay)
						retryAs(state, ev.IssueID, rp)
					}
				}
				return state
			}
			if finished.IsReviewer() {
				slog.Info("orchestrator: rate-limited reviewer run, skipping rate_limited switch",
					"issue_id", issue.ID, "issue_identifier", issue.Identifier)
			} else {
				delete(state.Claimed, ev.IssueID)
				if queued := o.dispatchRateLimitedFallback(ctx, &state, issue, liveEntry, now, errMsg, nextAttempt, nil); queued > 0 {
					o.logger().Warn("orchestrator: vendor limit on first failure, rate_limited fallback dispatched without consuming a retry",
						"issue_id", issue.ID, "issue_identifier", issue.Identifier,
						"attempt", attempt, "queued", queued, "limit_type", limitTypeOf(ev.Limit))
					o.recordHistory(liveEntry, issue, now, "failed")
					return state
				}
				slog.Info("orchestrator: vendor limit on first failure, no eligible rate_limited fallback; retrying",
					"issue_id", issue.ID, "issue_identifier", issue.Identifier)
			}
		}
		// Read through the cfgMu-guarded getters: G surfaces these fields
		// to a runtime PUT /api/v1/settings handler that writes under
		// cfgMu.Lock. Direct reads here would be a data race once the UI
		// is in use even if no -race test exercises the interleave today.
		maxRetries := o.MaxRetriesCfg()
		if maxRetries > 0 && nextAttempt > maxRetries {
			// Max retries exhausted — recover via rate_limited auto-switch
			// when possible, otherwise move to failed state or pause.
			// Error (CORE-044): the issue is now parked (failed state,
			// pause, or a rate_limited recovery) and a human should know.
			o.logger().Error("worker: max retries exhausted",
				"issue_id", issue.ID, "issue_identifier", issue.Identifier,
				"attempts", attempt, "max_retries", maxRetries)
			if o.logBuf != nil {
				o.logBuf.Add(issue.Identifier, makeBufLine("ERROR",
					fmt.Sprintf("worker: max retries exhausted (%d/%d)", attempt, maxRetries)))
			}
			// CORE-103: posted after the rate_limited evaluation below, so an
			// accepted switch can carry it in its own comment instead.
			exhausted := &retriesExhaustedNote{body: maxRetriesExhaustedBody(attempt, errMsg)}
			delete(state.Claimed, ev.IssueID)

			rateLimitedQueued := 0
			// Gap §5.1 / CORE-100 — rate-limit patterns and their mode are
			// read together by isRateLimitFailureCfg below.
			o.cfgMu.RLock()
			transportPatterns := append([]string(nil), o.cfg.Agent.TransportErrorPatterns...)
			o.cfgMu.RUnlock()
			// todolist4 A.4 — classify the exhausted-retry exit as a
			// transport failure so the dashboard can surface a
			// distinct paused_transport tile instead of conflating
			// it with the generic failure path.
			if IsTransportFailure(errMsg, transportPatterns) {
				state.TransportFailureCount++
			}
			// A structured quota limit counts too (CORE-051); but when this
			// very exit already evaluated the fallback above, it is not
			// evaluated twice.
			rateLimited := (o.isRateLimitFailureCfg(errMsg) || ev.Limit.Terminal()) && !limitSwitchTried
			if rateLimited && finished.IsReviewer() {
				// CORE-031: rate_limited rules switch the issue to an
				// IMPLEMENTER profile and dispatch Kind="worker"; doing
				// that for a reviewer would replace the review with an
				// implementation run. Reviewers keep their normal
				// terminal handling below (claim released, history
				// "failed", failed_state/pause) with no profile rewrite,
				// until reviewers get their own switch target (CORE-054).
				slog.Info("orchestrator: rate-limited reviewer run, skipping rate_limited switch",
					"issue_id", issue.ID, "issue_identifier", issue.Identifier)
				rateLimited = false
			}
			if rateLimited {
				rateLimitedQueued = o.dispatchRateLimitedFallback(ctx, &state, issue, liveEntry, now, errMsg, nextAttempt, exhausted)
			}
			if !exhausted.folded {
				o.commentMaxRetriesExhausted(issue, exhausted.body)
			}

			failedState := o.FailedStateCfg()
			// `run_failed` automations are operator
			// safety nets and must fire on every retry-exhaustion, even when
			// a `rate_limited` recovery was queued. The failed-state
			// transition decision is independent: when a recovery is queued
			// we defer the tracker move so the recovery worker can finish
			// the issue normally.
			o.dispatchMatchingRunFailedAutomations(ctx, &state, issue, now, errMsg, nextAttempt)
			if rateLimitedQueued > 0 {
				slog.Info("orchestrator: rate_limited recovery queued, deferring failed-state transition",
					"issue_id", issue.ID, "issue_identifier", issue.Identifier,
					"queued", rateLimitedQueued)
			} else if failedState != "" {
				state = o.asyncDiscardAndTransitionTo(state, ev.IssueID, issue.Identifier, failedState, issue.State)
				// New semantics (v0.2.0): clear workspace when the
				// issue reaches a terminal tracker state. FailedState
				// is terminal — no retries remain and no rate-limited
				// recovery is queued — so the workspace will not be
				// reused. The success path clears in the
				// TerminalSucceeded branch above.
				o.cfgMu.RLock()
				autoClearOnFailure := o.cfg.Workspace.AutoClearWorkspace
				o.cfgMu.RUnlock()
				if autoClearOnFailure {
					bn := ev.RunEntry.BranchName
					if bn == "" {
						bn = workspace.ResolveWorktreeBranch(issue.BranchName, issue.Identifier)
					}
					o.scheduleWorkspaceClear(issue.Identifier, bn)
				}
			} else {
				state.PausedIdentifiers[issue.Identifier] = issue.ID
				setPauseReason(&state, issue.Identifier, PauseReasonRetriesExhausted)
				o.savePausedToDisk(maps.Clone(state.PausedIdentifiers))
				o.savePauseReasonsToDisk(maps.Clone(state.PauseReasons))
			}
			// CORE-157: retries are exhausted, so a reviewer run is
			// abandoned.
			o.abandonReviewerRun(&state, finished, issue.Identifier)
			o.recordHistory(liveEntry, issue, now, "failed")
		} else {
			backoff := BackoffMs(nextAttempt, o.cfg.Agent.MaxRetryBackoffMs)
			// CORE-051: honour the vendor's delay (a quota reset time or an
			// api_retry delay) when it is longer than the backoff, capped
			// so a misparsed reset cannot park the issue for days. Never
			// shorter than the backoff, so a limit never tight-loops —
			// including with max_retries: 0.
			backoff = max(backoff, vendorRetryDelayMs(ev.Limit, now))
			state = ScheduleRetry(state, ev.IssueID, nextAttempt, issue.Identifier, errMsg, now, backoff)
			retryAs(state, ev.IssueID, reviewerProfileOf(finished)) // #127: the retry is the reviewer
			// liveEntry may be nil when a reconcile kill path already
			// removed the entry and the worker's exit event arrived
			// late (ORCH-1) — never dereference it unguarded.
			turnCount, inTok, outTok := 0, 0, 0
			if liveEntry != nil {
				turnCount, inTok, outTok = liveEntry.TurnCount, liveEntry.InputTokens, liveEntry.OutputTokens
			}
			// Warn, not Info (CORE-044): a failed agent run is a real
			// failure even when a retry is scheduled.
			o.logger().Warn("orchestrator: worker failed, retry scheduled",
				"issue_id", ev.IssueID, "issue_identifier", issue.Identifier,
				"attempt", nextAttempt, "backoff_ms", backoff,
				"turns", turnCount, "input_tokens", inTok, "output_tokens", outTok)
			o.recordHistory(liveEntry, issue, now, "failed")
		}
	}
	return state
}

// abandonReviewerRun is the non-success counterpart of the TerminalSucceeded
// reviewer handling (CORE-157). Call it only on an exit after which nothing
// will re-run this reviewer: retries exhausted, cancelled or stalled with no
// retry pending, or hard-terminated by the user. It closes the multi-reviewer
// chain, which can no longer advance. The next dispatch of the issue resolves
// the implementer profile on its own: a reviewer never wrote the issue's
// profile override (#127).
//
// Deliberately NOT called for: a failure that schedules a retry (the retry is
// the reviewer), TerminalCanceledByReconciliation (reconcile emits it BEFORE a
// fan-out reviewer's own success exit — #58 defect 1), TerminalInputRequired
// and a user pause (the reviewer session is suspended and resumes as the
// reviewer), and the hand-off between reviewers of a chain. No-op when the
// exited run was not a reviewer.
func (o *Orchestrator) abandonReviewerRun(state *State, finished RunRecord, identifier string) {
	if !finished.IsReviewer() {
		return
	}
	delete(state.ReviewChainIndex, identifier)
	slog.Info("orchestrator: reviewer run abandoned, review chain closed",
		"issue_identifier", identifier, "profile", finished.ProfileName)
}

func shouldDrainAutomationQueueAfterEvent(eventType EventType) bool {
	switch eventType {
	case EventWorkerExited, EventResumeIssue, EventProvideInput, EventDismissInput, EventDiscardComplete,
		EventClearBackendBreaker: // automations held behind the cleared breaker may start
		return true
	default:
		return false
	}
}

// maxRetriesExhaustedBody is the max-retries-exhausted comment text.
// CORE-167: the comment is public and lastErr is agent failure text, so it
// is redacted here — once, for both the standalone comment and the copy
// folded into a rate_limited switch comment (CORE-103).
func maxRetriesExhaustedBody(attempts int, lastErr string) string {
	return fmt.Sprintf(
		"Itervox: maximum retries exhausted (%d attempts). Last error:\n\n%s\n\nRetries have stopped for this run. Itervox may move the issue to failed state, pause it, or let a matching automation recover it.",
		attempts, logging.RedactString(lastErr))
}

// commentMaxRetriesExhausted posts the max-retries-exhausted comment
// (CORE-103), in the postInputRequiredComment shape:
//
//   - outbox sink: a local, in-process Enqueue, done synchronously HERE on
//     the event loop — the entry is durable (and ordered after anything the
//     loop enqueued before it) by the time the EventWorkerExited handler
//     returns;
//   - direct sink (tracker.outbox: false): network I/O, which must never run
//     on the event loop, so it runs in a commentWg-tracked goSafe goroutine
//     bounded by 15 s.
//
// Both use a context not derived from the loop's ctx on purpose: the
// notification must be delivered even during graceful shutdown so the issue
// owner knows why retries stopped.
func (o *Orchestrator) commentMaxRetriesExhausted(issue domain.Issue, body string) {
	comment := tracker.MarkManagedComment(body)
	if o.sinkEnqueuesLocally() {
		// #115: a failure notice is pushed at once, not batched.
		if err := o.writeSink().CreateComment(urgentWrite(context.Background()), issue.ID, issue.Identifier, comment); err != nil {
			slog.Warn("worker: failed to enqueue max-retries comment", "issue_id", issue.ID, "error", err)
		}
		return
	}
	// CORE-008: one-shot tracker write — recovered, nothing to reconcile.
	goSafe(&o.commentWg, "max-retries-comment", issue.Identifier, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := o.writeSink().CreateComment(ctx, issue.ID, issue.Identifier, comment); err != nil {
			slog.Warn("worker: failed to post max-retries comment", "issue_id", issue.ID, "error", err)
		}
	}, o.withPanicFailure("max-retries-comment", issue.Identifier, nil))
}

// asyncDiscardAndTransitionTo is like asyncDiscardAndTransition but transitions
// the issue to a caller-specified target state instead of computing backlog/active.
// Returns the (potentially mutated) state. No-op when issueID or targetState is empty.
//
// Uses a bounded (15s) context, not context.Background(), for the
// o.writeSink().UpdateIssueState call: directWriteSink's between-attempt
// backoff wait watches this ctx (see write_sink.go), and the daemon's
// default shutdown grace is 30s — an unbounded ctx combined with the
// direct sink's up-to-4-attempt/2s+4s+8s-backoff retry loop could run
// ~74s worst case (see fix-round §1 in task-2-report.md), well past that
// grace period, risking a force-exit mid-retry that loses this
// transition + the RecordIssueStatusChange/EventDiscardComplete below.
// Restoring the original 15s bound keeps this goroutine's worst case
// bounded regardless of which sink is active — the outbox sink ignores
// ctx entirely (Enqueue is synchronous, in-process), so the bound is a
// no-op there and only matters for the direct sink.
func (o *Orchestrator) asyncDiscardAndTransitionTo(state State, issueID, identifier, targetState, fromState string) State {
	if issueID == "" || targetState == "" {
		return state
	}
	gen := markDiscarding(&state, identifier, time.Now())
	// CORE-008: a panic in the tracker write must still publish
	// EventDiscardComplete, or identifier stays in DiscardingIdentifiers.
	goSafe(&o.discardWg, "discard-transition-to", identifier, func() {
		updateCtx, updateCancel := context.WithTimeout(context.Background(), 15*time.Second)
		// fromState is the tracker state observed when this transition was
		// decided. It is what lets reconciliation tell a human's later move
		// apart from the outbox's own writes.
		//
		// Passing "" here was NOT the safe default it looked like: an entry
		// with no baseline is exempt from rule 2 entirely, so it can never be
		// superseded — and this is the failed-state path, whose entries retry
		// with no terminal give-up. An operator who moved a stuck issue out
		// of the failed state would have had that move overwritten. Empty
		// stays permitted for callers that genuinely cannot observe the
		// state; this caller can.
		// #115: the move to the failed state is a failure notice a person
		// acts on, so it is pushed at once rather than batched.
		err := o.writeSink().UpdateIssueState(urgentWrite(updateCtx), issueID, identifier, targetState, fromState)
		updateCancel()
		if err != nil {
			// Error, not Warn (CORE-044): retries are exhausted and the
			// move that would have parked the issue did not land, so the
			// issue is stranded until an operator acts.
			slog.Error("orchestrator: failed to transition issue to failed state",
				"identifier", identifier, "target_state", targetState, "error", err)
		} else {
			slog.Info("orchestrator: issue transitioned to failed state",
				"identifier", identifier, "state", targetState)
			o.RecordIssueStatusChange(IssueStatusChange{
				Identifier: identifier,
				ToState:    targetState,
				Source:     StatusSourceWorkerLifecycle,
			})
		}
		sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer sendCancel()
		// CORE-044: the write's error rides back on the completion event —
		// this goroutine must never touch State, and the completion event is
		// delivered with a bounded wait, so a failure cannot be dropped the
		// way a separate non-blocking event could.
		select {
		case o.events <- OrchestratorEvent{Type: EventDiscardComplete, Identifier: identifier, Error: err, DiscardGen: gen}:
		case <-sendCtx.Done():
			metrics.EventDropped() // CORE-045
			slog.Warn("orchestrator: discard complete event lost, identifier may be stuck",
				"identifier", identifier)
		}
	}, o.withPanicFailure("discard-transition-to", identifier, o.discardCompleteOnPanic(identifier, gen)))
	return state
}

// asyncDiscardAndTransition snapshots backlog/active states under cfgMu,
// computes the target state, marks the identifier in DiscardingIdentifiers,
// and spawns a goroutine to update the tracker and send EventDiscardComplete.
// Returns the (potentially mutated) state. No-op when issueID is empty or no
// target state can be determined.
//
// Uses context.Background() intentionally: the tracker state transition must
// complete even during graceful shutdown to avoid leaving issues in an
// inconsistent state. The timeout ensures the goroutine is bounded.
func (o *Orchestrator) asyncDiscardAndTransition(state State, issueID, identifier string) State {
	if issueID == "" {
		return state
	}
	o.cfgMu.RLock()
	backlogStates := append([]string{}, o.cfg.Tracker.BacklogStates...)
	activeStates := append([]string{}, o.cfg.Tracker.ActiveStates...)
	o.cfgMu.RUnlock()

	var targetState string
	if len(backlogStates) > 0 {
		targetState = backlogStates[0]
	} else if len(activeStates) > 0 {
		targetState = activeStates[0]
	}
	if targetState == "" {
		return state
	}

	gen := markDiscarding(&state, identifier, time.Now())
	// CORE-008: see asyncDiscardAndTransitionTo.
	goSafe(&o.discardWg, "discard-transition", identifier, func() {
		updateCtx, updateCancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := o.tracker.UpdateIssueState(updateCtx, issueID, targetState)
		if err != nil {
			slog.Warn("orchestrator: failed to transition discarded issue",
				"identifier", identifier, "target_state", targetState, "error", err)
		} else {
			slog.Info("orchestrator: discarded issue transitioned",
				"identifier", identifier, "state", targetState)
			o.RecordIssueStatusChange(IssueStatusChange{
				Identifier: identifier,
				ToState:    targetState,
				Source:     StatusSourceSystem,
			})
		}
		updateCancel()
		sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer sendCancel()
		// CORE-044: the write's error rides back on the completion event —
		// this goroutine must never touch State, and the completion event is
		// delivered with a bounded wait, so a failure cannot be dropped the
		// way a separate non-blocking event could.
		select {
		case o.events <- OrchestratorEvent{Type: EventDiscardComplete, Identifier: identifier, Error: err, DiscardGen: gen}:
		case <-sendCtx.Done():
			metrics.EventDropped() // CORE-045
			slog.Warn("orchestrator: discard complete event lost, identifier may be stuck",
				"identifier", identifier)
		}
	}, o.withPanicFailure("discard-transition", identifier, o.discardCompleteOnPanic(identifier, gen)))
	return state
}

// recordHistory appends a completed run to the history ring buffer.
// liveEntry may be nil if the worker exited before the first update.
func (o *Orchestrator) recordHistory(liveEntry *RunEntry, issue domain.Issue, finishedAt time.Time, status string) {
	o.historyMu.RLock()
	key := o.historyKey
	o.historyMu.RUnlock()
	run := CompletedRun{
		Identifier:   issue.Identifier,
		Title:        issue.Title,
		FinishedAt:   finishedAt,
		Status:       status,
		ProjectKey:   key,
		AppSessionID: o.appSessionID,
	}
	if liveEntry != nil {
		run.StartedAt = liveEntry.StartedAt
		run.ElapsedMs = finishedAt.Sub(liveEntry.StartedAt).Milliseconds()
		run.TurnCount = liveEntry.TurnCount
		run.TotalTokens = liveEntry.TotalTokens
		run.InputTokens = liveEntry.InputTokens
		run.OutputTokens = liveEntry.OutputTokens
		run.CacheReadTokens = liveEntry.CacheReadTokens
		run.CacheWriteTokens = liveEntry.CacheWriteTokens
		if liveEntry.RetryAttempt != nil {
			run.Attempt = *liveEntry.RetryAttempt
		}
		run.WorkerHost = liveEntry.WorkerHost
		run.Backend = liveEntry.Backend
		run.ProfileName = liveEntry.ProfileName
		run.Kind = liveEntry.Kind
		run.SessionID = liveEntry.SessionID
		run.AutomationID = liveEntry.AutomationID
		run.TriggerType = liveEntry.TriggerType
		run.RulesHash = liveEntry.RulesHash
		run.RuleIDs = liveEntry.RuleIDs
		run.MemoryIDs = liveEntry.MemoryIDs // #202
		run.MemoryCandidateIDs = liveEntry.MemoryCandidateIDs
		run.MemorySearch = liveEntry.MemorySearch
		run.RelatedIDs = liveEntry.RelatedIDs     // manager.md §3
		run.RunID = liveEntry.RunID               // #186
		run.PromptDigest = liveEntry.PromptDigest // #186
		run.PromptParts = liveEntry.PromptParts   // #186
		run.Playbook = liveEntry.Playbook         // #218
		run.Pack = liveEntry.Pack                 // packs §8
		run.PackLockHash = liveEntry.PackLockHash
		run.PackOverridePermissions = liveEntry.PackOverridePermissions
		run.Steers = slices.Clone(liveEntry.Steers) // #186
		run.SteersDropped = liveEntry.SteersDropped
		run.PolicyChanged = liveEntry.PolicyChanged
		run.PRURL = liveEntry.PRURL                 // #201
		run.ReviewVerdict = liveEntry.reviewVerdict // #201
		run.ContinuedFromReview = liveEntry.ContinuedFromReview
		run.ReviewComments = liveEntry.ReviewComments
		run.Checks = runChecksOf(liveEntry)                                         // evidence report
		run.FaultClass, run.FaultCause = liveEntry.FaultClass, liveEntry.FaultCause // #390
		// CommentCount on liveEntry is rarely populated directly — the live
		// counter lives on the orchestrator (BumpCommentCount writes to the
		// concurrent map). Prefer the orchestrator counter; fall back to the
		// liveEntry value so unit tests that pass a CommentCount directly
		// still propagate.
		live := o.CommentCountFor(issue.Identifier)
		if live > liveEntry.CommentCount {
			run.CommentCount = live
		} else {
			run.CommentCount = liveEntry.CommentCount
		}
	} else {
		run.StartedAt = finishedAt
	}
	run.BranchName = historyBranch(liveEntry, issue) // #201
	run.Resources = o.endRunMonitor(issue.Identifier)
	metrics.RunTokens(run.InputTokens, run.OutputTokens, run.CacheReadTokens, run.CacheWriteTokens)
	o.addCompletedRun(run)
	// Reset the per-identifier counter so the next run starts fresh — without
	// this a long-lived issue accumulates comment counts across multiple runs.
	o.ResetCommentCount(issue.Identifier)
	// Its handoffs and diff changed: the related-work index is rebuilt soon.
	o.nudgeRelated()
}

// runStartsAReview reports whether a successful exit of the finished run
// starts an auto-review: it was a plain worker (not a reviewer or an
// automation) whose work ran to completion. A run reconcile or stall detection
// stopped is not reviewed, and neither is a run the loop has no record of.
//
// The stopped case is what bounds review dispatch. Reconcile stops runs on an
// issue that went terminal, and the stopped run's own goroutine can still
// deliver a success exit a moment later. Reviewing it dispatched a reviewer
// that reconciliation stopped for the same reason, whose exit dispatched
// another: measured at 30 RunTurn calls in 1.5s against an expected 2.
// Reviewers are never reviewed, and a run that finishes normally is not
// stopped by reconcile (#125), so a review starts once per finished worker.
func runStartsAReview(finished RunRecord, known bool) bool {
	if !known || finished.Stopped {
		return false
	}
	return finished.Kind == "" || finished.Kind == "worker"
}

// automationRunKeepsWorkspace reports whether a successful automation run
// leaves its issue's workspace in place although workspace.auto_clear is on.
// The success-path clear assumes the run finished the issue: a worker moves
// it to tracker.completion_state. An automation run does not move the issue
// for itself, so its issue's lifecycle is not over: clearing removed the
// worktree and its branch, taking the run's committed handoff with it, and
// the next run of an automation chain (issue_entered_state researcher →
// implementer) started from a fresh worktree without it. The workspace is
// cleared as before once the issue is terminal at the run's exit.
func automationRunKeepsWorkspace(finished RunRecord, issueState string, state State) bool {
	return finished.Kind == "automation" && !isTerminalState(issueState, state)
}

// markStalledHandoffPartial renames the in-flight handoff file authored by
// the stalled worker's profile to `<basename>.partial.md`. Filesystem-driven
// (uses the profile name from RunEntry rather than threading the run
// timestamp through the stall path, which the orchestrator synthesizes
// itself). Safe to call when the worker never wrote a handoff or when no
// workspace exists yet — both paths no-op.
//
// runEntry.StartedAt is passed as the rename gate so files that predate
// the stalled worker (predecessor handoffs from successful prior runs)
// are not eligible for renaming. If the worker never wrote a handoff this
// run, no eligible file exists and the call is a no-op.
func (o *Orchestrator) markStalledHandoffPartial(runEntry *RunEntry, issue domain.Issue) {
	if o.workspace == nil || runEntry == nil {
		return
	}
	wsPath := o.workspace.ResolvePath(issue.Identifier)
	if wsPath == "" {
		return
	}
	if err := markLatestHandoffPartial(wsPath, runEntry.ProfileName, runEntry.StartedAt); err != nil {
		slog.Warn("orchestrator: failed to mark stalled handoff partial",
			"identifier", issue.Identifier, "error", err)
	}
}

// markFailedHandoffPartial renames the in-flight handoff file authored by
// the failed worker's profile to `<basename>.partial.md`. Called when a
// worker exits with TerminalFailed (process error, render error, agent
// failure) so subsequent agents can distinguish "tried and failed" from
// "completed cleanly." Safe no-op when no handoff was written.
//
// WORK-2: the exit's bare runEntry (sendExit's RunEntry, worker.go) carries
// neither ProfileName nor StartedAt — using it directly means named-profile
// failures never match their `_<profile>.md` suffix (handoff silently stays
// "clean"), and a zero StartedAt disables the notBefore gate below, letting
// a default-profile failure rename a PREDECESSOR's complete handoff. The
// live Running entry (liveEntry, populated at dispatch — event_loop.go
// ~748-749) is authoritative for both fields; runEntry is only a fallback
// for when liveEntry is nil (a reconcile kill path already removed it) or
// leaves a field unset. See markStalledHandoffPartial for the same gate.
func (o *Orchestrator) markFailedHandoffPartial(runEntry, liveEntry *RunEntry, issue domain.Issue) {
	if o.workspace == nil || runEntry == nil {
		return
	}
	profileName, startedAt := runEntry.ProfileName, runEntry.StartedAt
	if liveEntry != nil {
		if liveEntry.ProfileName != "" {
			profileName = liveEntry.ProfileName
		}
		if !liveEntry.StartedAt.IsZero() {
			startedAt = liveEntry.StartedAt
		}
	}
	wsPath := o.workspace.ResolvePath(issue.Identifier)
	if wsPath == "" {
		return
	}
	if err := markLatestHandoffPartial(wsPath, profileName, startedAt); err != nil {
		slog.Warn("orchestrator: failed to mark failed handoff partial",
			"identifier", issue.Identifier, "error", err)
	}
}

// scheduleWorkspaceClear runs `workspace.Manager.RemoveWorkspace` in a
// background goroutine so a slow os.RemoveAll (large workspaces) cannot
// stall the orchestrator event loop and starve other workers. The
// `autoClearWg` tracks in-flight clears so graceful shutdown can wait
// for them.
//
// New semantics (v0.2.0): the caller is responsible for deciding
// whether the issue has reached a terminal tracker state. This helper
// only enqueues the goroutine.
func (o *Orchestrator) scheduleWorkspaceClear(identifier, branchName string) {
	if o.workspace == nil {
		return
	}
	wm := o.workspace
	id := identifier
	bn := branchName
	// CORE-008: one-shot workspace removal — recovered, nothing to reconcile
	// (no state tracks an in-flight clear).
	goSafe(&o.autoClearWg, "workspace-auto-clear", id, func() {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), hookFallbackTimeout)
		defer rmCancel()
		o.forgetVerifyBase(id) // #390: the worktree's recorded verify base goes with it
		if err := wm.RemoveWorkspace(rmCtx, id, bn); err != nil {
			slog.Warn("orchestrator: auto-clear workspace failed",
				"identifier", id, "error", err)
		} else {
			slog.Info("orchestrator: workspace auto-cleared",
				"identifier", id)
		}
	}, o.withPanicFailure("workspace-auto-clear", id, nil))
}

// buildSubAgentContext generates a "## Available Sub-Agents" section that is
// appended to the rendered prompt when agent teams mode is active.
// activeProfile is excluded from the list so the agent doesn't try to spawn itself.
// Returns an empty string when there are no other profiles to list.
// resumeRunnerCommand builds the runner command for a resumed input-required
// worker through the shared resolver (CORE-115): it snapshots the profile
// command and agent.command under cfgMu, then resolveResumeTarget decides
// (the stored backend is authoritative because the resumed session belongs
// to it). The backend hint makes MultiRunner route to the right runner.
func (o *Orchestrator) resumeRunnerCommand(entry *InputRequiredEntry) string {
	o.cfgMu.RLock()
	profileCommand := ""
	if entry.ProfileName != "" {
		if profile, ok := o.cfg.Agent.Profiles[entry.ProfileName]; ok {
			profileCommand = profile.Command
		}
	}
	defaultCommand := o.cfg.Agent.Command
	o.cfgMu.RUnlock()
	target := resolveResumeTarget(entry.Command, entry.Backend, profileCommand, defaultCommand)
	if entry.Command == "" {
		slog.Info("orchestrator: resume entry had empty command, resolved from config",
			"identifier", entry.Identifier, "resolved_command", target.Command,
			"backend", entry.Backend, "profile", entry.ProfileName)
	}
	o.logRefusedBackend(entry.Identifier, "resume", target)
	return target.RunnerCommand
}

// logRefusedBackend surfaces a refused backend request (CORE-115) at Warn,
// in the daemon log and the issue's log buffer.
func (o *Orchestrator) logRefusedBackend(identifier, path string, target dispatchTarget) {
	if target.Reason == "" {
		return
	}
	o.logger().Warn("orchestrator: backend request refused, command/backend mismatch",
		"identifier", identifier, "dispatch", path, "reason", target.Reason,
		"backend", target.Backend)
	if o.logBuf != nil {
		o.logBuf.Add(identifier, makeBufLine("WARN", "orchestrator: "+target.Reason))
	}
}

func buildSubAgentContext(profiles map[string]config.AgentProfile, activeProfile string, backend string) string {
	if len(profiles) == 0 {
		return ""
	}
	toolName := "Task"
	if backend == "codex" {
		toolName = "spawn_agent"
	}
	var b strings.Builder
	b.WriteString("## Available Sub-Agents\n\n")
	b.WriteString("You can spawn the following specialised sub-agents using the ")
	b.WriteString(toolName)
	b.WriteString(" tool:\n\n")
	listed := 0
	for name, p := range profiles {
		if name == activeProfile {
			continue
		}
		listed++
		if summary := profileRosterSummary(p); summary != "" {
			b.WriteString("- **" + name + "**: " + summary + "\n")
		} else {
			b.WriteString("- **" + name + "**\n")
		}
	}
	if listed == 0 {
		return ""
	}
	b.WriteString("\nUse the ")
	b.WriteString(toolName)
	b.WriteString(" tool with the sub-agent description when you need specialised help.")
	return b.String()
}

func profileRosterSummary(profile config.AgentProfile) string {
	if profile.Soul != "" {
		return firstProfileSummaryLine(profile.Soul)
	}
	return firstProfileSummaryLine(profile.Prompt)
}

func firstProfileSummaryLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if len(trimmed) > 180 {
			return trimmed[:180] + "..."
		}
		return trimmed
	}
	return ""
}

// StartupTerminalCleanup fetches terminal issues and removes their workspaces.
// Runs in the background with a 15-second timeout so it never blocks startup.
//
// Returns a `wait` closure that blocks until the cleanup goroutine has fully
// exited. Callers that need to ensure cleanup is complete before proceeding
// (e.g. shutdown teardown) MUST invoke `wait()`. Discarding the return value
// is safe — the goroutine exits on its own within the 15s timeout. T-49.
func StartupTerminalCleanup(ctx context.Context, tr tracker.Tracker, terminalStates []string, removeWorkspace func(string) error) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		// CORE-008: best-effort startup sweep; done still closes on a panic.
		defer RecoverGoroutine("startup-terminal-cleanup", "", nil)
		cleanupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		issues, err := tr.FetchIssuesByStates(cleanupCtx, terminalStates)
		if err != nil {
			slog.Warn("startup: terminal workspace cleanup fetch failed, continuing", "error", err)
			return
		}
		for _, issue := range issues {
			if err := removeWorkspace(issue.Identifier); err != nil {
				slog.Warn("startup: failed to remove workspace",
					"identifier", issue.Identifier, "error", err)
			}
		}
	}()
	return func() { <-done }
}
