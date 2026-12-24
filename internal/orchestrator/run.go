package orchestrator

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/rules"
)

// RunPhase is where a run is in its lifecycle (#125):
//
//	dispatched → running → finishing → exited
//
// The event loop owns it. A run is dispatched when its Running entry is
// created, running once its worker reports progress, finishing once the worker
// has started to wrap up (it is about to move the issue to the completion
// state, or is sending its exit), and exited when the loop has handled its
// exit. Reconcile and stall detection leave a finishing run to its own exit.
type RunPhase string

// Run lifecycle phases.
const (
	RunDispatched RunPhase = "dispatched"
	RunRunning    RunPhase = "running"
	RunFinishing  RunPhase = "finishing"
	RunExited     RunPhase = "exited"
)

// runHandle is what a run's worker shares with the event loop. The worker
// reports "finishing" here rather than by event because the report must be
// visible to the very tick whose tracker fetch sees the issue it just moved:
// an event could still be queued behind that tick.
type runHandle struct {
	id        string
	kind      string
	finishing atomic.Bool
	// rules is the rule set the run was dispatched with (#157), resolved by
	// startRun from the rules files on disk. Set before the worker starts and
	// never changed, so the worker reads it without a lock.
	rules rules.Set
	// memory is the memory the run was dispatched with (#202), selected by
	// startRun from the memory files on disk. Set before the worker starts
	// and never changed.
	memory memory.Selection
	// playbook is the task-type playbook the run was dispatched with
	// (#218), chosen by startRun. Set before the worker starts and never
	// changed.
	playbook playbook.Choice
	// task is the run's New task spec (#251) when its issue is a task, and
	// taskBlock its `## Task instructions` block ("" for a run the
	// instructions do not apply to, or none). Set before the worker starts
	// and never changed.
	task      TaskSpec
	taskBlock string
	// knowledgeBrief is the approved project brief the run was dispatched
	// with (the project brief, knowledge.PromptBrief form), "" for none.
	// Set by startRun before the worker starts and never changed.
	knowledgeBrief string
	// related is the related-work block the run was dispatched with
	// (docs/design/manager.md §3), picked by startRun from the index cache;
	// empty for none. Set before the worker starts and never changed.
	related related.Block
	// usage is the run's latest cumulative usage, recorded by its worker
	// after every turn whatever the turn's outcome (#136). The worker's exit
	// carries it, so the event loop settles a run's final usage even when
	// the turn failed or its last progress update was dropped.
	usage atomic.Pointer[runUsage]
	// checks are the run's gate outcomes (evidence report), recorded by the
	// worker (recordRunGate) and copied onto its CompletedRun at exit.
	checks atomic.Pointer[RunChecks]
	// reviewerBlock is why a read-only reviewer's verdict counts as a
	// block (it changed the branch, or its baseline is unknown), recorded
	// by its worker (setReviewerBlock) and carried by its exit, so the
	// quorum does not depend on rewriting the verdict file.
	reviewerBlock atomic.Pointer[string]
	// needsPerson are the needs-person items (#387) the run's turns raised
	// with the run-output marker, recorded by its worker
	// (addRunNeedsPerson) and carried by its exit (RunEntry.NeedsPerson).
	needsPerson atomic.Pointer[[]agent.NeedsPersonMarker]
	// steer carries operator messages from the event loop to the worker
	// (#178). The loop only sends (non-blocking); the worker, or its runner
	// during a live turn, receives.
	steer chan agent.SteerMessage
	// stateMoveDeferred is set by the event loop when it deferred a move of
	// this run's issue until the run exits (#177); the worker's turn loop
	// then ends as it would on a landed move.
	stateMoveDeferred atomic.Bool
	// completionApplied is set by the worker once it moved its issue to
	// completion_state (#177).
	completionApplied atomic.Bool
	// review is the operator review this worker run continues from, and
	// noTrackerMove marks a run started for it without a tracker move. Set
	// by startRun before the worker starts and never changed.
	review        *ReviewContinuation
	noTrackerMove bool
	// profile and policy are the run's profile and the policy fingerprint
	// startRun recorded (policy_fingerprint.go); the worker recomputes it at
	// its exit. Set before the worker starts and never changed.
	profile string
	policy  policyFingerprint
	// stallMs is the run's stall timeout (config.ProfileTimeouts for its
	// profile and backend), resolved by startRun from the profiles the run
	// was dispatched with, as the worker fixes its read and turn timeouts.
	// Read by the event loop only, never changed: renaming or deleting the
	// profile mid-run does not change it.
	stallMs int
	// prStart is what the worker measured on the run's pull request before
	// its first turn (#389, run_pr_heads.go): written once by the worker,
	// read by its own deliverExit. The event loop never reads it.
	prStart atomic.Pointer[runPRStart]
}

// runUsage is a run's cumulative usage at the end of its latest turn (#136).
type runUsage struct {
	input, cached, output int
	// cacheRead / cacheWrite are the run's prompt-cache tokens: cached input
	// (Codex and the other backends' cached_input_tokens plus Claude's
	// cache_read_input_tokens) and Claude's cache_creation_input_tokens.
	// Recorded on the run's history entry; not part of the token totals.
	cacheRead, cacheWrite int
	// cost is the latest session-cumulative cost a turn reported, and
	// session the agent session it belongs to; nil when no turn reported one.
	cost    *float64
	session string
}

// recordRunUsage records a run's usage after a turn: the tokens of the turns
// before it plus the turn's own, and the turn's cost when it reported one
// (otherwise the last reported cost stands). Worker only.
func recordRunUsage(ctx context.Context, input, cached, output, cacheRead, cacheWrite int, cost *float64, session string) {
	h := runFrom(ctx)
	if h == nil {
		return
	}
	u := &runUsage{input: input, cached: cached, output: output, cacheRead: cacheRead, cacheWrite: cacheWrite}
	if cost != nil {
		c := *cost
		u.cost, u.session = &c, session
	} else if prev := h.usage.Load(); prev != nil {
		u.cost, u.session = prev.cost, prev.session
	}
	h.usage.Store(u)
}

// setReviewerBlock records why this reviewer run's verdict counts as a
// block. Worker only.
func setReviewerBlock(ctx context.Context, reason string) {
	if h := runFrom(ctx); h != nil {
		h.reviewerBlock.Store(&reason)
	}
}

// reviewerBlockFrom is the reason setReviewerBlock recorded, or "".
func reviewerBlockFrom(ctx context.Context) string {
	if h := runFrom(ctx); h != nil {
		if r := h.reviewerBlock.Load(); r != nil {
			return *r
		}
	}
	return ""
}

// addRunNeedsPerson records the needs-person items a turn of the run raised
// (#387), after those of its earlier turns, without repeats and at most
// agent.NeedsPersonMaxMarkers. Worker only.
func addRunNeedsPerson(ctx context.Context, items []agent.NeedsPersonMarker) {
	h := runFrom(ctx)
	if h == nil || len(items) == 0 {
		return
	}
	var all []agent.NeedsPersonMarker
	if prev := h.needsPerson.Load(); prev != nil {
		all = slices.Clone(*prev)
	}
	for _, it := range items {
		if len(all) < agent.NeedsPersonMaxMarkers && !slices.Contains(all, it) {
			all = append(all, it)
		}
	}
	h.needsPerson.Store(&all)
}

// runNeedsPersonFrom is what addRunNeedsPerson recorded (nil when none).
func runNeedsPersonFrom(ctx context.Context) []agent.NeedsPersonMarker {
	if h := runFrom(ctx); h != nil {
		if items := h.needsPerson.Load(); items != nil {
			return slices.Clone(*items)
		}
	}
	return nil
}

// settleRunUsage puts the run's final usage on its exit entry (#136). The
// event loop accounts it against what the run's progress updates already
// added, so a usage that was already counted adds nothing. Worker only.
func settleRunUsage(ctx context.Context, exit *RunEntry) {
	h := runFrom(ctx)
	if h == nil || exit == nil {
		return
	}
	u := h.usage.Load()
	if u == nil {
		return
	}
	exit.InputTokens, exit.OutputTokens = u.input, u.output
	exit.TotalTokens = u.input + u.cached + u.output
	exit.CostUSD, exit.AgentSessionID = u.cost, u.session
	exit.CacheReadTokens, exit.CacheWriteTokens = u.cacheRead, u.cacheWrite
}

type runHandleKey struct{}

// RunRecord is what the event loop keeps about an issue's latest run (#127).
// It outlives the run's Running entry, which reconcile and stall detection
// delete before the run's own exit arrives, so the exit handler can still
// tell which run finished and what it was: its kind, its profile (a
// reviewer's chain step), and whether it was stopped. Event-loop state.
type RunRecord struct {
	ID          string
	Identifier  string
	Kind        string
	ProfileName string
	// Backend is the run's backend (the second-opinion reviewer check).
	Backend string
	// Stopped is set when reconcile or stall detection stopped the run: its
	// work was cut short, so a success exit that follows does not start a
	// review.
	Stopped bool
	// Exited is set once the run's own exit has been handled.
	Exited bool
	// RulesHash / RuleIDs name the rule set the run used (#157).
	RulesHash string
	RuleIDs   []string
	// Pack / PackLockHash name the pack the run's profile came from
	// (docs/design/packs.md §8); empty for a project profile.
	Pack         string
	PackLockHash string
	// PRLane is the PR lane whose run this is (#389), from the RunEntry;
	// empty for every other run. The run's exit ends the lane's run.
	PRLane string
}

// IsReviewer reports whether the recorded run was a reviewer.
func (r RunRecord) IsReviewer() bool { return r.Kind == "reviewer" }

// startRun gives a new Running entry its run identity, records it as the
// issue's latest run, and returns the worker context that carries it. Event
// loop only.
func (o *Orchestrator) startRun(ctx context.Context, state *State, entry *RunEntry) context.Context {
	h := &runHandle{id: generateRunID(), kind: entry.Kind, steer: make(chan agent.SteerMessage, steerInboxSize)}
	h.stallMs = o.resolveRunStallMs(entry.ProfileName, entry.Backend)
	// #157: the rules files are read again for every run, so an edit applies
	// to the next dispatch without a restart.
	h.rules = o.resolveRunRules(entry.ProfileName, entry.Backend)
	used := h.rules.Record()
	entry.RulesHash, entry.RuleIDs = used.Hash, used.IDs
	// #202: so are the memory files; the selection depends on the issue.
	h.memory = o.resolveRunMemory(entry, h.rules)
	entry.MemoryIDs = h.memory.IDs()
	entry.MemoryCandidateIDs, entry.MemorySearch = h.memory.Candidates, h.memory.Search
	// #218: the task-type playbook, chosen before the digest it is part of.
	// #251: a task's spec; its first run freezes the instructions.
	h.task, h.taskBlock = o.resolveRunTask(entry)
	if h.task.PlanFirst && playbookApplies(entry.Kind, o.isReviewerProfileName(entry.ProfileName), entry.AutomationID != "") {
		o.taskStartedWithoutPlanHold(state, entry.Issue.Identifier) // its first worker run
	}
	attachReviewContinuation(state, entry, h, o.isReviewerProfileName(entry.ProfileName))
	h.playbook = o.resolveRunPlaybook(state, entry, h.task.Playbook)
	entry.Playbook, entry.PlaybookSource = h.playbook.Name(), playbookSource(h.playbook)
	// The project brief: read from disk like the rules and memory, part
	// of the prompt version when present.
	h.knowledgeBrief = o.resolveRunKnowledge(entry)
	// Related work (manager.md §3): picked from the index's cache, never a
	// wait; part of the prompt version and the run's record when present.
	h.related = o.resolveRunRelated(state, entry)
	entry.RelatedIDs = h.related.IDs()
	// #186: the prompt version this run is dispatched with.
	// Packs (docs/design/packs.md §8): the pack the profile came from.
	// cfg.Packs is load-time (not a cfgMu field).
	if rp, ok := o.cfg.PackForProfile(entry.ProfileName); ok {
		entry.Pack, entry.PackLockHash, entry.PackOverridePermissions = rp.Ref(), rp.LockHash, rp.OverridePermissions
	}
	pc := o.runPromptComponents(entry, h.rules, h.memory, h.playbook.Playbook.Block(), h.taskBlock)
	pc.knowledge = h.knowledgeBrief
	pc.related = h.related.Text
	entry.PromptDigest, entry.PromptParts = pc.digest()
	// Approval integrity: what governs the run now, to compare at its exit;
	// a change since the previous dispatch is raised while runs are active.
	h.profile = entry.ProfileName
	h.policy = o.runPolicyFingerprint(entry.ProfileName)
	o.observeDispatchPolicy(state, entry, h.policy)
	if state != nil {
		if state.LatestRun == nil {
			state.LatestRun = map[string]RunRecord{}
		}
		state.LatestRun[entry.Issue.ID] = RunRecord{
			ID: h.id, Identifier: entry.Issue.Identifier, Kind: entry.Kind, ProfileName: entry.ProfileName,
			Backend: entry.Backend, RulesHash: used.Hash, RuleIDs: used.IDs,
			Pack: entry.Pack, PackLockHash: entry.PackLockHash, PRLane: entry.PRLane,
		}
		// #389: a lane's run is the lane's run in flight from here.
		notePRLaneRunStarted(state, entry.PRLane, h.id, entry.Issue.ID, entry.StartedAt)
		// #368: itervox runs on this issue: label transitions see it as managed.
		o.noteLabelManaged(state, entry, time.Now())
	}
	entry.RunID = h.id
	entry.SessionID = h.id
	entry.Phase = RunDispatched
	entry.run = h
	if state != nil { // #213
		o.emitFeed(state, FeedRunStarted, entry.Issue.Identifier, feedRunPayload(entry))
	}
	return context.WithValue(ctx, runHandleKey{}, h)
}

// runFrom returns the run a worker context belongs to, or nil when the worker
// was started without one (tests that call runWorker directly).
func runFrom(ctx context.Context) *runHandle {
	h, _ := ctx.Value(runHandleKey{}).(*runHandle)
	return h
}

// runIDFrom returns the ID of the run a worker context belongs to, or "".
func runIDFrom(ctx context.Context) string {
	if h := runFrom(ctx); h != nil {
		return h.id
	}
	return ""
}

// runIsReviewer reports whether a worker context belongs to a reviewer run.
func runIsReviewer(ctx context.Context) bool {
	h := runFrom(ctx)
	return h != nil && h.kind == "reviewer"
}

// reviewerKind is the RunEntry.Kind of a run that is, or is not, a reviewer.
func reviewerKind(reviewer bool) string {
	if reviewer {
		return "reviewer"
	}
	return ""
}

// reviewerProfileOf is the profile a run continuing rec runs as a reviewer,
// "" when rec was not a reviewer (#127).
func reviewerProfileOf(rec RunRecord) string {
	if rec.IsReviewer() {
		return rec.ProfileName
	}
	return ""
}

// retryAs makes the issue's pending retry re-run a reviewer under
// reviewerProfile (#127). No-op for "" or when no retry is pending.
func retryAs(state State, issueID, reviewerProfile string) {
	if r := state.RetryAttempts[issueID]; r != nil && reviewerProfile != "" {
		r.ReviewerProfile = reviewerProfile
	}
}

// beforeExitKey carries the cleanup a worker must finish before it sends
// its exit (withBeforeExit).
type beforeExitKey struct{}

// withBeforeExit returns ctx carrying fn, which deliverExit runs before the
// worker's exit event is sent: the event loop may start the next run on
// the same worktree (a reviewer) or clear it the moment it handles the
// exit, so what this run put in the worktree must be gone by then. fn must
// be safe to call more than once (the worker also defers it for paths that
// end without an exit). An fn already on ctx runs after the new one.
func withBeforeExit(ctx context.Context, fn func()) context.Context {
	if prev, ok := ctx.Value(beforeExitKey{}).(func()); ok && prev != nil {
		next := fn
		fn = func() { next(); prev() }
	}
	return context.WithValue(ctx, beforeExitKey{}, fn)
}

// runBeforeExit runs the cleanup withBeforeExit put on ctx, if any. Worker
// goroutine.
func runBeforeExit(ctx context.Context) {
	if fn, ok := ctx.Value(beforeExitKey{}).(func()); ok && fn != nil {
		fn()
	}
}

// markFinishing reports that the worker's run has started to finish. Safe to
// call from the worker goroutine; a no-op without a run.
func markFinishing(ctx context.Context) {
	if h := runFrom(ctx); h != nil {
		h.finishing.Store(true)
	}
}

// observeFinishing reports whether the run is finishing, folding a report from
// its worker into Phase. Event loop only.
func (e *RunEntry) observeFinishing() bool {
	if e.Phase != RunFinishing && e.run != nil && e.run.finishing.Load() {
		e.Phase = RunFinishing
	}
	return e.Phase == RunFinishing
}

// isStaleFor reports whether an event naming runID belongs to a run other than
// this one. An empty ID on either side matches (entries and events built by
// hand in tests carry none).
func (e *RunEntry) isStaleFor(runID string) bool {
	return runID != "" && e.RunID != "" && e.RunID != runID
}

// supersededRun reports whether exit ev belongs to a run other than the
// issue's current one, and names that current run. The current run is the
// live Running entry when there is one, else the issue's latest dispatched
// run: a replacement that has already exited (and left a retry or a pending
// review behind) must not be overwritten by the late exit of the run it
// replaced. Events and entries without a run ID match (tests).
func supersededRun(state State, live *RunEntry, ev OrchestratorEvent) (string, bool) {
	if live != nil {
		return live.RunID, live.isStaleFor(ev.RunID)
	}
	latest := state.LatestRun[ev.IssueID].ID
	return latest, ev.RunID != "" && latest != "" && latest != ev.RunID
}

// finishedRun identifies the run exit ev belongs to (#127): the live Running
// entry when there is one, else the issue's run record. supersededRun has
// already settled that the record, when it carries an ID, is this run. ok is
// false when neither is known (an exit built by hand in a test).
func finishedRun(state State, live *RunEntry, ev OrchestratorEvent) (RunRecord, bool) {
	rec, recorded := state.LatestRun[ev.IssueID]
	if recorded && ev.RunID != "" && rec.ID != "" && rec.ID != ev.RunID {
		recorded = false
	}
	if live != nil {
		return RunRecord{
			ID: live.RunID, Identifier: live.Issue.Identifier, Kind: live.Kind, ProfileName: live.ProfileName,
			Backend: live.Backend, Stopped: recorded && rec.Stopped, Exited: recorded && rec.Exited,
			RulesHash: live.RulesHash, RuleIDs: live.RuleIDs, PRLane: live.PRLane,
		}, true
	}
	return rec, recorded
}

// markRunStopped records that reconcile or stall detection stopped the
// issue's current run, whose Running entry it is about to delete.
func markRunStopped(state State, issueID, runID string) {
	if rec, ok := state.LatestRun[issueID]; ok && (runID == "" || rec.ID == runID) {
		rec.Stopped = true
		state.LatestRun[issueID] = rec
	}
}

// markRunExited records that the run's own exit has been handled.
func markRunExited(state State, issueID, runID string) {
	if rec, ok := state.LatestRun[issueID]; ok && (runID == "" || rec.ID == runID) {
		rec.Exited = true
		state.LatestRun[issueID] = rec
	}
}

// handleStaleExit settles the exit of a run that is no longer its issue's
// current run (#125): reconcile or stall detection stopped it and the issue
// was dispatched again before its exit arrived. The stopper already released
// the claim and scheduled any retry, so the exit changes no state; a stall is
// still recorded in history, which its own exit would otherwise do.
func (o *Orchestrator) handleStaleExit(ev OrchestratorEvent, currentRunID string) {
	reason := TerminalReason("")
	if ev.RunEntry != nil {
		reason = ev.RunEntry.TerminalReason
	}
	slog.Info("orchestrator: ignoring the exit of a superseded run",
		"issue_id", ev.IssueID, "run_id", ev.RunID, "current_run_id", currentRunID, "reason", reason)
	if reason == TerminalStalled {
		o.recordHistory(ev.RunEntry, ev.RunEntry.Issue, time.Now(), "stalled")
	}
}
