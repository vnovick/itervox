package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/workspace"
)

// runFinalizeTimeout bounds the git and tracker work after the agents
// stopped (push, the question's handoff commit).
const runFinalizeTimeout = 2 * time.Minute

// run drives the daemon's orchestrator, fed only this issue, until the run
// settles, then stops it and turns the final state into the summary.
//
// The orchestrator keeps its single-goroutine event loop: this goroutine
// only reads Snapshot() and RunHistory(), and its only inputs are the
// candidate list (singleIssueTracker) and the OneShot hooks set before Run.
func (s *runSession) run(ctx context.Context, runner agent.Runner) runSummary {
	single := &singleIssueTracker{Tracker: s.tr, issueID: s.issue.ID, active: s.cfg.Tracker.ActiveStates}
	orch := orchestrator.New(s.cfg, single, runner, s.ws)
	single.running = func() bool {
		_, ok := orch.Snapshot().Running[s.issue.ID]
		return ok
	}
	logBuf := logbuffer.New()
	staging := stageIssueLogs(logBuf, s.opts.logDir)
	orch.SetLogBuffer(logBuf)
	orch.SetAppSessionID(newAppSessionID())
	// The plan gate holds a labelled issue without an approved plan here
	// too (reported as plan_required); run does not draft plans.
	plans := planStoreFor(s.cfg.WorkflowPath)
	seedPlanGate(orch, s.cfg.Agent.PlanRequiredLabels, plans)
	seedSplitHolds(orch, plans)                       // #388: a split parent owed a hold write waits here too
	orch.SetPlanChecksSource(planChecksSource(plans)) // an approved plan's checks, as in the daemon
	if profilesUseVerify(s.cfg) {
		// Signed checks, as in the daemon. Only when a profile has verify:
		// `itervox run` works in the user's own checkout, which must not
		// gain a key or .itervox/.gitignore for a feature it does not use.
		setupAttestation(orch, s.opts.workflow)
	}
	var spendBefore orchestrator.Spend
	if s.opts.logDir != "" {
		spendPath := filepath.Join(s.opts.logDir, "issue_spend.json")
		if ledger, err := orchestrator.ReadSpendFile(spendPath); err == nil {
			spendBefore = ledger.Issues[s.issue.Identifier]
		}
		orch.SetSpendFile(spendPath) // agent.budget (#136) counts across runs that share --log-dir
		// #368: the label transitions' ledger, so an edit a run could not
		// write is retried by the next run that shares --log-dir.
		orch.SetLabelTransitionsFile(filepath.Join(s.opts.logDir, "label_transitions.json"))
	}
	if s.deps.guardrailExe != "" {
		orch.SetGuardrailExecutable(s.deps.guardrailExe)
	}
	var approved []string
	if s.opts.approve != "" {
		approved = []string{s.opts.approve}
	}
	orch.SetOneShot(orchestrator.OneShot{
		OpenPR:              s.openPR,
		Resume:              s.resumeContext(ctx),
		ReplyHint:           runReplyHint,
		PreApprovedCommands: approved,
		OnApprovalRefused:   s.noteRefused,
	})
	orch.OnDispatch = func(string) { single.dispatched.Store(true) }
	wake := make(chan struct{}, 1)
	orch.OnStateChange = func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	runCtx, cancelTimeout := ctx, context.CancelFunc(func() {})
	if s.opts.timeout > 0 {
		runCtx, cancelTimeout = context.WithTimeout(ctx, s.opts.timeout)
	}
	defer cancelTimeout()
	loopCtx, stopLoop := context.WithCancel(runCtx)
	defer stopLoop()
	done := make(chan error, 1)
	go func() {
		defer failFastOnPanic("run-orchestrator")
		done <- orch.Run(loopCtx)
	}()
	slog.Info("run: started", "issue", s.issue.Identifier, "branch_base", s.base, "worktree", s.opts.worktree)

	tick := time.NewTicker(runSettlePoll)
	defer tick.Stop()
	var stopErr error
	for stopErr == nil && !runSettled(orch.Snapshot(), s.issue, single.fetches.Load()) {
		select {
		case <-runCtx.Done():
			stopErr = runCtx.Err()
		case <-wake:
		case <-tick.C:
		}
	}
	// #368: the run's issue is managed; a move into a transition's state
	// during the run (the worker's completion_state, the agent's
	// move_state) is applied before the loop stops, as the daemon would.
	var labelWarning string
	if stopErr == nil && len(s.cfg.Tracker.LabelTransitions) > 0 {
		labelWarning = settleRunLabelTransitions(runCtx, orch, s.issue.ID, wake, s.opts.logDir != "")
	}
	stopLoop()
	<-done // joins the workers and every tracker write they started
	flushIssueLogs(logBuf, issueLogFlushTimeout, issueLogCloseTimeout)
	if staging != "" {
		copyRedactedIssueLogs(staging, filepath.Join(s.opts.logDir, "issues"))
		_ = os.RemoveAll(staging)
	}

	fctx, cancel := context.WithTimeout(context.Background(), runFinalizeTimeout)
	defer cancel()
	sum := s.classify(orch.Snapshot(), orch.RunHistory(), spendBefore, stopErr, ctx.Err() != nil)
	if labelWarning != "" {
		sum.Warnings = append(sum.Warnings, labelWarning)
	}
	return s.finalize(fctx, sum)
}

// classify turns the final state into the summary and exit code.
func (s *runSession) classify(snap orchestrator.State, history []orchestrator.CompletedRun, spendBefore orchestrator.Spend, stopErr error, interrupted bool) runSummary {
	sum := s.newSummary()
	ident := s.issue.Identifier
	var impl *orchestrator.CompletedRun
	for i := range history {
		h := history[i]
		if h.Identifier != ident {
			continue
		}
		sum.InputTokens += h.InputTokens
		sum.OutputTokens += h.OutputTokens
		if h.Kind == "reviewer" {
			continue
		}
		sum.Turns += h.TurnCount
		impl = &history[i]
		if h.BranchName != "" {
			sum.Branch = h.BranchName
		}
		if h.PRURL != "" {
			sum.PRURL = h.PRURL
		}
	}
	if spend, ok := snap.Spend.Issues[ident]; ok && spend.CostKnown {
		c := spend.CostUSD - spendBefore.CostUSD
		sum.CostUSD = &c
	}
	for _, v := range snap.ReviewVerdicts[ident] {
		sum.Reviewers = append(sum.Reviewers, runReviewer{Profile: v.Profile, Verdict: v.Verdict, Reasons: v.Reasons})
	}
	if outcome, ok := snap.ReviewOutcomes[ident]; ok && len(sum.Reviewers) > 0 {
		sum.ReviewOutcome = map[bool]string{true: "blocked", false: "passed"}[outcome.Blocked]
	}
	if sum.Branch == "" {
		sum.Branch = workspace.GetCurrentBranch(context.Background(), s.ws.ResolvePath(ident))
	}

	switch {
	case interrupted:
		return s.finish(sum, "failed", runExitFailed, "interrupted by a signal")
	case errors.Is(stopErr, context.DeadlineExceeded):
		return s.finish(sum, "failed", runExitFailed, fmt.Sprintf("timed out after %s", s.opts.timeout))
	case snap.InputRequiredIssues[ident] != nil:
		sum.Question = snap.InputRequiredIssues[ident].Context
		sum.ApprovalCommands = s.refusedCommands()
		sum.asked = impl != nil && impl.Status == "input_required"
		msg := "the agent asked a question"
		if len(sum.ApprovalCommands) > 0 {
			msg = "approval needed for `" + strings.Join(sum.ApprovalCommands, "`, `") + "`"
		}
		return s.finish(sum, "needs_input", runExitNeedsInput, msg)
	case snap.PauseReasons[ident] == orchestrator.PauseReasonBudgetExceeded:
		return s.finish(sum, "budget_exceeded", runExitBudget, "agent.budget reached; the issue is paused")
	case impl == nil:
		reason := orchestrator.IneligibleReason(s.issue, snap, s.cfg)
		if reason == "" {
			reason = "not dispatched"
		}
		return s.finish(sum, "nothing_to_do", runExitOK, "the issue was not dispatched: "+reason)
	case impl.Status == "succeeded" && sum.PRURL != "":
		return s.finish(sum, "pr_opened", runExitOK, "pull request opened")
	case impl.Status == "succeeded":
		return s.finish(sum, "succeeded", runExitOK, "the run succeeded with no pull request (no changes to propose)")
	}
	return s.finish(sum, "failed", runExitFailed, failureMessage(snap, s.issue, impl.Status))
}

// failureMessage is why the run failed: the pending retry's error, the
// issue's latest recorded failure, or its last run's status.
func failureMessage(snap orchestrator.State, issue domain.Issue, status string) string {
	if r := snap.RetryAttempts[issue.ID]; r != nil && r.Error != nil && *r.Error != "" {
		return "the run failed: " + *r.Error
	}
	for i := len(snap.RecentFailures) - 1; i >= 0; i-- {
		if f := snap.RecentFailures[i]; f.Identifier == issue.Identifier && f.Message != "" {
			return "the run failed: " + f.Message
		}
	}
	if reason := snap.PauseReasons[issue.Identifier]; reason != "" {
		return "the run stopped: " + reason
	}
	return "the run ended " + status
}

// runLabelSettleTimeout bounds how long `itervox run` waits, after its run
// settled, for the label transitions of the run's issue (#368).
var runLabelSettleTimeout = 30 * time.Second // var: tests shorten it

// settleRunLabelTransitions keeps the loop polling until the run's issue
// has been read since the run settled and no label edit is owed or in
// flight for it, bounded by runLabelSettleTimeout. It returns a warning for
// the summary when an edit is still owed (failing, or not reached in time),
// "" otherwise. Reads Snapshot only; the loop does the work.
func settleRunLabelTransitions(ctx context.Context, orch *orchestrator.Orchestrator, issueID string, wake <-chan struct{}, ledger bool) string {
	since := time.Now()
	deadline := time.NewTimer(runLabelSettleTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(runSettlePoll)
	defer tick.Stop()
	for {
		snap := orch.Snapshot()
		// A retry waiting (or a run started again) means the issue is
		// still being worked: nothing to settle, and the wait must not let
		// another agent run start.
		_, retry := snap.RetryAttempts[issueID]
		_, running := snap.Running[issueID]
		if retry || running || runLabelsSettled(snap, issueID, since) {
			return ""
		}
		orch.Refresh()
		select {
		case <-ctx.Done():
			return runLabelWarning(orch.Snapshot(), issueID, "the run was stopped", ledger)
		case <-deadline.C:
			return runLabelWarning(orch.Snapshot(), issueID, "not settled within "+runLabelSettleTimeout.String(), ledger)
		case <-wake:
		case <-tick.C:
		}
	}
}

// runLabelsSettled reports whether nothing is left to do for the issue's
// label transitions: it is not watched, or nothing is owed for it and a
// by-ID read launched at or after since returned THIS issue (its own
// ReadAt: a read of other watched issues, a failed read or one that left
// it out never counts), or its recorded state is terminal (never read
// again).
func runLabelsSettled(snap orchestrator.State, issueID string, since time.Time) bool {
	w, ok := snap.LabelWatch[issueID]
	if !ok {
		return true
	}
	if w.Owed != "" {
		return false
	}
	if slices.ContainsFunc(snap.TerminalStates, func(t string) bool { return strings.EqualFold(t, w.State) }) {
		return true
	}
	return !w.ReadAt.IsZero() && !w.ReadAt.Before(since)
}

// runLabelWarning names an owed edit the run leaves behind.
func runLabelWarning(snap orchestrator.State, issueID, why string, ledger bool) string {
	w, ok := snap.LabelWatch[issueID]
	if !ok || w.Owed == "" {
		return "label transitions: " + why + "; the issue's state after the run was not read, so a transition may not have been applied"
	}
	msg := "label transition for " + w.Owed + " not applied (" + why + ")"
	if w.LastError != "" {
		msg += ": " + w.LastError
	}
	if ledger {
		return msg + "; the next run with this --log-dir retries it"
	}
	return msg + "; it is not retried (no --log-dir)"
}
