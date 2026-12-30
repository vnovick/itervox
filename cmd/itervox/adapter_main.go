package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/app"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/skills"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// orchestratorAdapter implements server.OrchestratorClient using the live
// orchestrator, log buffer, tracker, and WORKFLOW.md persistence helpers.
// notify must be set after server construction (adapter.notify = srv.Notify).
type orchestratorAdapter struct {
	orch *orchestrator.Orchestrator
	// dispatchPRMerged overrides orch.DispatchPRMergedAutomations in tests
	// (nil in production).
	dispatchPRMerged func(context.Context, domain.Issue, orchestrator.PRMergedEvent)
	logBuf           *logbuffer.Buffer
	cfg              *config.Config
	tr               tracker.Tracker
	workflowPath     string
	// settingsGen is the settings generation this adapter's config was
	// loaded under; see beginSettingsSave (M1-close C2).
	settingsGen uint64
	notify      func()
	skillsCache *skills.Cache
	// logsDir is the logs directory the daemon actually writes to, including
	// an operator-supplied --logs-dir. Empty means "not threaded" (tests, and
	// any caller with no log file), in which case Analytics falls back to
	// deriving the default. Without this, skill analytics computed the
	// DEFAULT path while the daemon wrote somewhere else, and rendered empty
	// rather than erroring — silently wrong (issue #65).
	logsDir string
	// ob is the write-ahead outbox handle (always non-nil — cmd/itervox
	// constructs it unconditionally in main.go's run(), even when
	// cfg.Tracker.Outbox is false and it is never wired into the
	// orchestrator). RetryOutboxEntry/DropOutboxEntry (adapter_outbox.go)
	// call it directly, NOT through the orchestrator's event loop: Outbox
	// is self-contained and thread-safe on its own mutex (see
	// internal/outbox/outbox.go's package doc), unlike orchestrator.State.
	ob *outbox.Outbox
	// outboxEnabled mirrors cfg.Tracker.Outbox (read-only after startup), set
	// in run(). ob is non-nil either way, so handle presence cannot say
	// whether anything drains it: with the kill switch off the flusher never
	// starts, and a write enqueued here would be answered "queued" and never
	// delivered (CORE-120). New writes gate on this flag; Retry/Drop and the
	// snapshot keep using ob so leftover entries stay visible and manageable.
	outboxEnabled bool
}

// trackedStates are the tracked scope's states: the list read the
// dashboard makes, and research and related work read the same view
// (with the tracker store on, another set of states is another view).
// states is the cfgMu getter (Orchestrator.TrackerStatesCfg): the active,
// terminal and completion states have a runtime setter. BacklogStates has
// none, so it is read from cfg directly.
func trackedStates(cfg *config.Config, states func() (active, terminal []string, completion string)) []string {
	active, terminal, completion := states()
	return deduplicateStates(cfg.Tracker.BacklogStates, active, terminal, completion)
}

func (a *orchestratorAdapter) FetchIssues(ctx context.Context) ([]server.TrackerIssue, error) {
	// cfg.Tracker.ActiveStates/TerminalStates/CompletionState are cfgMu-guarded
	// (runtime setter: SetTrackerStatesCfg via PUT /settings/tracker/states);
	// trackedStates reads them through the getter.
	issues, err := a.tr.FetchIssuesByStates(ctx, trackedStates(a.cfg, a.orch.TrackerStatesCfg))
	if err != nil {
		return nil, err
	}
	snap := a.orch.Snapshot()
	now := time.Now()
	result := make([]server.TrackerIssue, len(issues))
	choose := a.orch.PlaybookChooser() // #218: reads the playbooks once per request
	for i, issue := range issues {
		result[i] = app.EnrichIssue(issue, snap, now, a.cfg)
		app.ApplyPlaybook(&result[i], issue, snap, choose)
	}
	return result, nil
}

// mapIssueControlErr translates orchestrator.ErrBusy into server.ErrBusy so
// internal/server's handlers can branch on it without importing
// internal/orchestrator (package order — CORE-005). Any other error
// (orchestrator.ErrNotFound today) passes through unchanged: the handler
// only distinguishes "is this ErrBusy" from "everything else", mapping the
// latter to 404.
func mapIssueControlErr(err error) error {
	if errors.Is(err, orchestrator.ErrBusy) {
		return server.ErrBusy
	}
	if errors.Is(err, orchestrator.ErrDraining) { // CORE-057 → 409
		return server.ErrDraining
	}
	return err
}

func (a *orchestratorAdapter) CancelIssue(identifier string) error {
	return mapIssueControlErr(a.orch.CancelIssue(identifier))
}

// StopIssue is CancelIssue with a person's reason (#375):
// server.IssueStopper.
func (a *orchestratorAdapter) StopIssue(identifier, reason, by string) error {
	return mapIssueControlErr(a.orch.StopIssue(identifier, reason, by))
}

func (a *orchestratorAdapter) ResumeIssue(identifier string) error {
	err := a.orch.ResumeIssue(identifier)
	if err == nil {
		a.orch.Refresh()
	}
	return mapIssueControlErr(err)
}

func (a *orchestratorAdapter) TerminateIssue(identifier string) error {
	err := a.orch.TerminateIssue(identifier)
	if err == nil {
		a.orch.Refresh()
	}
	return mapIssueControlErr(err)
}

func (a *orchestratorAdapter) ReanalyzeIssue(identifier string) error {
	return mapIssueControlErr(a.orch.ReanalyzeIssue(identifier))
}

func (a *orchestratorAdapter) FetchLogs(ctx context.Context, identifier string) []string {
	return a.logBuf.GetContext(ctx, identifier)
}

// GetSince satisfies server.OrchestratorClient by delegating directly to the
// log buffer's sequence-numbered accessor (CORE-003). logBuf keeps its own
// per-issue lock; this never touches orchestrator.State.
func (a *orchestratorAdapter) GetSince(ctx context.Context, identifier string, epoch uint32, cursor int64, hasCursor bool) ([]string, uint32, int64, bool) {
	return a.logBuf.GetSinceContext(ctx, identifier, epoch, cursor, hasCursor)
}

func (a *orchestratorAdapter) FetchLogIdentifiers() []string {
	return a.logBuf.Identifiers()
}

func (a *orchestratorAdapter) ClearLogs(identifier string) error {
	return a.logBuf.Clear(identifier)
}

func (a *orchestratorAdapter) ClearAllLogs() error {
	return a.logBuf.ClearAll()
}

func (a *orchestratorAdapter) ClearIssueSubLogs(identifier string) error {
	logDir := a.orch.AgentLogDir()
	if logDir == "" {
		return nil
	}
	issueDir := workspace.IssueLogDir(logDir, identifier)
	if err := workspace.AssertContained(logDir, issueDir); err != nil {
		return fmt.Errorf("clear sublogs: %w", err)
	}
	entries, err := os.ReadDir(issueDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		_ = os.Remove(filepath.Join(issueDir, e.Name()))
	}
	return nil
}

func (a *orchestratorAdapter) ClearSessionSublog(identifier, sessionID string) error {
	logDir := a.orch.AgentLogDir()
	if logDir == "" {
		return nil
	}
	// Sanitize both path components to prevent directory traversal.
	safeSess := workspace.SanitizeKey(sessionID)
	p := filepath.Join(workspace.IssueLogDir(logDir, identifier), safeSess+".jsonl")
	if err := workspace.AssertContained(logDir, p); err != nil {
		return fmt.Errorf("clear session sublog: %w", err)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// FetchSubLogs returns parsed Claude Code session logs from CLAUDE_CODE_LOG_DIR.
// The fetcher is selected based on where the issue was last run:
//   - SSH host → SSHSublogFetcher (tar-over-SSH, session IDs from filenames)
//   - local    → LocalSublogFetcher (direct disk read)
//   - Docker   → DockerSublogFetcher (planned)
func (a *orchestratorAdapter) FetchSubLogs(ctx context.Context, identifier string) ([]domain.IssueLogEntry, error) {
	logDir := a.orch.AgentLogDir()
	if logDir == "" {
		return nil, nil
	}
	issueLogDir := workspace.IssueLogDir(logDir, identifier)
	return a.sublogFetcher(identifier).FetchSubLogs(ctx, issueLogDir)
}

// sublogFetcher resolves the correct SublogFetcher for identifier by inspecting
// run history and live running sessions. Returns LocalSublogFetcher when no
// remote host is found.
func (a *orchestratorAdapter) sublogFetcher(identifier string) agent.SublogFetcher {
	// Check currently-running sessions first (most recent wins).
	// Running is keyed by issue ID, not identifier — iterate values.
	snap := a.orch.Snapshot()
	for _, entry := range snap.Running {
		if entry.Issue.Identifier == identifier && entry.WorkerHost != "" {
			return agent.SSHSublogFetcher{Host: entry.WorkerHost}
		}
	}
	// Fall back to run history.
	for _, run := range a.orch.RunHistory() {
		if run.Identifier == identifier && run.WorkerHost != "" {
			return agent.SSHSublogFetcher{Host: run.WorkerHost}
		}
	}
	return agent.LocalSublogFetcher{}
}

func (a *orchestratorAdapter) DispatchReviewer(identifier string) error {
	return mapIssueControlErr(a.orch.DispatchReviewer(identifier))
}

// RefreshAvailableModels implements server.ModelRefresher so the dashboard's
// Settings → Models "Refresh" button can rewrite agent.available_models in
// WORKFLOW.md without an operator hand-edit. Delegates to the same
// mergeAvailableModelsIntoWorkflow helper that powers
// `itervox models refresh`, so CLI and HTTP share one code path.
func (a *orchestratorAdapter) RefreshAvailableModels(ctx context.Context, backend string) (map[string][]server.ModelOption, error) {
	if !IsAcceptedModelBackend(backend) {
		return nil, fmt.Errorf("invalid backend %q (%s)", backend, strings.Join(modelBackendsAccepted(), "|"))
	}
	discovered := discoverModels(backend)
	// CORE-160: fenced like every settings save, persisted as a self-write,
	// then applied in memory — no reload, so no in-flight turn is touched.
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()
	merged, err := mergeAvailableModelsIntoWorkflow(a.workflowPath, discovered)
	if err != nil {
		return nil, err
	}
	live := make(map[string][]config.ModelOption, len(merged))
	for k, list := range merged {
		opts := make([]config.ModelOption, len(list))
		for i, m := range list {
			opts[i] = config.ModelOption{ID: m.ID, Label: m.Label}
		}
		live[k] = opts
	}
	a.orch.SetAvailableModelsCfg(live)
	a.notify()
	out := make(map[string][]server.ModelOption, len(merged))
	for k, list := range merged {
		opts := make([]server.ModelOption, len(list))
		for i, m := range list {
			opts[i] = server.ModelOption{ID: m.ID, Label: m.Label}
		}
		out[k] = opts
	}
	_ = ctx
	return out, nil
}

// MergeLaneRefusal implements server.MergeLaneChecker (guardrails.lanes):
// merge_pr asks the orchestrator's event loop before it merges.
func (a *orchestratorAdapter) MergeLaneRefusal(ctx context.Context, identifier string) string {
	if a.orch == nil {
		return ""
	}
	return a.orch.MergeLaneRefusal(ctx, identifier)
}

// MergeLaneRefusalForPR implements server.MergePRLaneChecker
// (guardrails.lanes.split): a stack split's lower, code-only pull request
// is judged by its own lane while its head is the commit the split pushed.
func (a *orchestratorAdapter) MergeLaneRefusalForPR(ctx context.Context, identifier string, pr int,
	headSHA func(context.Context) (string, error)) (reason, matchHead string) {
	if a.orch == nil {
		return "", ""
	}
	return a.orch.MergeLaneRefusalForPR(ctx, identifier, pr, headSHA)
}

// EmitPRMerged implements server.PRMergedEmitter so the merge_pr action
// handler can fire pr_merged automations after a successful gh merge. P1.
func (a *orchestratorAdapter) EmitPRMerged(ctx context.Context, identifier, prURL string, prNumber int, mergedSHA, baseRef, headRef string) error {
	if a.orch != nil { // #213: the merge happened, whatever the automations do
		a.orch.RecordFeedEvent(orchestrator.FeedEvent{Kind: orchestrator.FeedPRMerged, Identifier: identifier,
			Payload: orchestrator.FeedPayload{PRURL: prURL}})
		a.orch.RecordPROutcome(ctx, orchestrator.PROutcomeReport{PRURL: prURL, State: orchestrator.PROutcomeMerged,
			At: time.Now(), Source: "merge_pr"}) // outcome visibility
	}
	err := a.emitPRMerged(ctx, identifier, prURL, prNumber, mergedSHA, baseRef, headRef)
	if err != nil && a.orch != nil {
		// M6-close BH-M6-2: surface it in the Failures panel, not only the log.
		a.orch.RecordFailure(orchestrator.FailureRecord{
			Kind:       orchestrator.FailureKindAutomation,
			Identifier: identifier,
			Source:     "pr_merged",
			Message:    fmt.Sprintf("pr_merged automations not dispatched after merging PR #%d: %v", prNumber, err),
		})
	}
	return err
}

func (a *orchestratorAdapter) emitPRMerged(ctx context.Context, identifier, prURL string, prNumber int, mergedSHA, baseRef, headRef string) error {
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return fmt.Errorf("fetch issue: %w", err)
	}
	if issue == nil {
		return fmt.Errorf("issue %s not found", identifier)
	}
	dispatch := a.dispatchPRMerged
	if dispatch == nil {
		dispatch = a.orch.DispatchPRMergedAutomations
	}
	dispatch(ctx, *issue, orchestrator.PRMergedEvent{
		PRURL:     prURL,
		PRNumber:  prNumber,
		Branch:    headRef, // trigger.pr_branch (CORE-108)
		BaseRef:   baseRef,
		MergedSHA: mergedSHA,
		MergedAt:  time.Now().UTC(),
	})
	return nil
}

func (a *orchestratorAdapter) CommentOnIssue(ctx context.Context, identifier, body string) error {
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return fmt.Errorf("fetch issue: %w", err)
	}
	if issue == nil {
		return fmt.Errorf("issue %s not found", identifier)
	}
	_, err = a.tr.CreateComment(ctx, issue.ID, tracker.MarkManagedComment(body))
	return err
}

// PostOperatorComment posts a plain operator comment. With the outbox active
// it only enqueues — Enqueue is a local file write and self-locking, so this
// is safe on an HTTP-handler goroutine and never touches orchestrator.State.
// The outbox assigns the comment's idempotency key, so the flusher can retry
// without ever posting it twice. Deliberately NOT MarkManagedComment: see the
// interface doc.
func (a *orchestratorAdapter) PostOperatorComment(ctx context.Context, identifier, body string) (bool, error) {
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		// Every adapter's not-found error satisfies errors.Is(err,
		// tracker.ErrNotFound); %w keeps that so the route can answer 404.
		return false, fmt.Errorf("fetch issue: %w", err)
	}
	if issue == nil {
		return false, fmt.Errorf("fetch issue %s: %w", identifier, tracker.ErrNotFound)
	}
	if a.outboxEnabled && a.ob != nil {
		return true, a.ob.Enqueue(outbox.Entry{
			Kind:       outbox.KindCreateComment,
			IssueID:    issue.ID,
			Identifier: issue.Identifier,
			Body:       body,
			// #115: the operator who wrote it is watching for it, so it
			// skips the push interval.
			Urgent: true,
		})
	}
	_, err = a.tr.CreateComment(ctx, issue.ID, body)
	return false, err
}

func (a *orchestratorAdapter) CreateIssue(
	ctx context.Context,
	identifier string,
	in tracker.NewIssue,
) (*domain.Issue, error) {
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return nil, fmt.Errorf("fetch issue: %w", err)
	}
	if issue == nil {
		return nil, fmt.Errorf("issue %s not found", identifier)
	}
	created, err := a.tr.CreateIssue(ctx, issue.ID, in)
	if tracker.PartialCreate(created, err) && a.orch != nil {
		// The agent is told (the action answers with a warning); the
		// operator sees it with the recent failures.
		a.orch.RecordPartialCreate(created, err, "agent_create_issue")
	}
	return created, err
}

func (a *orchestratorAdapter) UpdateIssueState(ctx context.Context, identifier, stateName string) error {
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return fmt.Errorf("fetch issue: %w", err)
	}
	if issue == nil {
		return fmt.Errorf("issue %s not found", identifier)
	}
	// #177: an agent's move of its own issue waits for the issue's running
	// worker to exit, so reconciliation does not stop that worker before it
	// has finished its post-run work. The orchestrator applies it (and
	// records the status change) after the exit. A person's move (the
	// dashboard) is never deferred: it stops the worker, as it always did.
	if server.IssueStatusSource(ctx) == server.IssueStatusSourceAgent && a.orch.DeferAgentStateMove(ctx, orchestrator.DeferredStateMove{
		IssueID: issue.ID, Identifier: identifier, TargetState: stateName, FromState: issue.State,
	}) {
		return nil
	}
	if err := a.tr.UpdateIssueState(ctx, issue.ID, stateName); err != nil {
		return err
	}
	source := orchestrator.StatusSourceDashboard
	if server.IssueStatusSource(ctx) == server.IssueStatusSourceAgent {
		source = orchestrator.StatusSourceWorkerLifecycle
	}
	change := orchestrator.IssueStatusChange{
		Identifier: identifier,
		FromState:  issue.State,
		ToState:    stateName,
		Source:     source,
	}
	snap := a.orch.Snapshot()
	if live := snap.Running[issue.ID]; live != nil {
		change.ProfileName = live.ProfileName
		change.Backend = live.Backend
		change.WorkerHost = live.WorkerHost
		if live.AutomationID != "" && server.IssueStatusSource(ctx) == server.IssueStatusSourceAgent {
			change.Source = orchestrator.StatusSourceAutomation
			change.AutomationID = live.AutomationID
			change.TriggerType = live.TriggerType
		}
	}
	a.orch.RecordIssueStatusChange(change)
	return nil
}

// AckFailures implements server.FailureAcker (CORE-175).
func (a *orchestratorAdapter) AckFailures(identifier string, upTo time.Time) error {
	err := a.orch.AckFailures(identifier, upTo)
	if errors.Is(err, orchestrator.ErrNoWorkerFailure) {
		return server.ErrNoWorkerFailure
	}
	return mapIssueControlErr(err)
}
