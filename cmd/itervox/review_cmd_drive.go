package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/prwatch"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// reviewStartWait is how long a review waits for its first reviewer to
// start before it counts the dispatch as refused.
var reviewStartWait = 30 * time.Second // var: tests shorten it

// noVerdictPrefix opens the reason the orchestrator records for a
// reviewer that left no readable verdict (finishedVerdict).
const noVerdictPrefix = "no parseable verdict recorded"

// reviewSession is one `itervox review`.
type reviewSession struct {
	opts    reviewOptions
	deps    reviewDeps
	started time.Time
	ref     prwatch.PRRef
	gh      *prwatch.Client
	pr      prwatch.PullRequest
	head    string
	cfg     *config.Config
	dir     string
	issue   domain.Issue
}

// finish sets the outcome on sum.
func (s *reviewSession) finish(sum reviewSummary, status string, code int, message string) reviewSummary {
	sum.Status, sum.ExitCode, sum.Message = status, code, message
	sum.DurationMs = time.Since(s.started).Milliseconds()
	return sum
}

// resolveReviewPR reads --pr (a number, with --repo or $GITHUB_REPOSITORY,
// or a pull request URL).
func resolveReviewPR(pr, repo string) (prwatch.PRRef, error) {
	if ref, ok := prwatch.ParsePRURL(pr); ok {
		return ref, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(pr, "#"))
	if err != nil || n <= 0 {
		return prwatch.PRRef{}, fmt.Errorf("--pr %q is neither a pull request number nor its URL", pr)
	}
	repo = cmp.Or(repo, os.Getenv("GITHUB_REPOSITORY"))
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return prwatch.PRRef{}, errors.New("--repo OWNER/NAME is required outside GitHub Actions")
	}
	return prwatch.PRRef{Host: "github.com", Owner: owner, Repo: name, Number: n}, nil
}

// executeReview reviews the pull request and returns its summary.
func executeReview(ctx context.Context, opts reviewOptions, deps reviewDeps, token string) reviewSummary {
	s := &reviewSession{opts: opts, deps: deps, started: time.Now()}
	sum := reviewSummary{PR: opts.pr}
	ref, err := resolveReviewPR(opts.pr, opts.repo)
	if err != nil {
		return s.finish(sum, "config_error", runExitConfig, err.Error())
	}
	s.ref = ref
	sum.PR = fmt.Sprintf("%s/%s#%d", ref.Owner, ref.Repo, ref.Number)
	cfg, err := config.LoadWith(opts.workflow, config.LoadOptions{OwnWorkspaces: true})
	unsetReviewTokens() // the configuration resolved its $VARs; from here on no token is in the environment
	if err == nil {
		err = config.ValidateDispatch(cfg)
	}
	if err != nil {
		return s.finish(sum, "config_error", runExitConfig, "configuration error: "+err.Error())
	}
	if cfg.Agent.ReviewerProfile == "" {
		return s.finish(sum, "config_error", runExitConfig, "no reviewer is configured: set agent.reviewer_profile (or agent.reviewer_profiles)")
	}
	state := cfg.Tracker.CompletionState
	if state == "" && len(cfg.Tracker.TerminalStates) > 0 {
		state = cfg.Tracker.TerminalStates[0]
	}
	if state == "" {
		return s.finish(sum, "config_error", runExitConfig, "set tracker.completion_state or tracker.terminal_states: the review's issue is held in one")
	}
	if token == "" && opts.post {
		return s.finish(sum, "config_error", runExitConfig, "no GitHub token to post the review with: set GH_TOKEN or GITHUB_TOKEN (or use --post=false)")
	}
	s.cfg = cfg
	s.gh = deps.github(token)
	if s.pr, err = s.gh.PR(ctx, ref); err != nil {
		return s.finish(sum, "failed", runExitFailed, "read the pull request: "+err.Error())
	}
	sum.URL, sum.Title, sum.Base = s.pr.HTMLURL, s.pr.Title, s.pr.Base.Ref
	switch {
	case s.pr.State != "open":
		return s.finish(sum, "nothing_to_do", runExitOK, "the pull request is "+cmp.Or(s.pr.State, "not open"))
	case s.pr.FromFork():
		head := "an unknown repository"
		if s.pr.Head.Repo != nil {
			head = s.pr.Head.Repo.FullName
		}
		return s.finish(sum, "refused", runExitConfig, "the pull request's head is in "+head+": itervox review runs only on branches of this repository")
	}
	s.head = cmp.Or(opts.headSHA, s.pr.Head.SHA)
	sum.HeadSHA = s.head
	if !isFullSHA(s.head) {
		return s.finish(sum, "failed", runExitFailed, "the pull request names no head commit")
	}
	if !strings.EqualFold(s.head, s.pr.Head.SHA) {
		sum.Warnings = append(sum.Warnings, fmt.Sprintf("the pull request's head moved to %s since; this review is of %s", s.pr.Head.SHA, s.head))
	}
	workflowAbs, err := filepath.Abs(opts.workflow)
	if err != nil {
		return s.finish(sum, "config_error", runExitConfig, err.Error())
	}
	if s.dir, err = workspace.CheckoutRoot(ctx, filepath.Dir(workflowAbs)); err != nil {
		return s.finish(sum, "config_error", runExitConfig, err.Error())
	}
	if err := workspace.ExcludeRunDir(ctx, s.dir); err != nil {
		slog.Warn("review: could not exclude .itervox/run from git", "error", err)
	}
	workspace.GuardRunWorktrees(s.dir)
	switch keys, err := reviewCredentialKeys(ctx, s.dir); {
	case err != nil:
		return s.finish(sum, "failed", runExitFailed, err.Error())
	case len(keys) > 0:
		return s.finish(sum, "refused", runExitConfig, "the checkout's git configuration holds credentials ("+strings.Join(keys, ", ")+
			"), which the reviewers could read there: check out with persist-credentials: false")
	}
	if err := reviewCommitsPresent(ctx, s.dir, s.head, s.pr.Base.Ref, ref.Number); err != nil {
		return s.finish(sum, "failed", runExitFailed, err.Error())
	}
	if s.issue, err = s.reviewIssue(ctx, state); err != nil {
		return s.finish(sum, "failed", runExitFailed, err.Error())
	}
	release, err := lockRunIssue(s.dir, "review-"+s.issue.Identifier)
	if err != nil {
		return s.finish(sum, "failed", runExitFailed, err.Error())
	}
	defer release()
	runner := deps.runner(cfg)
	if deps.validateAgent {
		if err := validateReviewerCLIs(cfg); err != nil {
			return s.finish(sum, "config_error", runExitConfig, err.Error())
		}
	}
	narrowReviewConfig(cfg, opts.timeout, s.pr.Base.Ref)
	return s.run(ctx, runner, sum)
}

// validateReviewerCLIs checks the CLI of every reviewer in the chain: they
// are the only agents a review runs, so each must be there (a missing one
// is a configuration error, where the daemon only warns about a profile's)
// and the implementer's (agent.command) need not be. A profile without a
// command runs agent.command, with agent.backend.
func validateReviewerCLIs(cfg *config.Config) error {
	checked := map[string]struct{}{}
	for _, name := range orchestrator.ReviewerProfileChain(cfg) {
		p, ok := cfg.Agent.Profiles[name]
		if !ok {
			return fmt.Errorf("reviewer profile %q is not in agent.profiles", name)
		}
		command, backend := p.Command, p.Backend
		if command == "" {
			command, backend = cfg.Agent.Command, cmp.Or(backend, cfg.Agent.Backend)
		}
		backend = configuredBackend(command, backend)
		if _, done := checked[backend+"\x00"+command]; done {
			continue
		}
		checked[backend+"\x00"+command] = struct{}{}
		if err := validateBackend(backend, "", map[string]struct{}{}, &config.Config{Agent: config.AgentConfig{Command: command}}); err != nil {
			return fmt.Errorf("reviewer %s: %w", name, err)
		}
	}
	return nil
}

// reviewCredentialKeys names the git configuration keys of the checkout
// that carry credentials: an http.<url>.extraheader (actions/checkout
// persists the job's token as one unless persist-credentials: false) and a
// remote URL with a password in it. The review's worktree shares that
// configuration, so the reviewers could read them. Names only: a value is
// never returned or printed.
func reviewCredentialKeys(ctx context.Context, dir string) ([]string, error) {
	var keys []string
	out, err := gitexec.Command(ctx, dir, "config", "--name-only", "--get-regexp", `^http\..*\.extraheader$`).Output()
	if err := configLookupErr(err); err != nil {
		return nil, err
	}
	keys = append(keys, strings.Fields(string(out))...)
	out, err = gitexec.Command(ctx, dir, "config", "--null", "--get-regexp", `^remote\..*\.url$`).Output()
	if err := configLookupErr(err); err != nil {
		return nil, err
	}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		name, value, _ := strings.Cut(entry, "\n")
		if u, err := url.Parse(value); err == nil && u.User != nil {
			if _, hasPassword := u.User.Password(); hasPassword {
				keys = append(keys, name)
			}
		}
	}
	return keys, nil
}

// configLookupErr is err of a `git config --get-regexp`, except that
// finding nothing (exit 1) is no error.
func configLookupErr(err error) error {
	var exitErr *exec.ExitError
	if err == nil || (errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
		return nil
	}
	return fmt.Errorf("read the checkout's git configuration: %w", err)
}

// reviewCommitsPresent checks the checkout has what the review reads: the
// head commit and origin's copy of the base branch (the reviewer's diff is
// taken against it). itervox review never fetches (it holds the GitHub
// token, which must not reach git's configuration); the Action fetches
// both before it runs.
func reviewCommitsPresent(ctx context.Context, dir, head, base string, number int) error {
	if err := gitexec.Command(ctx, dir, "cat-file", "-e", head+"^{commit}").Run(); err != nil {
		return fmt.Errorf("commit %s is not in this checkout: fetch the pull request's head first (git fetch origin pull/%d/head)", head, number)
	}
	if err := gitexec.Command(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+base).Run(); err != nil {
		return fmt.Errorf("origin/%s is not in this checkout: fetch the base branch first (git fetch origin %s)", base, base)
	}
	return nil
}

// reviewIssue is the issue the reviewers read: the linked issue (--issue,
// read once from the tracker) or the pull request itself. Either way it is
// held in state (the completion state): an in-memory copy the real tracker
// never sees, in a state from which nothing dispatches an implementer.
func (s *reviewSession) reviewIssue(ctx context.Context, state string) (domain.Issue, error) {
	if s.opts.issue != "" {
		tr, err := s.deps.tracker(s.cfg)
		if err != nil {
			return domain.Issue{}, fmt.Errorf("tracker: %w", err)
		}
		got, err := fetchRunIssue(ctx, tr, s.opts.issue)
		if err != nil {
			return domain.Issue{}, err
		}
		issue := *got
		issue.State, issue.BranchName = state, nil // the review's worktree is the pull request's head
		return issue, nil
	}
	n := strconv.Itoa(s.ref.Number)
	body, url := s.pr.Body, s.pr.HTMLURL
	return domain.Issue{ID: "pr-" + n, Identifier: "PR-" + n, Title: s.pr.Title, Description: &body, URL: &url, State: state}, nil
}

// narrowReviewConfig narrows the loaded config to one review: one agent at
// a time, a turn timeout below --timeout, the diff taken against the pull
// request's base, and no hooks: they would run the pull request's own code
// (its package scripts, its Makefile) outside any sandbox with the job's
// environment.
func narrowReviewConfig(cfg *config.Config, timeout time.Duration, base string) {
	applyRunConfig(cfg, timeout)
	cfg.Hooks.AfterCreate, cfg.Hooks.BeforeRun, cfg.Hooks.AfterRun, cfg.Hooks.BeforeRemove = "", "", "", ""
	cfg.Hooks.AfterRunRequired = false
	cfg.Workspace.BaseBranch = base
}

// run drives the daemon's orchestrator over the in-memory issue: it
// dispatches the reviewer chain, waits until the quorum closes (or the
// review ends without one), stops it and classifies the result.
func (s *reviewSession) run(ctx context.Context, runner agent.Runner, sum reviewSummary) reviewSummary {
	mem := tracker.NewMemoryTracker([]domain.Issue{s.issue}, s.cfg.Tracker.ActiveStates, s.cfg.Tracker.TerminalStates)
	orch := orchestrator.New(s.cfg, mem, runner, &workspace.ReviewCheckout{Dir: s.dir, Head: s.head})
	logBuf := logbuffer.New()
	staging := stageIssueLogs(logBuf, s.opts.logDir)
	orch.SetLogBuffer(logBuf)
	orch.SetAppSessionID(newAppSessionID())
	orch.SetOneShot(orchestrator.OneShot{}) // run mode: guardrail approvals fail closed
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
		defer failFastOnPanic("review-orchestrator")
		done <- orch.Run(loopCtx)
	}()
	var stopErr error
	if err := orch.DispatchReviewer(s.issue.Identifier); err != nil {
		stopErr = err
	}
	slog.Info("review: started", "pr", sum.PR, "head", s.head, "base", s.pr.Base.Ref)
	dispatched := time.Now()
	tick := time.NewTicker(runSettlePoll)
	defer tick.Stop()
	for stopErr == nil && !reviewSettled(orch.Snapshot(), s.issue, time.Since(dispatched)) {
		select {
		case <-runCtx.Done():
			stopErr = runCtx.Err()
		case <-wake:
		case <-tick.C:
		}
	}
	stopLoop()
	<-done // joins the reviewers
	flushIssueLogs(logBuf, issueLogFlushTimeout, issueLogCloseTimeout)
	if staging != "" {
		copyRedactedIssueLogs(staging, filepath.Join(s.opts.logDir, "issues"))
		_ = os.RemoveAll(staging)
	}
	return s.classify(ctx, orch.Snapshot(), orch.RunHistory(), stopErr, ctx.Err() != nil, sum)
}

// reviewSettled reports whether the review is over: its quorum closed, it
// asked for input or was paused, its reviewer ended without a verdict and
// no retry is waiting, or no reviewer started within reviewStartWait. A
// chain's next reviewer is dispatched in the same event as the previous
// one's exit, so a chain in progress is always a running entry.
func reviewSettled(snap orchestrator.State, issue domain.Issue, since time.Duration) bool {
	if _, ok := snap.ReviewOutcomes[issue.Identifier]; ok {
		return true
	}
	if snap.InputRequiredIssues[issue.Identifier] != nil || snap.PauseReasons[issue.Identifier] != "" {
		return true
	}
	if _, running := snap.Running[issue.ID]; running {
		return false
	}
	if _, retrying := snap.RetryAttempts[issue.ID]; retrying {
		return false
	}
	if _, started := snap.LatestRun[issue.ID]; started {
		return true
	}
	return since > reviewStartWait
}

// classify turns the final state into the summary, posting the review
// when it has a verdict to post.
func (s *reviewSession) classify(ctx context.Context, snap orchestrator.State, history []orchestrator.CompletedRun, stopErr error, interrupted bool, sum reviewSummary) reviewSummary {
	ident := s.issue.Identifier
	for _, h := range history {
		if h.Identifier == ident {
			sum.InputTokens += h.InputTokens
			sum.OutputTokens += h.OutputTokens
		}
	}
	if spend, ok := snap.Spend.Issues[ident]; ok && spend.CostKnown {
		c := spend.CostUSD
		sum.CostUSD = &c
	}
	verdicts := snap.ReviewVerdicts[ident]
	for _, v := range verdicts {
		sum.Reviewers = append(sum.Reviewers, runReviewer{Profile: v.Profile, Verdict: v.Verdict, Reasons: v.Reasons})
		sum.Comments += len(v.Comments)
	}
	outcome, closed := snap.ReviewOutcomes[ident]
	switch {
	case interrupted:
		return s.finish(sum, "failed", runExitFailed, "interrupted by a signal")
	case errors.Is(stopErr, context.DeadlineExceeded):
		return s.finish(sum, "failed", runExitFailed, fmt.Sprintf("timed out after %s", s.opts.timeout))
	case stopErr != nil:
		return s.finish(sum, "failed", runExitFailed, "the reviewer could not be dispatched: "+stopErr.Error())
	case snap.PauseReasons[ident] == orchestrator.PauseReasonBudgetExceeded:
		return s.finish(sum, "budget_exceeded", runExitBudget, "agent.budget reached")
	case snap.InputRequiredIssues[ident] != nil:
		return s.finish(sum, "failed", runExitFailed, "a reviewer asked a question instead of reviewing")
	case !closed || len(verdicts) == 0:
		if _, started := snap.LatestRun[s.issue.ID]; !started {
			return s.finish(sum, "failed", runExitFailed, "no reviewer started: "+cmp.Or(orchestrator.IneligibleReason(s.issue, snap, s.cfg), "the dispatch was refused"))
		}
		return s.finish(sum, "failed", runExitFailed, failureMessage(snap, s.issue, "without a verdict"))
	}
	for _, v := range verdicts {
		for _, r := range v.Reasons {
			if strings.HasPrefix(r, noVerdictPrefix) {
				return s.finish(sum, "failed", runExitFailed, "reviewer "+v.Profile+" recorded no verdict ("+r+"); nothing was posted")
			}
		}
	}
	sum.Verdict = orchestrator.ReviewVerdictApprove
	if outcome.Blocked {
		sum.Verdict = orchestrator.ReviewVerdictBlock
	}
	if !s.opts.post {
		return s.finish(sum, "reviewed", runExitOK, "reviewed; not posted (--post=false)")
	}
	url, event, err := s.postReview(ctx, verdicts, outcome)
	if err != nil {
		return s.finish(sum, "failed", runExitFailed, "posting the review failed: "+err.Error())
	}
	sum.ReviewURL, sum.ReviewEvent = url, event
	return s.finish(sum, "reviewed", runExitOK, "review posted")
}
