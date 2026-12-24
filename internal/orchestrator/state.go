package orchestrator

import (
	"context"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/extsessions"
	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/sysmon"
)

// EventType identifies the kind of OrchestratorEvent.
type EventType string

// OrchestratorEvent type constants sent over the events channel.
const (
	EventWorkerExited    EventType = "WorkerExited"
	EventWorkerUpdate    EventType = "WorkerUpdate"
	EventForceReanalyze  EventType = "ForceReanalyze"
	EventResumeIssue     EventType = "ResumeIssue"
	EventTerminatePaused EventType = "TerminatePaused"
	// EventDiscardComplete is sent by the UpdateIssueState goroutine (spawned by
	// EventTerminatePaused) once the label transition is confirmed. Until this
	// event is processed, the issue stays in DiscardingIdentifiers which blocks
	// dispatch — preventing the TUI's background TriggerPoll from re-picking the
	// issue before the "In Progress" label has been removed.
	EventDiscardComplete EventType = "DiscardComplete"
	// EventTerminateRunning is sent by TerminateIssue when the target issue has
	// a live worker. Processing it inside the event loop linearises the terminate
	// with EventWorkerExited, closing the TOCTOU window where a natural worker
	// exit races with a user-initiated cancel (GO-R5-3).
	EventTerminateRunning EventType = "TerminateRunning"
	// EventCancelRetry is sent by CancelIssue when the target issue is in the
	// retry queue (no live worker). The event loop removes the retry entry,
	// releases the claim, and moves the issue to PausedIdentifiers.
	EventCancelRetry EventType = "CancelRetry"
	// EventProvideInput is sent by ProvideInput when the user provides a message
	// for an input-required issue. The event loop removes the entry from
	// InputRequiredIssues and dispatches a resumed worker.
	EventProvideInput EventType = "ProvideInput"
	// EventDismissInput is sent by DismissInput when the user dismisses an
	// input-required issue without providing input. Moves to PausedIdentifiers.
	EventDismissInput EventType = "DismissInput"
	// EventDispatchReviewer is sent by DispatchReviewer (manual trigger) to
	// dispatch a reviewer worker through the event loop so state mutations
	// happen in the single event-loop goroutine.
	EventDispatchReviewer EventType = "DispatchReviewer"
	// EventDispatchAutomation is sent by cron automations to dispatch a helper
	// worker through the event loop using a selected profile plus extra
	// automation instructions.
	EventDispatchAutomation EventType = "DispatchAutomation"
	// EventIssueStatusChanged records a tracker state transition observed from
	// a goroutine or HTTP handler. The event loop owns the status ledger.
	EventIssueStatusChanged EventType = "IssueStatusChanged"
	// EventDependencyAuditRefreshed carries the result of one off-loop
	// dependency-refresh batch. The worker performs tracker I/O only; every
	// State mutation happens in the event loop when this event is handled.
	EventDependencyAuditRefreshed EventType = "DependencyAuditRefreshed"
	// EventSetDepsOverride is sent by SetDepsOverride when an operator
	// dismisses (or restores) an LLM-inferred dependency edge's gating effect
	// on a target identifier. The event loop mutates state.DepsOverrides and
	// recomputes that identifier's InferredDeps entries in place so the
	// dispatch guard sees the effect on the very next snapshot, without
	// waiting for the next tick's ReconcileInferredDeps pass.
	// unified-dependency-graph Task 6.
	EventSetDepsOverride EventType = "SetDepsOverride"
	// EventFailureRecorded carries one RecentFailures entry from an off-loop
	// producer (outbox flusher, ledger writer, recovered panic, web client
	// error report). Sent non-blocking via RecordFailure; a dropped event is
	// counted, never re-sent. The loop appends it (CORE-046).
	EventFailureRecorded EventType = "FailureRecorded"
	// EventDrain is sent by RequestDrain (CORE-057) when the daemon begins a
	// graceful drain for shutdown or a WORKFLOW.md reload. The loop sets
	// State.Draining; from then on nothing new is admitted while in-flight
	// workers run to completion.
	EventDrain EventType = "Drain"
	// EventAckFailures records an operator acknowledgement of an issue's
	// worker failures up to a time (CORE-175).
	EventAckFailures EventType = "AckFailures"
	// EventDispatchCronBatch carries one tick of a cron automation whose
	// filter.limit is set (#176). The loop picks the next `limit` issues
	// from the rule's rotation cursor and dispatches them, so the selection
	// and the cursor advance happen together in the event loop.
	EventDispatchCronBatch EventType = "DispatchCronBatch"
	// EventDeferStateMove is sent by DeferAgentStateMove (#177): an agent's
	// move of its issue, which the loop defers while a worker runs on the
	// issue that reconciliation would stop for it. The loop answers on the
	// event's reply channel.
	EventDeferStateMove EventType = "DeferStateMove"
	// EventDeferredStateMoveSettled carries the outcome of one deferred-move
	// apply (#177) from its tracker-write goroutine.
	EventDeferredStateMoveSettled EventType = "DeferredStateMoveSettled"
	// EventTrackerPolled carries the result of one off-loop tracker poll
	// (#187): the running issues' states, the candidate list and the
	// input-required reply reads. The poll goroutine does tracker I/O only;
	// the loop applies the result with the state it has when the event
	// arrives.
	EventTrackerPolled EventType = "TrackerPolled"
	// EventClaimChecked carries the off-loop #116 claim reads of one batch of
	// dispatch picks (#187). The loop re-checks eligibility and starts the
	// issues the tracker still admits.
	EventClaimChecked EventType = "ClaimChecked"
	// EventReviewContinue queues (or drops) an operator review for the
	// issue's next worker run; the loop answers on the request's reply
	// channel.
	EventReviewContinue EventType = "ReviewContinue"
	// EventReviewContinueDelivered reports that a run wrote its operator
	// review into the issue's handoff dir.
	EventReviewContinueDelivered EventType = "ReviewContinueDelivered"
)

// OrchestratorEvent is sent over the event channel to the orchestrator loop.
type OrchestratorEvent struct { //nolint:revive
	Type    EventType
	IssueID string // tracker UUID (e.g. "abc123"); used by WorkerExited/Update events
	// RunID names the run a WorkerExited/WorkerUpdate event belongs to
	// (#125). The loop applies it only while that run is the issue's current
	// one; empty (tests driving the loop by hand) matches any run.
	RunID              string
	Identifier         string // human identifier (e.g. "ENG-1"); used by ForceReanalyze events
	RunEntry           *RunEntry
	RetryEntry         *RetryEntry
	Error              error
	Message            string                   // user-provided text for EventProvideInput
	ReviewerProfile    string                   // profile name for EventDispatchReviewer
	InputRequiredEntry *InputRequiredEntry      // used by TerminalInputRequired
	Issue              *domain.Issue            // used by EventDispatchAutomation
	Automation         *AutomationDispatch      // used by EventDispatchAutomation
	CronBatch          *CronAutomationBatch     // used by EventDispatchCronBatch
	StatusChange       *IssueStatusChange       // used by EventIssueStatusChanged
	DependencyRefresh  *DependencyRefreshResult // used by EventDependencyAuditRefreshed
	TrackerPoll        *trackerPollResult       // used by EventTrackerPolled (#187)
	ClaimBatch         *claimBatchResult        // used by EventClaimChecked (#187)
	Enabled            bool                     // true = set override, false = clear; used by EventSetDepsOverride
	Failure            *FailureRecord           // used by EventFailureRecorded
	// Limit is the vendor limit signal of a failed turn (CORE-050/051):
	// set on TerminalRateLimited, and on TerminalFailed when the turn saw an
	// advisory throttle whose vendor delay the retry should honour.
	Limit *agent.LimitSignal
	// AckUpTo is the acknowledged-up-to time of an EventAckFailures.
	AckUpTo time.Time
	// DiscardGen identifies the discard operation an EventDiscardComplete
	// finishes (CORE-109); it must match the marker's Gen to clear it.
	DiscardGen uint64
	// SessionMessage is the operator message of an EventSessionMessage
	// (#178); Identifier then holds the session key it was addressed to.
	SessionMessage *SessionMessage
	// SessionDelivery reports delivered messages (EventSessionMessageDelivered).
	SessionDelivery *SessionDelivery
	// MemoryUse reports the memory a run's prompt carried (EventMemoryUsed,
	// #202).
	MemoryUse *MemoryUse
	// Lesson reports a lesson-drafting goroutine's result
	// (EventLessonDrafted, #203).
	Lesson *LessonReport
	// Reverts reports a reverted-PR scan (EventRevertsScanned, #217).
	Reverts *RevertScanReport
	// Knowledge reports a project brief refresh (EventKnowledgeRefreshed).
	Knowledge *KnowledgeReport
	// PROutcome is an observed PR state (EventPROutcome).
	PROutcome *PROutcomeReport
	// ExternalScan is a discovery pass (EventExternalSessionsDiscovered).
	ExternalScan *ExternalScan
	// Tmux is the payload of the tmux session events (#178).
	Tmux *TmuxSessionEvent
	// DeferredMove is the move of an EventDeferStateMove or
	// EventDeferredStateMoveSettled (#177).
	DeferredMove *DeferredStateMove
	// FromAgent marks an EventProvideInput sent by an agent through the
	// token-gated agent-actions route: it never answers a guardrail
	// approval (#204).
	FromAgent bool
	// Via names the human reply channel of an EventProvideInput when it is
	// not the dashboard ("slack", #230); empty means the dashboard.
	Via string
	// Actor names who sent an EventProvideInput / EventDismissInput (the
	// API principal, FeedPayload.Actor); empty when unknown.
	Actor string
	// NeedsPersonKey is the item an EventAnswerNeedsPerson answers (#387).
	NeedsPersonKey string
	// guardrail is the payload of EventGuardrailApproval (#204).
	guardrail *guardrailApprovalEvent
	// guardrailLane is the payload of EventGuardrailLane (guardrails.lanes).
	guardrailLane *guardrailLaneEvent
	// mergeLane is the payload of EventMergeLaneCheck (guardrails.lanes).
	mergeLane *mergeLaneQuery
	// stackSplit is the payload of EventStackSplit (guardrails.lanes.split).
	stackSplit *StackSplitRecord
	// deferReply receives the loop's decision on an EventDeferStateMove.
	deferReply chan bool
	// feed is the payload of EventFeedRecorded (#213).
	feed *FeedEvent
	// suggestion is the payload of EventInputSuggested (a drafted answer).
	suggestion *InputSuggestion
	// policyFiles is the payload of EventPolicyFilesChanged.
	policyFiles []string
	// runContext is the payload of EventRunContext (#215).
	runContext *runContextUpdate
	// dispatchPause is the payload of EventSetDispatchPause (#213).
	dispatchPause *dispatchPauseRequest
	// deferFromState is the tracker state a deferred-move apply observed.
	deferFromState string
	// labelRead and labelSettle are the payloads of EventLabelWatchRead and
	// EventLabelTransitionSettled (#368).
	labelRead   *labelWatchRead
	labelSettle *labelSettle
	// reviewContinue is the payload of EventReviewContinue.
	reviewContinue *reviewContinueRequest
	planApproval   *planApprovalUpdate // EventPlanApproval
	planFirst      *planFirstUpdate    // EventTaskPlanFirst
	splitHold      *splitHoldUpdate    // EventSplitHold (#388)
	// reviewDelivered is the payload of EventReviewContinueDelivered.
	reviewDelivered *reviewDelivery
}

// DiscardMarker is one State.DiscardingIdentifiers entry (CORE-109): the
// generation of the discard operation that set it and when it was set.
type DiscardMarker struct {
	Gen uint64
	At  time.Time
}

// TerminalReason classifies why a worker stopped.
type TerminalReason string

// Terminal reason constants for RunEntry.TerminalReason.
const (
	TerminalSucceeded                TerminalReason = "succeeded"
	TerminalFailed                   TerminalReason = "failed"
	TerminalCanceledByReconciliation TerminalReason = "canceled_by_reconciliation"
	// TerminalStalled is used when a worker is killed by stall detection.
	// Claim and retry management are handled inline by ReconcileStalls; the
	// event loop only records history when it sees this reason.
	TerminalStalled TerminalReason = "stalled"
	// TerminalInputRequired is used when the agent signals it needs human input
	// (permission prompt, missing API key, etc.). The issue is moved to the
	// InputRequiredIssues queue instead of being retried or marked as succeeded.
	TerminalInputRequired TerminalReason = "input_required"
	// TerminalRateLimited is used when a failed turn carries a quota limit
	// signal (agent.LimitSignal.Terminal, CORE-050): the backend cannot serve
	// the issue again before the limit resets. The event loop evaluates the
	// rate_limited fallback immediately, without consuming a retry, and falls
	// through to the normal failed path when no fallback is eligible
	// (CORE-051).
	TerminalRateLimited TerminalReason = "rate_limited"
	// TerminalStackUnavailable is used when a dependent was admitted because
	// its only blocker is in review (dependencies.stacked_prs) but its
	// worktree could not be stacked on the blocker's branch: running it on
	// base_branch would build on code the blocker has not landed yet. No
	// agent ran; the event loop records the miss in State.StackUnavailable
	// so the issue waits for the blocker like any other.
	TerminalStackUnavailable TerminalReason = "stack_unavailable"
	// TerminalBranchInUse is used when the issue's worktree could not be
	// created because its branch is checked out in another worktree (#193).
	// Deterministic: no agent ran and a retry would fail the same way, so the
	// event loop records State.BranchInUseHolds (ineligible reason
	// branch_in_use) instead of scheduling a retry.
	TerminalBranchInUse TerminalReason = "branch_in_use"
)

// Pause reasons recorded in State.PauseReasons (issue #42-F).
//
// The distinction that motivated these: PauseReasonTransitionFailed is a
// TRANSIENT infrastructure failure — the agent's work succeeded and only the
// tracker write did not — whereas PauseReasonUserCancelled is a deliberate
// human decision. Both used to be recorded identically, so an operator could
// not tell which pauses were safe to resume in bulk, and a transition failure
// sat waiting on a human who had no way to know it was waiting.
const (
	// PauseReasonUserCancelled — a human cancelled the run or its retry.
	PauseReasonUserCancelled = "user_cancelled"
	// PauseReasonUserDismissedInput — a human dismissed an input-required
	// prompt without answering it.
	PauseReasonUserDismissedInput = "user_dismissed_input"
	// PauseReasonRetriesExhausted — retries ran out and no failed_state is
	// configured to move the issue to.
	PauseReasonRetriesExhausted = "retries_exhausted"
	// PauseReasonTransitionFailed — the agent finished successfully but the
	// completion-state tracker write failed after its retries. Distinct from
	// user_cancelled precisely because it is recoverable: the work is done.
	PauseReasonTransitionFailed = "transition_failed"
	// PauseReasonBudgetExceeded: the issue reached agent.budget (#136); it
	// runs again once the budget is raised and it is resumed.
	PauseReasonBudgetExceeded = "budget_exceeded"
	// PauseReasonHalted: the daemon's halt cancelled the run (#375); it runs
	// again once the halt is over and it is resumed.
	PauseReasonHalted = "halted"
)

// ResumeContext, when non-nil, configures a worker to continue an existing
// agent session via --resume instead of starting a fresh one. It unifies two
// resume flows that used to be handled separately:
//
//   - Pause/resume: SessionID set, UserMessage empty. The worker re-renders
//     the WORKFLOW.md prompt normally; the agent picks up where it left off.
//   - Input-required resume: SessionID set, UserMessage set to the user's
//     reply. The worker substitutes UserMessage for the rendered prompt, caps
//     the run at a single turn, and skips PR detection (the worktree and
//     branch already exist from the original dispatch).
//
// When nil, the worker performs a normal fresh dispatch.
type ResumeContext struct {
	SessionID    string // agent session ID for --resume <id>
	UserMessage  string // latest human reply
	InputContext string // the agent question/request that prompted the reply
}

// InputRequiredEntry holds context for an issue whose agent is blocked waiting
// for human input. Stored in State.InputRequiredIssues until the user provides
// input (via ProvideInput) or dismisses it (via DismissInput).
type InputRequiredEntry struct {
	IssueID     string
	Identifier  string
	SessionID   string // for --resume
	Context     string // what the agent was waiting for (from FailureText/ResultText)
	BranchName  string // actual branch/worktree checkout to reuse on resume
	Backend     string // which runner was used
	Command     string // agent command (for resume on same runner)
	WorkerHost  string // SSH host (for resume on same host)
	ProfileName string // active profile
	Reviewer    bool   // the waiting run is a reviewer (#127)
	// ProjectSlug is the tracker project of the issue (domain.Issue's
	// ProjectSlug: a Linear project), recorded with the answer in the
	// answers log so a fact the manager keeps citing finds its project's
	// brief (docs/design/manager.md §5). Empty when the issue has none.
	ProjectSlug string
	// FaultCause (#390) is set when the hold is not the run's own failure:
	// "base_red" for a verify check that fails the same way on the merge
	// base. Such a hold starts no input_required automation (a fix run
	// would chase a failure the run did not cause). Persisted.
	FaultCause string
	// RunID is the run that asked (the run its input_required feed event
	// names): a Slack reply binds to it, whatever ran on the issue since
	// (an input_required helper). Empty for a question rehydrated from the
	// tracker.
	RunID string
	// QuestionCommentKey is the idempotency key the agent's question was (or
	// will be) posted under. It identifies the question BEFORE delivery: on
	// Linear it is the comment's id, on GitHub a hidden body marker. When set
	// it is authoritative — reply detection never falls back to the legacy
	// id/prefix match, because that could pick up a previous round's question.
	QuestionCommentKey string
	QuestionCommentID  string // exact tracker comment ID for the agent question
	QuestionAuthorID   string // exact tracker author ID for the agent question
	QuestionAuthorName string // display author for the agent question
	QueuedAt           time.Time
	// LastReplyCheckAt is when checkTrackerReplies last spent a
	// FetchIssueDetail on this entry. It orders the per-tick budget
	// least-recently-checked first, so every entry is still reached in
	// bounded time no matter how large the backlog grows. Zero means never
	// checked, which sorts first.
	LastReplyCheckAt time.Time
	// QuestionStuckWarned records that the Warn for a degraded, undelivered
	// question has been logged, so it fires once per entry rather than on
	// every tick (CORE-123). Event-loop owned; session-scoped.
	QuestionStuckWarned bool
	// GuardrailApprovalID marks an entry that asks a human to approve a
	// command a running agent is blocked on (#204): the run keeps going, a
	// reply decides the request instead of resuming a session, and the
	// entry is never persisted (it dies with the run).
	GuardrailApprovalID string
	// GuardrailLanePaths are the changed files that hold a push for this
	// approval (guardrails.lanes.human), at most guardrails.MaxLanePathsSent;
	// GuardrailLanePathsTotal how many there were. Empty for an
	// approval_commands command.
	GuardrailLanePaths      []string
	GuardrailLanePathsTotal int
	// GuardrailLaneReasons say why the push needs a person, with file and
	// line (audit findings, the lane pattern each path matched), at most
	// guardrails.MaxLaneReasons, sanitized; GuardrailLaneReasonsTotal how
	// many there were.
	GuardrailLaneReasons      []guardrails.LaneReason
	GuardrailLaneReasonsTotal int
	// GuardrailLaneReasonsUnavailable: the daemon could not recompute the
	// held push's reasons (its question says so; only paths are shown).
	GuardrailLaneReasonsUnavailable bool
	// Suggestion is a drafted answer for a person to send (suggest_input,
	// docs/design/manager.md §4.4): never on a guardrail approval, at most
	// one per question, persisted with the entry, gone with it.
	Suggestion *InputSuggestion
}

// PendingInputResumeEntry holds a user reply that has been accepted but not
// yet durably consumed by a resumed worker turn. This state is persisted so a
// daemon restart between "reply accepted" and "resumed worker produced output"
// can continue the same agent session and host/backend selection.
type PendingInputResumeEntry struct {
	IssueID     string
	Identifier  string
	SessionID   string
	Context     string
	UserMessage string
	BranchName  string
	Backend     string
	Command     string
	WorkerHost  string
	ProfileName string
	Reviewer    bool // the resumed run is a reviewer (#127)
	// QuestionCommentKey is the idempotency key the agent's question was (or
	// will be) posted under. It identifies the question BEFORE delivery: on
	// Linear it is the comment's id, on GitHub a hidden body marker. When set
	// it is authoritative — reply detection never falls back to the legacy
	// id/prefix match, because that could pick up a previous round's question.
	QuestionCommentKey string
	QuestionCommentID  string
	QuestionAuthorID   string
	QuestionAuthorName string
	QueuedAt           time.Time
	// LastResumeAttemptAt is when processPendingInputResumes last spent a
	// FetchIssueDetail on this entry. It orders the per-tick fetch budget
	// least-recently-attempted first: without it the loop re-spent the whole
	// budget on the same lexically-first entries every tick, so one
	// permanently unfetchable issue starved every entry behind it forever.
	// Zero means never attempted, which sorts first.
	LastResumeAttemptAt time.Time
}

// RunEntry tracks a live agent worker goroutine.
type RunEntry struct {
	Issue domain.Issue
	// RunID identifies this run (#125). Assigned at dispatch, carried on
	// every event the run's worker sends, and doubles as the run's log
	// SessionID. The loop applies an exit or update only to the run it names.
	RunID string
	// Phase is where the run is in its lifecycle. Event-loop state: the
	// worker reports "finishing" through its run handle, and the loop folds
	// that report in (see observeFinishing).
	Phase RunPhase
	// run is the handle shared with this run's worker. Nil for entries built
	// by hand (tests) and in snapshot copies.
	run *runHandle
	// Checks are the gate outcomes the run's worker has recorded so far
	// (evidence report). Only snapshot copies set it, from the handle, since
	// they carry no handle; the live entry reads them with runChecksOf. The
	// record is replaced, never changed in place, so copies share it.
	Checks *RunChecks
	// SessionID is the per-run log session ID generated by the orchestrator.
	// Used purely for log correlation in the Timeline. NOT the agent's session
	// ID — see AgentSessionID for that.
	SessionID string
	// AgentSessionID is the real session ID assigned by the agent backend
	// (Claude Code or Codex) that can be used with --resume / `exec resume`
	// to continue the same conversation. Empty until the first turn completes
	// and the agent reports its session ID.
	AgentSessionID string
	WorkerHost     string // SSH host used for this worker, empty = local
	Backend        string // e.g. "claude", "codex", or "" when unknown
	// Pool is the run's quota pool (agent.profiles.<name>.pool), fixed at
	// dispatch; "" for the backend's own quota. With Backend and WorkerHost
	// it names the run's circuit breaker (BackendHealthKey). The runner is
	// selected by Backend alone.
	Pool        string
	ProfileName string // resolved agent profile name, empty = default
	Kind        string // "worker" (default) | "reviewer" | "automation"
	// Isolation names the sandbox the run's agent runs in ("bubblewrap",
	// "landlock", "sandbox-exec"; #258), empty when it runs unsandboxed.
	// Reported by the worker once it resolved the sandbox.
	Isolation string
	// AutomationID is the rule ID that dispatched this run; empty for
	// manually dispatched runs. Set once at dispatch and never mutated.
	AutomationID string
	// TriggerType is the automation trigger ("cron", "input_required",
	// "run_failed", "test"). Empty for manual runs.
	TriggerType string
	// PRLane is the PR lane (#389, State.PRLanes key) whose run this is;
	// empty for every other run. Set once at dispatch from the
	// AutomationDispatch and never mutated.
	PRLane string
	// CommentCount counts comment-action invocations recorded for this
	// run; surfaced on the issue card (T-6).
	CommentCount int
	// PendingInputResume is true while this run is consuming a locally
	// persisted human reply from PendingInputResumes. The event loop uses it to
	// clear the pending-resume record only after the resumed run has actually
	// started producing output or has exited.
	PendingInputResume bool
	BranchName         string // actual resolved branch used for the worktree (may differ from issue.BranchName when a PR branch was used)
	PRURL              string // URL of the PR created or continued during this run (empty if none)
	// PRDaemonHead is the head branch of PRURL when the daemon itself
	// opened it in this run (a stack split's top, `itervox run`'s PR, push:
	// daemon's PR) on the branch it derives for the issue
	// (itervox/<identifier>); "" for a PR an agent opened, one found in
	// the issue's text, or one on any other branch (#398: only such a PR
	// proves an issue's ownership for merge_pr).
	PRDaemonHead string
	// HeadSHA is the PR branch head on the remote when the run exited (#173),
	// set on a success exit that carries PRURL and, with pr_lanes configured,
	// on every exit of a run that had a worktree branch (#389); empty when
	// unknown.
	HeadSHA string
	// NeedsPerson are the needs-person items (#387) the run's output raised
	// with the run-output marker (kinds as needs_person.kinds records them,
	// text redacted). Only exits carry them; the event loop raises each as
	// a NeedsPersonItem.
	NeedsPerson []agent.NeedsPersonMarker
	// HeadPRURL, StartHeadSHA and OwnHeads (#389, set with HeadSHA by the
	// worker on every exit, whatever its outcome, of a run that had a
	// worktree branch, when pr_lanes are configured): the pull request the
	// run continued ("" when it found none at its start), the branch head on
	// the remote before the run's first turn, and the commits the run made on
	// its worktree's branch (first parent, newest first, at most
	// maxRunOwnHeads). Only exits carry them; only the PR lanes read them.
	HeadPRURL      string
	StartHeadSHA   string
	OwnHeads       []string
	TerminalReason TerminalReason
	// FaultClass / FaultCause classify a failed run (#390, fault.go): set by
	// the exit handler (classifyExit), or by the worker on an exit it
	// measured itself (the verify gate's base rerun). Only the class and
	// cause, never the error text.
	FaultClass FaultClass
	FaultCause string
	// FaultTyped: the class rests on typed evidence (Fault.Typed); never
	// recorded on history.
	FaultTyped   bool
	LastEventAt  *time.Time // when last EventWorkerUpdate was received
	LastMessage  string
	InputTokens  int
	OutputTokens int
	TotalTokens  int
	// CacheReadTokens / CacheWriteTokens are the run's prompt-cache tokens
	// (cached input read, Claude cache creation), settled on the exit entry
	// by settleRunUsage and kept on the history entry. Not in TotalTokens.
	CacheReadTokens  int
	CacheWriteTokens int
	TurnCount        int
	RetryAttempt     *int
	StartedAt        time.Time
	WorkerCancel     context.CancelFunc
	// CostUSD is the latest session-cumulative estimated cost reported by the
	// run's result events (Claude total_cost_usd, CORE-091); nil when unknown.
	CostUSD *float64
	// RulesHash and RuleIDs name the rule set this run was given (#157):
	// the hash of the rules' content and their ids in prompt order. Set
	// once at dispatch (startRun) and never mutated; empty when no rule
	// applied. RuleIDs is shared with snapshot copies: it is immutable.
	RulesHash string
	RuleIDs   []string
	// MemoryIDs are the ids of the memory entries in this run's `## Memory`
	// block (#202), in block order. Set once at dispatch (startRun) and
	// never mutated; shared with snapshot copies like RuleIDs.
	MemoryIDs []string
	// MemoryCandidateIDs are the ids memory selection ranked for this run
	// (active, in scope; pinned first, at most 100), so outcomes can compare
	// what memory could have given a run with what it did (MemoryIDs).
	// MemorySearch is how they were ranked: "bm25" or "hybrid". Set once at
	// dispatch (startRun) and never mutated; shared like MemoryIDs.
	MemoryCandidateIDs []string
	MemorySearch       string
	// RelatedIDs are the identifiers of the issues in this run's `## Related
	// work` block (docs/design/manager.md §3), in block order. Set once at
	// dispatch (startRun) and never mutated; shared with snapshot copies
	// like MemoryIDs.
	RelatedIDs []string
	// PromptDigest / PromptParts identify the prompt version the run was
	// dispatched with (#186): SHA-256 over SOUL.md, INSTRUCTIONS.md, the
	// resolved rules, the memory block (#202) and the prompt template (see
	// run_provenance.go). Set
	// once at dispatch (startRun) and never mutated. Hashes only.
	PromptDigest string
	PromptParts  PromptParts
	// Playbook / PlaybookSource name the task-type playbook the run was
	// dispatched with (#218) and how it was chosen ("override", "label",
	// "keyword"); empty when it had none. Set once at dispatch (startRun).
	Playbook       string
	PlaybookSource string
	// Pack / PackLockHash name the enabled pack the run's profile came from
	// ("publisher/name@version") and the lock hash of its files
	// (docs/design/packs.md §8); PackOverridePermissions is set when the
	// local layer let project settings loosen that pack's envelope. Set
	// once at dispatch (startRun); empty for a project profile.
	Pack                    string
	PackLockHash            string
	PackOverridePermissions bool
	// Steers are the operator messages delivered to this run (#186), redacted
	// and bounded (maxRunSteers, maxRunSteerBytes); SteersDropped counts the
	// older ones the bound let go. Appended by the event loop on
	// EventSessionMessageDelivered (replacing the slice); snapshots deep-copy
	// it (copyRunningMap).
	Steers        []RunSteer
	SteersDropped int
	// PolicyChanged names the governing files and config keys that changed
	// while the run ran (policy_fingerprint.go): computed by the worker at
	// its exit, set once by the exit handler. Names only. Never written
	// through.
	PolicyChanged []string
	// ReviewerBlockReason is set on a read-only reviewer's exit when its
	// verdict must count as a block whatever the verdict file says (it
	// changed the branch, or its baseline is unknown). Worker-computed,
	// read by the exit handler (applyReviewerBlock).
	ReviewerBlockReason string
	// ContinuedFromReview marks a worker run that was given an operator
	// review queued while no run was live; ReviewComments counts its line
	// comments. Set once at dispatch (startRun).
	ContinuedFromReview bool
	ReviewComments      int
	// NoTrackerMove marks a run started for such a review without a
	// tracker move: reconciliation does not stop it for being outside the
	// active states. Set once at dispatch (startRun).
	NoTrackerMove bool
	// totalsInput/totalsOutput/totalsCounted record what this run has
	// already contributed to State.Totals (CORE-091). Unexported: event-loop
	// bookkeeping, not part of the snapshot.
	totalsInput   int
	totalsOutput  int
	totalsCounted bool
	// reviewVerdict is the verdict a finished reviewer recorded (#201),
	// copied onto its CompletedRun. Event-loop bookkeeping.
	reviewVerdict string
}

// CompletedRun is a snapshot of a finished worker session, kept in the history ring buffer.
type CompletedRun struct {
	Identifier   string
	Title        string
	StartedAt    time.Time
	FinishedAt   time.Time
	ElapsedMs    int64
	TurnCount    int
	TotalTokens  int
	InputTokens  int
	OutputTokens int
	Status       string // "succeeded" | "failed" | "cancelled" | "stalled" | "input_required"
	WorkerHost   string
	Backend      string
	ProfileName  string `json:"profileName,omitempty"`
	SessionID    string
	// ProjectKey scopes this run to a specific project so that a shared
	// history file does not leak runs across projects. Format: "<kind>:<slug>".
	// Empty string means "unscoped" (legacy entries written before this field
	// was added); these are retained so existing history is not silently dropped.
	Kind         string // "worker" (default) | "reviewer" | "automation"
	ProjectKey   string
	AppSessionID string // daemon-invocation grouping key; empty for legacy entries
	// AutomationID / TriggerType propagate the automation context onto
	// completed runs so dashboards can attribute history to a specific
	// rule. Empty for manual runs.
	AutomationID string `json:"automationID,omitempty"`
	TriggerType  string `json:"triggerType,omitempty"`
	// CommentCount captures how many comment actions the run posted.
	CommentCount int `json:"commentCount,omitempty"`
	// RulesHash / RuleIDs name the rule set the run used (#157); empty when
	// no rule applied.
	RulesHash string   `json:"rulesHash,omitempty"`
	RuleIDs   []string `json:"ruleIDs,omitempty"`
	// MemoryIDs are the memory entries the run's prompt carried (#202);
	// empty when it had none.
	MemoryIDs []string `json:"memoryIDs,omitempty"`
	// MemoryCandidateIDs / MemorySearch are what memory selection ranked
	// for the run and how (see RunEntry); empty when memory was off.
	MemoryCandidateIDs []string `json:"memoryCandidateIDs,omitempty"`
	MemorySearch       string   `json:"memorySearch,omitempty"`
	// RelatedIDs are the issues the run's `## Related work` block listed
	// (docs/design/manager.md §3); empty when it had none.
	RelatedIDs []string `json:"relatedIDs,omitempty"`
	// RunID is the run's ID (#125, #186); empty for entries written before
	// it was recorded.
	RunID string `json:"runID,omitempty"`
	// PromptDigest identifies the prompt version the run was dispatched with
	// (#186): 64 hex chars of SHA-256 over SOUL.md + INSTRUCTIONS.md + the
	// resolved rules + the prompt template. PromptParts are the per-component
	// digests. Hashes only: history never stores prompt text.
	PromptDigest string      `json:"promptDigest,omitempty"`
	PromptParts  PromptParts `json:"promptParts,omitzero"`
	// Playbook is the task-type playbook the run was given (#218); empty
	// when it had none.
	Playbook string `json:"playbook,omitempty"`
	// Pack / PackLockHash name the pack the run's profile came from and its
	// lock hash (docs/design/packs.md §8); PackOverridePermissions marks a
	// run whose pack envelope the local layer let project settings loosen.
	// Empty for a project profile.
	Pack                    string `json:"pack,omitempty"`
	PackLockHash            string `json:"packLockHash,omitempty"`
	PackOverridePermissions bool   `json:"packOverridePermissions,omitempty"`
	// Steers are the operator messages delivered to the run (#186), redacted
	// and bounded; SteersDropped counts older ones the bound let go.
	Steers        []RunSteer `json:"steers,omitempty"`
	SteersDropped int        `json:"steersDropped,omitempty"`
	// PolicyChanged names the files that govern agents (WORKFLOW.md, the
	// settings and rules layers, playbooks, profiles, the referee policy)
	// and the config keys of the run's profile ("config:agent.push") that
	// changed between the run's start and its exit. Names only; empty when
	// nothing changed or the run recorded no fingerprint.
	PolicyChanged []string `json:"policyChanged,omitempty"`
	// BranchName is the branch the run worked on (#201): the branch its exit
	// reported, else the issue's worktree branch. PRURL is the PR the run
	// created or continued; empty when it reported none. Repo Analysis
	// hotspots diff the branch (or the PR's commit) to attribute the run.
	BranchName string `json:"branchName,omitempty"`
	PRURL      string `json:"prURL,omitempty"`
	// ReviewVerdict is a reviewer run's recorded verdict, "approve" or
	// "block" (#201); empty for other runs and for a reviewer whose exit
	// recorded no verdict.
	ReviewVerdict string `json:"reviewVerdict,omitempty"`
	// ContinuedFromReview marks a run that continued from an operator
	// review; ReviewComments counts the review's line comments.
	ContinuedFromReview bool `json:"continuedFromReview,omitempty"`
	ReviewComments      int  `json:"reviewComments,omitempty"`
	// Resources is the run's resource use and activity counts from the
	// run monitor (internal/sysmon): last and peak memory, CPU time, peak
	// process count, disk I/O. Nil when no monitor was installed or the
	// run started no local process.
	Resources *sysmon.RunSummary `json:"resources,omitempty"`
	// CacheReadTokens / CacheWriteTokens are the run's prompt-cache tokens
	// where the backend reports them: cached input read (Codex
	// cached_input_tokens, Claude cache_read_input_tokens) and Claude's
	// cache_creation_input_tokens. Zero when the backend reports none.
	CacheReadTokens  int `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int `json:"cacheWriteTokens,omitempty"`
	// Attempt is the run's retry attempt (0 for a first run); a run with
	// Attempt > 0 is a retry of an earlier one.
	Attempt int `json:"attempt,omitempty"`
	// Checks are the run's gate outcomes (the #80 evidence gate and the
	// signed checks; run_checks.go): names and pass/fail only. Nil when no
	// gate ran.
	Checks *RunChecks `json:"checks,omitempty"`
	// FaultClass / FaultCause are a failed or stalled run's fault class
	// (#390): "exogenous" with a cause (provider, network, disk, forge,
	// tracker, base_red), "run" or "unknown"; a run held as blocked on its
	// base (input_required) carries exogenous/base_red. Empty for any other
	// run, and for entries recorded before #390.
	FaultClass FaultClass `json:"faultClass,omitempty"`
	FaultCause string     `json:"faultCause,omitempty"`
}

// RetryEntry represents a scheduled retry for an issue.
type RetryEntry struct {
	IssueID    string
	Identifier string
	Attempt    int
	DueAt      time.Time
	Error      *string
	// ReviewerProfile is set when the retry re-runs a reviewer (#127): the
	// retry dispatches a reviewer run under this profile instead of the
	// issue's implementer profile.
	ReviewerProfile string
}

// PausedSessionInfo captures the runtime context of a paused worker so that
// on resume the same agent session can be continued via --resume (Claude) or
// `exec resume` (Codex). Captured from the live RunEntry at pause time.
//
// All fields are optional. The most important is SessionID — if it is empty,
// the resume path falls back to a fresh dispatch.
type PausedSessionInfo struct {
	IssueID     string
	SessionID   string
	WorkerHost  string
	Backend     string
	Command     string
	ProfileName string
	// Reviewer is set when the paused run was a reviewer, so the resumed run
	// is the same reviewer under ProfileName (#127).
	Reviewer bool
}

// State is the single in-memory authority for all orchestrator runtime data.
type State struct {
	// Draining is set by the event loop on EventDrain (CORE-057) and never
	// cleared: a drain ends with the generation. While true AvailableSlots
	// is 0 and dispatch()/dispatchReviewerForIssue refuse.
	Draining            bool
	PollIntervalMs      int
	MaxConcurrentAgents int
	// ActiveStates and TerminalStates are snapshotted from cfg at the start of
	// each tick under cfgMu so the event loop can compare issue states lock-free
	// throughout a tick. These are the cfg fields governed by cfgMu.
	ActiveStates   []string
	TerminalStates []string
	// PauseDispatchWhenAnyInState snapshots Agent.PauseDispatchWhenAnyInState
	// at the tick boundary so dispatch guards can read it lock-free. Lowercase,
	// case-folded copies. Empty disables the guard.
	PauseDispatchWhenAnyInState []string
	Running                     map[string]*RunEntry
	// LatestRun is, per issue ID, the record of the run most recently
	// dispatched for it (#125, #127). It outlives the Running entry, so the
	// late exit of a run that was replaced is recognised even after its
	// replacement has exited, and the exit of a run whose entry reconcile
	// deleted still says what that run was. Event-loop state, one entry per
	// issue dispatched this session.
	LatestRun     map[string]RunRecord
	Claimed       map[string]struct{}
	RetryAttempts map[string]*RetryEntry
	// PausedIdentifiers tracks issues paused by user kill.
	// Key: identifier (e.g. "TIPRD-25"), Value: issue UUID (empty when loaded
	// from an old disk snapshot that predates UUID persistence).
	// Paused issues are not re-dispatched until explicitly resumed.
	PausedIdentifiers map[string]string
	// PauseReasons records WHY each paused identifier is paused, keyed the
	// same way as PausedIdentifiers. Issue #42-F: the pause map alone cannot
	// distinguish a deliberate user cancel from a completion-state transition
	// that failed, so every automatic pause looked like a human decision and
	// needed a human to undo. A missing entry means "recorded before reasons
	// existed", which callers must treat as unknown rather than as any
	// specific reason.
	PauseReasons map[string]string
	// PauseNotes holds a person's note on a paused issue (#375): the reason
	// a stop or a halt gave, who asked, when. Cleared with the pause
	// (clearPauseReason); persisted beside the pause reasons.
	PauseNotes map[string]PauseNote
	// PausedSessions stores per-issue session-resume info captured at pause time.
	// When a user pauses a running issue, the orchestrator captures the live
	// RunEntry's SessionID, WorkerHost, Backend, Command, and ProfileName so that
	// on resume the same agent session can be continued via --resume / `exec resume`
	// instead of starting from scratch.
	//
	// Key: identifier (mirrors PausedIdentifiers). Absence means no session info
	// was captured (e.g. issue was paused while in retry queue, or loaded from a
	// disk snapshot from an older daemon version) — resume falls back to fresh
	// dispatch via the normal runWorker path.
	//
	// Cleared when the issue is resumed, terminated, or transitions out of paused.
	// Not persisted to disk: session IDs are ephemeral and have no meaning across
	// daemon restarts (the agent CLI's session storage is local to the machine).
	PausedSessions map[string]*PausedSessionInfo
	// IssueProfiles maps issue identifier to an agent profile name override.
	// When set for an issue, the named profile's Command is used instead of
	// the default cfg.Agent.Command when dispatching that issue.
	IssueProfiles map[string]string
	// IssueBackends maps issue identifier to a backend override ("claude" or "codex").
	// When set, overrides the profile and config backend for dispatch.
	IssueBackends map[string]string
	// AutoSwitchedIdentifiers tracks issues whose IssueProfiles / IssueBackends
	// override was set by a `rate_limited` automation auto-switch (gap E)
	// rather than by an explicit operator action via SetIssueProfile /
	// SetIssueBackend. On a successful worker exit the override is cleared so
	// subsequent runs revert to the natural profile — but operator-set
	// overrides survive. Gap §1.3.
	AutoSwitchedIdentifiers map[string]struct{}
	// AutoSwitchedAt records the wall-clock time of each auto-switch fire.
	// Used by the time-based revert path: when `cfg.Agent.SwitchRevertHours`
	// > 0 the orchestrator's onTick reverts overrides whose age has
	// exceeded the TTL, even if no successful exit cleared them. Gap §6.2.
	// Keys mirror AutoSwitchedIdentifiers; the two maps stay in sync.
	AutoSwitchedAt map[string]time.Time
	// SwitchHistory records, per tracker issue ID, the time of every
	// rate_limited switch that fired, for the per-issue cap
	// (cfg.Agent.MaxSwitchesPerIssuePerWindow over SwitchWindowHours).
	// RateLimitCooldowns maps "<issueID>|<failed profile>" to the time until
	// which that pair is muted from re-firing a rate_limited rule.
	// RateLimitCapCommentUntil maps issue ID to the next time a cap-exhausted
	// tracker comment may be posted. All three were mutex-guarded
	// Orchestrator fields lost on restart; they are event-loop State now and
	// persisted with the auto-switched overrides (CORE-052).
	SwitchHistory            map[string][]time.Time
	RateLimitCooldowns       map[string]time.Time
	RateLimitCapCommentUntil map[string]time.Time
	// AutoSwitchInfo is the provenance of each automatic override in
	// AutoSwitchedIdentifiers: who switched (a rate_limited automation or
	// agent.backend_fallback), from and to which backend/profile, and why.
	// Keys mirror AutoSwitchedIdentifiers; persisted with them (CORE-055).
	AutoSwitchInfo map[string]AutoSwitchRecord
	// BackendHealth is the per-(backend, worker host) circuit breaker
	// (CORE-053), keyed by BackendHealthKey. Absent means healthy. Written
	// only by the event loop; persisted to backend_health.json.
	BackendHealth map[string]BackendHealthEntry
	// BackendLimitedHolds records the issues the dispatch gate refused
	// because every target backend was limited (the backend_limited
	// ineligible reason), with the breaker key and the earliest time a
	// target may admit it. Derived, event-loop owned, not persisted.
	BackendLimitedHolds map[string]BackendHold
	// ForceReanalyze holds identifiers queued for forced PR re-analysis.
	// These bypass the "existing open PR = skip" guard on next dispatch.
	ForceReanalyze map[string]struct{}
	// PendingRestacks holds the identifiers of dependents whose blockers
	// landed while they were running (#73): the restack is skipped then and
	// run by the first dependency audit that finds the issue idle. Session
	// state, not persisted.
	PendingRestacks map[string]struct{}
	// OutOfScope holds the identifiers of running issues that left the
	// tracker's scope (#182): still active, but absent from the scoped
	// candidate poll (reassigned away, moved to another project). The run
	// finishes; no new run starts (observeOutOfScope, fireRetries). Derived
	// each successful poll, event-loop owned, session-scoped, not persisted.
	OutOfScope map[string]struct{}
	// PrevActiveIdentifiers is the set of issue identifiers that were fetched
	// as active on the previous tick. Used by the auto-resume guard to
	// distinguish "issue came back to active after being absent" (safe to
	// auto-resume) from "issue was already active when user paused it"
	// (must not auto-resume — wait until it leaves active and returns).
	PrevActiveIdentifiers map[string]struct{}
	// PrevIssueStates stores the last tracker state observed for each issue.
	PrevIssueStates map[string]string
	// IssueStatusHistory stores a bounded status-change ledger per issue.
	IssueStatusHistory map[string][]IssueStatusChange
	// DiscardingIdentifiers holds identifiers of issues whose EventTerminatePaused
	// has been processed but whose UpdateIssueState goroutine has not yet
	// completed. Issues in this set are ineligible for dispatch, preventing the
	// TUI's background TriggerPoll from re-picking them before the label update
	// (e.g. removing "In Progress") finishes. Cleared by the
	// EventDiscardComplete whose DiscardGen matches the marker's Gen, or —
	// when that completion was lost — expired by the janitor after
	// discardMarkerTTL (CORE-109).
	DiscardingIdentifiers map[string]DiscardMarker
	// DiscardGeneration is the last generation handed to a discard marker.
	// Event-loop state: incremented on every insert so a late completion of
	// an older discard cannot clear a newer marker for the same identifier.
	DiscardGeneration uint64
	// FailureAcks is identifier → acknowledged-up-to time for the
	// operator's "acknowledge" on failed/stalled attention items
	// (CORE-175). Event-loop state; not persisted, like the RecentFailures
	// ring it refers to, and pruned when the issue has no worker failure
	// left in that ring.
	FailureAcks map[string]time.Time
	// Totals is the daemon-session token and estimated-cost accounting
	// (CORE-091): event-loop state, not persisted.
	Totals RunTotals
	// InputRequiredIssues tracks issues whose agent signalled that it needs
	// human input to continue. Key: identifier. These issues are not dispatched
	// until the user provides input or dismisses.
	InputRequiredIssues map[string]*InputRequiredEntry
	// PendingInputResumes tracks replies that were accepted locally or detected
	// in the tracker, but have not yet been durably consumed by a resumed
	// worker. Key: identifier.
	PendingInputResumes map[string]*PendingInputResumeEntry
	// DismissedInputQuestions records, per issue identifier, the question
	// the operator dismissed (POST /issues/{id}/dismiss-input). The
	// input-required recovery (admitClaimRead → recoverInputRequired) does
	// not rehydrate an entry from that same tracker comment again, so a
	// dismissal sticks when the issue returns to an active state; a NEW
	// question (another comment) still blocks. Event-loop state, persisted
	// in input_required.json (`dismissed`), pruned when the issue turns
	// terminal and bounded to maxDismissedInputQuestions.
	DismissedInputQuestions map[string]DismissedInputQuestion
	// AutomationQueue tracks automation triggers that could not start immediately.
	// Key: stable queue key from automationQueueKey.
	AutomationQueue map[string]*AutomationQueueEntry
	// AutomationQueueOrder preserves FIFO order for AutomationQueue keys.
	AutomationQueueOrder []string
	// AutomationQueueBackpressure tracks queue-cap saturation and rejected triggers.
	AutomationQueueBackpressure AutomationQueueBackpressure
	// ReviewVerdicts holds the per-issue reviewer verdicts collected so far in
	// a multi-reviewer chain (#58). Key: issue identifier. Event-loop owned;
	// session-scoped and not persisted.
	ReviewVerdicts map[string][]ReviewVerdict
	// ReviewChainIndex is the position in ReviewerProfileChain of the NEXT
	// reviewer to dispatch for an issue. Absent means no chain is in flight.
	ReviewChainIndex map[string]int
	// ReviewOutcomes is the quorum result once every reviewer in the chain
	// has reported. Key: issue identifier.
	ReviewOutcomes map[string]ReviewOutcome
	// PushLanes is the highest guardrails.lanes lane each issue's agent
	// pushes reached (second_opinion or human; auto is never recorded), with
	// the paths and the writers' backends. merge_pr reads it through the
	// loop (EventMergeLaneCheck). Key: issue identifier. Event-loop state,
	// set only by EventGuardrailLane and an approved human-lane push,
	// persisted to push_lanes.json (ledger writer), pruned when the issue
	// turns terminal.
	PushLanes map[string]PushLaneRecord
	// StackSplits is each issue's latest stack split decision
	// (guardrails.lanes.split, push: daemon): the order, the files on each
	// side, the branches and pull requests, and the reason. merge_pr judges
	// a code-first split's lower, code-only pull request by its own lane
	// (MergeLaneRefusalForPR). Key: issue identifier. Event-loop state, set
	// only by EventStackSplit, persisted to stack_splits.json (ledger
	// writer), pruned when the issue turns terminal.
	StackSplits map[string]StackSplitRecord
	// PersistWriteErrors counts failed ledger writes (CORE-038). Not tracked
	// by the event loop: Snapshot() overlays the orchestrator's atomic
	// counter, so it is only meaningful on a Snapshot() result.
	PersistWriteErrors int64
	// DispatchPressure records whether each tick was slot-bound or
	// dependency-bound, so the operator can tell whether raising
	// agent.max_concurrent_agents would actually buy throughput. Session-
	// scoped and not persisted; see dispatch_pressure.go.
	DispatchPressure DispatchPressure
	// TrackerPoll is the off-loop tracker poll's single-flight latch and
	// timing (#187): whether a poll is in flight, since when, and how long
	// the last one took. Event-loop state (tracker_poll.go); session-scoped,
	// not persisted.
	TrackerPoll TrackerPollState
	// TrackerBreaker is the tracker transport circuit breaker (#187): after
	// TrackerBreakerThreshold consecutive polls with a transport failure
	// (timeout, network error, 5xx) the loop skips tracker reads until
	// OpenUntil and reports the poll degraded. Event-loop state
	// (tracker_breaker.go); session-scoped, not persisted.
	TrackerBreaker TrackerBreakerState
	// ClaimChecks are dispatch picks whose #116 claim read runs off the loop
	// (#187), keyed by issue ID. Each holds a dispatch slot (AvailableSlots)
	// and makes its issue ineligible until EventClaimChecked settles it or
	// the watchdog releases it. Event-loop state; session-scoped, not
	// persisted.
	ClaimChecks map[string]ClaimCheckPending
	// LastTrackerError is the most recent tracker failure (CORE-044): a
	// failed poll (op "poll", set in onTick) or a failed failed-state move
	// (op "update_state", reported back on EventDiscardComplete). Written
	// only by the event loop; zero At means none. A successful poll clears a
	// poll error; a write error ages out after trackerWriteErrorTTL.
	LastTrackerError TrackerErrorInfo
	// ConsecutivePollFailures counts consecutive non-rate-limited poll
	// failures; reset by a successful poll. Drives the Warn→Error escalation
	// at PollFailureEscalationThreshold and the /ready probe (CORE-043).
	ConsecutivePollFailures int
	// PolicyBaseline is the governing-file fingerprint the latest dispatch
	// read (policy_alert.go): the next dispatch compares its own with it,
	// so a change made while runs are active is raised. Session-scoped, not
	// persisted.
	PolicyBaseline map[string]string
	// PolicyBaselineOwn names the PolicyBaseline files only that dispatch's
	// profile contributed (its soul_file / instructions_file), so a dispatch
	// of another profile does not count them as changed.
	PolicyBaselineOwn []string
	// RecentFailures is the bounded (RecentFailuresCap) ring of operator-
	// relevant failures, oldest first by RecordedAt (CORE-046). Appended only
	// by the event loop — in-loop producers call appendRecentFailure, off-loop
	// producers send EventFailureRecorded via RecordFailure. Not persisted;
	// carried across WORKFLOW.md reloads by cmd/itervox (SeedRecentFailures).
	RecentFailures []FailureRecord
	// Feed is the #213 event feed (feed.go), oldest first, bounded by
	// FeedCap / FeedMaxAge; FeedSeq is the last seq assigned. Appended only
	// by the event loop (appendFeed); off-loop producers send
	// EventFeedRecorded. Trimmed only by re-slicing from the front, so
	// Clone shares it safely. Persisted to feed.jsonl.
	Feed    []FeedEvent
	FeedSeq int64
	// DispatchPaused is the operator's daemon-wide dispatch pause (#213,
	// global_pause.go). While Active, AvailableSlots is 0 and dispatchRun /
	// dispatchReviewer defer instead of starting; running agents continue.
	// Event-loop state, persisted to dispatch_paused.json.
	DispatchPaused DispatchPause
	// DependencyAudit tracks normalized blocker state by issue identifier.
	DependencyAudit map[string]*DependencyAuditEntry
	// DependencyTransitionSeq increments when dependency audit emits a transition.
	DependencyTransitionSeq int64
	// LastBlockersResolvedAuditSeq snapshots DependencyTransitionSeq as
	// observed at the launch of the most recent blockers_resolved refresh
	// batch (see DependencyRefreshResult.SeqAtLaunch). When
	// DependencyTransitionSeq has not advanced since then there is nothing
	// for the next batch to do, so pendingBlockersResolvedStates skips the
	// FetchIssuesByStates call entirely. v0.2.0 audit P1-2.
	LastBlockersResolvedAuditSeq int64
	// LastBlockersResolvedScanAt is when the dependency refresh last launched
	// the blockers_resolved states scan (FetchIssuesByStates over the states
	// the automations can fire in). The scan also runs once per
	// dependency_audit_refresh_interval_ms, not only when the transition seq
	// moves: an issue outside the candidate (active) states — Backlog — only
	// enters DependencyAudit through it, and without a row it can never make
	// the blocked → unblocked transition that advances the seq. Event-loop
	// state, session-scoped, not persisted (zero = scan on the first tick).
	LastBlockersResolvedScanAt time.Time
	// DepsRefreshInFlight is the single-flight latch for the off-loop
	// dependency-refresh worker. At most one batch is tracked as live: after
	// a watchdog fire (reclaimStuckDependencyRefresh) the abandoned batch's
	// goroutine is still running and may still be calling the tracker — the
	// watchdog only stops the event loop from TRACKING it, it cannot cancel
	// the goroutine itself. DepsRefreshGeneration is what makes that
	// abandoned goroutine's eventual result safe to discard.
	DepsRefreshInFlight bool
	// DepsRefreshStartedAt is when the in-flight batch began. The event loop
	// uses it as a watchdog: if a result never arrives (dropped event send,
	// panicked worker, hung tracker), the latch is force-cleared and the rows
	// are released for reselection.
	DepsRefreshStartedAt time.Time
	// DepsRefreshBatchSize is how many rows the in-flight batch holds.
	// Surfaced on the snapshot as the "refreshing N" operator signal.
	DepsRefreshBatchSize int
	// DepsRefreshLastDurationMs is the wall-clock of the last completed batch.
	DepsRefreshLastDurationMs int64
	// DepsRefreshGeneration increments on every batch launch and every
	// watchdog fire. A result whose Generation no longer matches belongs to an
	// abandoned batch: it must be dropped without touching the latch or any
	// row, because the current generation owns those rows now.
	DepsRefreshGeneration int64
	// PROpenedDispatched dedups `pr_opened` automation dispatches so a resumed
	// worker, a retry, or a secondary run on the same issue does not re-fire
	// the same `(issue, prURL, automationID)` triple. Lifetime is event-loop
	// owned; pruned by pruneTerminalRuntimeLedgers when the issue reaches a
	// terminal tracker state.
	//
	// Key shape: `<issue.Identifier>|<prURL>|<automationID>`.
	PROpenedDispatched map[string]struct{}

	// PRMergedDispatched is the pr_merged sibling of PROpenedDispatched.
	// Key shape: `<issue.Identifier>|<prURL>|<automationID>`.
	PRMergedDispatched map[string]struct{}

	// ManagedPRs (#173) are the pull requests an itervox run recorded (the
	// run's exit carried the PR URL its worker detected), keyed by PR URL.
	// Only these PRs dispatch the PR-event triggers; an unmanaged PR never
	// does. Persisted with PREventDispatched and PREventBaselines to
	// pr_events.json; pruned when the issue reaches a terminal state.
	ManagedPRs map[string]ManagedPR
	// PREventDispatched (#173) dedups PR-event dispatches by
	// `<automationID>|<event key>` (see prEventKey), value = when it fired.
	// A re-delivered webhook or a repeated poll never dispatches twice.
	PREventDispatched map[string]time.Time
	// PREventBaselines (#173) holds, per `<prURL>|<automationID>|<kind>`,
	// the last head SHA (pr_synchronized) or mergeable_state
	// (pr_mergeable_changed) the rule was evaluated against, so only a
	// change dispatches.
	PREventBaselines map[string]string
	// PROutcomes is the PR outcome ledger (cost and outcome visibility):
	// per PR URL an itervox run recorded, whether it is open, merged,
	// closed unmerged or reverted. Set open by a run's exit, moved by
	// EventPROutcome (prwatch poll/webhook, merge_pr) and the revert scan.
	// Not pruned on terminal: pruned by age and bounded (pr_outcomes.go).
	// Persisted to pr_outcomes.json via the ledger writer.
	PROutcomes map[string]PROutcome
	// AutomationDispatchesPREventTotal / AutomationDroppedPREventDedupTotal /
	// AutomationDroppedPREventUnmanagedTotal count PR-event (#173)
	// dispatches, dedup drops and drops for PRs no itervox run recorded.
	AutomationDispatchesPREventTotal       uint64
	AutomationDroppedPREventDedupTotal     uint64
	AutomationDroppedPREventUnmanagedTotal uint64
	// PRLanes (#389) is each PR lane's state on each pull request, keyed
	// by prLaneKey ("<lane id>|<PR URL>"): the events waiting for the
	// lane's next run, the run in flight (its run ID and issue, or the
	// automation queue entry it waits in), the rounds per kind, the heads
	// seen and the heads the lane's own runs made (bounded).
	// Event-loop state, persisted to pr_lanes.json by the ledger writer,
	// pruned when the issue turns terminal.
	PRLanes map[string]PRLane
	// NeedsPerson (#389) holds the items that wait on a person without
	// pausing their issue, keyed by needsPersonKey (issue, kind, text hash,
	// head). Their only source is a PR lane's round cap: an agent's run
	// cannot raise one (#387's run-output marker is not implemented).
	// Event-loop state, bounded (maxNeedsPersonItems), persisted to
	// needs_person.json by the ledger writer; cleared by a new head on the
	// PR, a dismissal, or the issue turning terminal.
	NeedsPerson map[string]NeedsPersonItem

	// CronCursors (#176) is the filter.limit rotation cursor of each cron
	// automation: automation ID -> identifier of the last issue that rule's
	// rotation served. The next tick starts after it (wrapping), so a rule
	// with more matches than its limit reaches every issue instead of the
	// first N every time. Event-loop state, persisted with the automation
	// queue (automation_queue.json) so a restart resumes the rotation.
	CronCursors map[string]string

	// AutomationDropsSelfReentryTotal is a monotonic counter incremented every
	// time an `input_required` automation dispatch is suppressed because the
	// previous worker on this issue was itself an automation-driven run
	// (codex-B1). Surfaced on the snapshot for the dashboard's live-ops strip
	// so operators can distinguish "guarded loop" from "automation never
	// fired".
	AutomationDropsSelfReentryTotal uint64

	// AutomationDispatchesPROpenedTotal / AutomationDroppedPROpenedDedupTotal
	// surface pr_opened automation telemetry for the dashboard. codex-B4.
	AutomationDispatchesPROpenedTotal   uint64
	AutomationDroppedPROpenedDedupTotal uint64
	AutomationDispatchesPRMergedTotal   uint64
	AutomationDroppedPRMergedDedupTotal uint64

	// TransportFailureCount counts agent-runner errors classified as
	// transport-level (codex stream disconnected, network resets) so the
	// dashboard's LiveOpsStrip can surface a paused_transport tile.
	// todolist4 A.4.
	TransportFailureCount uint64

	// InferredDeps holds the per-tick reconciliation of LLM-inferred
	// dependency edges (from the depsanalysis sidecar) against the current
	// candidate-issue set and the dependencies gating policy. Key: target
	// (blocked) issue identifier. Recomputed every tick by
	// ReconcileInferredDeps in onTick; unified-dependency-graph Task 4.
	InferredDeps map[string][]InferredDepEntry

	// DepsOverrides holds operator-issued dismissals of the inferred-dependency
	// gating layer, keyed by the target (blocked) issue identifier, valued by
	// the time the override was set. Consulted by ReconcileInferredDeps (via
	// the overrides map argument) so an overridden target's InferredDeps
	// entries report Overridden=true and Gating=false. Mutated only by the
	// EventSetDepsOverride case in the event loop; SetDepsOverride (any
	// goroutine) only sends the event. unified-dependency-graph Task 6.
	DepsOverrides map[string]time.Time

	// PlaybookOverrides holds operator-chosen playbooks per issue identifier
	// (#218): a playbook name, or playbook.None for "no playbook". Absent
	// means automatic (label, then keyword classifier). Mutated only by the
	// EventSetPlaybookOverride case in the event loop and persisted to
	// .itervox/playbook_overrides.json; SetPlaybookOverride (any goroutine)
	// only sends the event.
	PlaybookOverrides map[string]string

	// PlanApprovals are the issue identifiers with an approved (or split)
	// plan, and the sub-issues a split created: the plan gate
	// (agent.plan_required_labels) admits them. Mutated only by
	// EventPlanApproval in the event loop; seeded from the plan files
	// before Run. Not persisted (plan_gate.go).
	PlanApprovals map[string]bool
	// SplitHolds are the split parents whose plan still owes a sub-issue's
	// hold write (#388, split_hold.go): the dispatch gate holds them.
	// Mutated only by EventSplitHold in the event loop; seeded from the plan
	// files before Run. Not persisted.
	SplitHolds map[string]bool
	// PlanDraftsRequested are the issues the plan gate held and handed to
	// the plan-required hook this session (once each). Event-loop state,
	// session-scoped.
	PlanDraftsRequested map[string]bool
	// PlanFirstTasks are the tasks created with "Create and plan" that
	// have not started: the plan gate holds each until its plan is
	// approved (PlanApprovals), whatever its labels. Mutated only by
	// EventTaskPlanFirst (CreateTask, SkipTaskPlan) and by startRun when
	// the task's first run starts; seeded at Run start from the task specs,
	// whose PlanFirst field is the record (task_plan_first.go).
	PlanFirstTasks map[string]bool

	// StackOnReviewState is tracker.completion_state, lower-cased, when
	// dependencies.stacked_prs is on, and "" otherwise. Snapshotted each tick
	// under cfgMu. An issue whose ONLY unresolved blocker is in this state
	// may dispatch, stacked on that blocker's branch (#73 follow-up).
	StackOnReviewState string
	// CompletionState is tracker.completion_state, snapshotted each tick
	// under cfgMu. Reconciliation keeps a reviewer run alive while its issue
	// sits there (#79), and only there.
	CompletionState string
	// StackUnavailable records, per dependent identifier, the review blocker
	// (stackKey) its worktree could not be stacked on. While that blocker is
	// unchanged the dependent waits for it as before; a new blocker or state
	// gives stacking another try. Event-loop state, not persisted.
	StackUnavailable map[string]string
	// BranchInUseHolds holds issues whose worktree branch is checked out in
	// another worktree (#193), keyed by identifier: the branch_in_use
	// ineligible reason. Set from a TerminalBranchInUse exit and released by
	// releaseBranchInUseHolds once that worktree frees the branch. Event-loop
	// state, not persisted: after a restart the first dispatch finds the
	// branch still taken and holds the issue again without spending a retry.
	BranchInUseHolds map[string]BranchInUseHold
	// ExogenousRetries (#390) counts, per identifier, the exogenous failures
	// in a row that used no retry (fault_systemic.go); a success or another
	// failure ends the streak. SystemicFaults (#390) counts exogenous
	// failures per cause and holds new dispatches for an open one. Both
	// event-loop state, session-scoped, not persisted.
	ExogenousRetries map[string]int
	SystemicFaults   map[string]SystemicFault

	// PendingReviews holds reviewer dispatches refused while draining
	// (M4-close BH-M4-2), keyed by issue identifier. Persisted to
	// pending_reviews.json and re-dispatched by resumePendingReviews once
	// admission is open again (normally after the restart). Event loop only.
	PendingReviews map[string]PendingReview
	// DeferredStateMoves (#177) holds itervox-originated state moves (an
	// agent's move_state) deferred until the issue's running worker exits,
	// keyed by identifier. Persisted to deferred_state_moves.json; while one
	// is pending, normal dispatch and retries of the issue are held.
	DeferredStateMoves map[string]DeferredStateMove
	// LabelWatch (#368) holds the issues tracker.label_transitions watch,
	// by tracker issue ID: whether itervox ran on them (Managed, set only
	// by startRun), their last observed state and the edit owed for their
	// entry into it. Persisted to label_transitions.json
	// (label_transitions.go).
	LabelWatch map[string]LabelWatch
	// LabelWatchReadInFlight / LabelWatchReadAt single-flight and pace the
	// by-ID read of watched issues the candidate poll does not offer.
	// Session-scoped, not persisted.
	LabelWatchReadInFlight bool
	LabelWatchReadAt       time.Time
	// ReviewContinuations holds operator reviews queued for the issue's next
	// worker run, keyed by identifier. Persisted to
	// review_continuations.json; dropped once a run wrote the review into
	// its workspace (review_continue.go).
	ReviewContinuations map[string]ReviewContinuation
	// Spend is the per-issue spend ledger behind agent.budget and the cost
	// report (#136), persisted to issue_spend.json.
	Spend SpendLedger
	// BudgetStops maps an issue to the run being stopped for reaching the
	// budget, so that run's exit pauses it with budget_exceeded. Keyed by run
	// so a mark a lost exit left behind never shields a later run.
	// Session-only.
	BudgetStops map[string]string

	// DependencyCycles holds this tick's strongly-connected-component cycle
	// alerts over the tick graph (sorted by first member). Recomputed every
	// tick by ExtractCycles from the tick graph built in onTick; DetectedAt
	// is carried forward from the previous tick's slice when the exact
	// member set repeats. Derived, event-loop-owned state — no persistence,
	// no events. critical-path-ordering Task 4.
	DependencyCycles []DependencyCycle

	// DependencyAttention holds this tick's operator-attention entries
	// (cycle members plus issues blocked past the escalation window),
	// sorted by Identifier. Recomputed every tick by
	// DeriveDependencyAttention. Derived, event-loop-owned state — no
	// persistence, no events. critical-path-ordering Task 4.
	DependencyAttention []DependencyAttentionEntry

	// CandidateSeen is a snapshot of "what tracker polling saw this tick" —
	// one row per candidate-issue identifier (plus tracker UpdatedAt when
	// known), sorted by Identifier. Recomputed every tick by
	// candidateSeenRows in onTick, right where the freshly fetched `issues`
	// slice is in hand. Derived, event-loop-owned state — no persistence, no
	// events, and nothing else in the orchestrator consumes it; it exists
	// solely so the snapshot carries a real backlog signal for cmd/itervox's
	// deps auto-analyze scheduler. analyzer-autonomy Task 4 fix round.
	CandidateSeen []CandidateSeenRow

	// OutboxSyncing is the set of issue identifiers whose tracker State was
	// overlaid this tick by a pending write-ahead-outbox update_state entry
	// (see internal/orchestrator/outbox_overlay.go and
	// docs/superpowers/specs/2026-08-06-write-ahead-outbox-design.md,
	// "Overlay"). Recomputed every tick from scratch — membership does not
	// persist across ticks beyond what the outbox itself still has pending.
	// Derived, event-loop-owned state — no persistence, no events.
	//
	// This is the seam Task 4 (surfaces) reads to set `Syncing: true` on
	// issue rows: /api/v1/issues (server.go's handleIssues) builds its rows
	// from a direct client-side tracker fetch, NOT from this snapshot, so
	// Task 4 must join TrackerIssue rows against Snapshot().OutboxSyncing by
	// Identifier rather than finding a Syncing field already sitting on a
	// server-side issue-row type. Keyed by Identifier (not the tracker's
	// opaque ID) because that is the join key every issue-row surface
	// (TrackerIssue, RunEntry, snapshot maps) already uses.
	OutboxSyncing map[string]struct{}

	// SessionMessages holds the operator messages sent to running sessions
	// from the Sessions panel (#178), per issue identifier, newest last and
	// bounded (maxSessionMessagesPerIssue). Event-loop state: recorded by
	// EventSessionMessage, marked delivered by EventSessionMessageDelivered,
	// and dropped when the run exits without delivering them. Session-scoped,
	// not persisted.
	SessionMessages map[string][]SessionMessage

	// ExternalSessions are the sessions started by hand that the latest
	// discovery pass found (#178 step 3), newest first, minus every session
	// itervox owns. Event-loop state: replaced by
	// EventExternalSessionsDiscovered (discovery runs off the loop).
	// Session-scoped, not persisted.
	ExternalSessions []extsessions.Session
	// TmuxSessions are the tmux sessions itervox started from the Sessions
	// panel ("New session", #178), keyed by tmux session name. Event-loop
	// state (sessions_tmux.go): reserved, started and ended by events, panes
	// attached and ended sessions dropped by each discovery pass.
	// Session-scoped, carried across WORKFLOW.md reloads, not persisted;
	// a restarted daemon re-adopts its sessions from their tmux tags
	// (ExternalScan.TmuxOwned).
	TmuxSessions map[string]*TmuxSession
	// TmuxSessionsEnded remembers, for tmuxEndedMemory, when itervox
	// stopped each tmux session, so a discovery pass taken before the stop
	// does not re-adopt it. Event-loop state, session-scoped.
	TmuxSessionsEnded map[string]time.Time

	// LessonCorrections holds, per issue identifier, the human corrections
	// (input-required replies, delivered steering messages) seen since the
	// issue's last successful worker run (#203), redacted and bounded
	// (maxLessonCorrectionsPerIssue, maxLessonCorrectionIssues). A
	// failed-then-succeeded lesson reads them as "what changed"; the
	// success clears them. Event-loop state; session-scoped, not persisted.
	LessonCorrections map[string][]LessonCorrection
	// LessonProposals is the per-issue lesson rate-limit ledger (#203): the
	// times the issue's proposals were started within
	// memory.lessons.rate_window_hours. A proposal that wrote nothing new
	// (suppressed, bumped, failed) gives its stamp back. Event-loop state;
	// session-scoped, not persisted.
	LessonProposals map[string][]time.Time
	// ReviewerAsks are the recent changes reviewers' blocking verdicts asked
	// for (#217), redacted and bounded (maxReviewerAsks): a new ask similar
	// to one from another run or issue proposes a reviewer_ask lesson.
	// Event-loop state; session-scoped, not persisted.
	ReviewerAsks []ReviewerAsk
	// LessonRevertsSeen holds the reverted agent PRs (by URL) a
	// reverted_pr lesson was already proposed for this session (#217),
	// bounded (maxRevertsSeen). RevertScanAt / RevertScanInFlight pace the
	// off-loop revert scan. Event-loop state; session-scoped, not persisted
	// (a re-proposal after a restart only matches the existing lesson,
	// whose evidence already names the run).
	LessonRevertsSeen  map[string]time.Time
	RevertScanAt       time.Time
	RevertScanInFlight bool

	// Knowledge is the project brief's refresh bookkeeping: the projects
	// polls saw, when each was last refreshed, the operator's refresh
	// requests and the one refresh in flight (generation-checked by Seq).
	// Event-loop state, session-scoped, not persisted (knowledge.go).
	Knowledge KnowledgeState

	// RunContexts holds, per run ID, what the run is doing (#215): its last
	// assistant step and tool call (redacted, bounded, never tool output),
	// its tool-call and guardrail-block counts, and the exit summary of a
	// finished run. Event-loop state (run_context.go): updated by the
	// debounced EventRunContext, guardrail failures and worker exits;
	// bounded to the running runs plus runContextFinishedCap finished ones.
	// Not in the SSE frame; session-scoped, not persisted.
	RunContexts map[string]RunContext
}

// NewState initialises a State from a config snapshot.
func NewState(cfg *config.Config) State {
	return State{
		PollIntervalMs:              cfg.Polling.IntervalMs,
		MaxConcurrentAgents:         cfg.Agent.MaxConcurrentAgents,
		ActiveStates:                append([]string{}, cfg.Tracker.ActiveStates...),
		CompletionState:             cfg.Tracker.CompletionState,
		TerminalStates:              append([]string{}, cfg.Tracker.TerminalStates...),
		PauseDispatchWhenAnyInState: normalizePauseStates(cfg.Agent.PauseDispatchWhenAnyInState),
		Running:                     make(map[string]*RunEntry),
		LatestRun:                   make(map[string]RunRecord),
		Claimed:                     make(map[string]struct{}),
		RetryAttempts:               make(map[string]*RetryEntry),
		PausedIdentifiers:           make(map[string]string),
		PausedSessions:              make(map[string]*PausedSessionInfo),
		IssueProfiles:               make(map[string]string),
		IssueBackends:               make(map[string]string),
		AutoSwitchedIdentifiers:     make(map[string]struct{}),
		AutoSwitchedAt:              make(map[string]time.Time),
		SwitchHistory:               make(map[string][]time.Time),
		RateLimitCooldowns:          make(map[string]time.Time),
		RateLimitCapCommentUntil:    make(map[string]time.Time),
		AutoSwitchInfo:              make(map[string]AutoSwitchRecord),
		BackendHealth:               make(map[string]BackendHealthEntry),
		BackendLimitedHolds:         make(map[string]BackendHold),
		ForceReanalyze:              make(map[string]struct{}),
		PrevActiveIdentifiers:       make(map[string]struct{}),
		PrevIssueStates:             make(map[string]string),
		IssueStatusHistory:          make(map[string][]IssueStatusChange),
		DiscardingIdentifiers:       make(map[string]DiscardMarker),
		InputRequiredIssues:         make(map[string]*InputRequiredEntry),
		DismissedInputQuestions:     make(map[string]DismissedInputQuestion),
		PendingInputResumes:         make(map[string]*PendingInputResumeEntry),
		AutomationQueue:             make(map[string]*AutomationQueueEntry),
		AutomationQueueOrder:        []string{},
		AutomationQueueBackpressure: AutomationQueueBackpressure{
			MaxLength: cfg.Agent.MaxAutomationQueueLength,
		},
		DependencyAudit:     make(map[string]*DependencyAuditEntry),
		ReviewVerdicts:      make(map[string][]ReviewVerdict),
		ReviewChainIndex:    make(map[string]int),
		ReviewOutcomes:      make(map[string]ReviewOutcome),
		PushLanes:           make(map[string]PushLaneRecord),
		StackSplits:         make(map[string]StackSplitRecord),
		PROpenedDispatched:  make(map[string]struct{}),
		PRMergedDispatched:  make(map[string]struct{}),
		ManagedPRs:          make(map[string]ManagedPR),
		PREventDispatched:   make(map[string]time.Time),
		PREventBaselines:    make(map[string]string),
		PRLanes:             make(map[string]PRLane),
		NeedsPerson:         make(map[string]NeedsPersonItem),
		PROutcomes:          make(map[string]PROutcome),
		CronCursors:         make(map[string]string),
		InferredDeps:        make(map[string][]InferredDepEntry),
		DepsOverrides:       make(map[string]time.Time),
		StackOnReviewState:  stackOnReviewState(cfg),
		StackUnavailable:    make(map[string]string),
		BranchInUseHolds:    make(map[string]BranchInUseHold),
		PendingReviews:      make(map[string]PendingReview),
		DeferredStateMoves:  make(map[string]DeferredStateMove),
		LabelWatch:          make(map[string]LabelWatch),
		ReviewContinuations: make(map[string]ReviewContinuation),
		OutboxSyncing:       make(map[string]struct{}),
		ClaimChecks:         make(map[string]ClaimCheckPending),
		SessionMessages:     make(map[string][]SessionMessage),
		TmuxSessions:        make(map[string]*TmuxSession),
		LessonCorrections:   make(map[string][]LessonCorrection),
		LessonProposals:     make(map[string][]time.Time),
		RunContexts:         make(map[string]RunContext),
	}
}
