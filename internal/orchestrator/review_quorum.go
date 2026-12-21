package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// Review verdict values a reviewer may emit.
const (
	ReviewVerdictApprove = "approve"
	ReviewVerdictBlock   = "block"
)

// ReviewVerdictFileName is the file a reviewer writes its verdict to, inside
// the per-issue review directory. A file rather than an HTTP action because
// the existing agent-action surface is token-scoped and would need a new
// endpoint, whereas the handoff mechanism already establishes "agent writes a
// file at a documented path, orchestrator reads it after the run" as the way
// a worker returns structured output.
const ReviewVerdictFileName = "verdict.json"

// ReviewVerdict is one reviewer's judgement on one issue.
type ReviewVerdict struct {
	// Profile is the reviewer profile that produced this verdict. It is the
	// dedup key: a profile that somehow runs twice replaces its own earlier
	// verdict rather than getting two votes.
	Profile string `json:"profile"`
	// Verdict is ReviewVerdictApprove or ReviewVerdictBlock. Any
	// unrecognized value is treated as a block by NormalizeReviewVerdict —
	// see that function for why.
	Verdict string `json:"verdict"`
	// Reasons is the reviewer's rationale, surfaced to the operator. Not
	// interpreted by the quorum.
	Reasons []string `json:"reasons,omitempty"`
	// Comments are line-level findings (#79), posted on the issue with the
	// verdict so the implementer can address them. Not interpreted by the
	// quorum.
	Comments []ReviewComment `json:"comments,omitempty"`
	// RecordedAt is when the orchestrator ingested the verdict.
	RecordedAt time.Time `json:"recordedAt"`
	// Backend is the backend the reviewer ran on, stamped by the event loop
	// when it records the verdict (never read from the verdict file): a
	// guardrails.lanes second_opinion merge needs one other than the
	// writer's.
	Backend string `json:"backend,omitempty"`
}

// NormalizeReviewVerdict maps a raw verdict string to one of the two accepted
// values, defaulting to block.
//
// Fail-closed is the only safe default here: a reviewer that crashed, wrote
// malformed JSON, or emitted a value we do not understand has NOT approved
// anything. Treating an unparseable verdict as approval would turn every
// reviewer bug into a silent auto-approve, which is the precise failure mode
// a review gate exists to prevent.
func NormalizeReviewVerdict(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), ReviewVerdictApprove) {
		return ReviewVerdictApprove
	}
	return ReviewVerdictBlock
}

// ReviewComment is one line-level review finding.
type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Body string `json:"body"`
	// Priority ranks the finding: "P0" (must fix, blocks merge), "P1"
	// (should fix before merge), "P2" (fix soon) or "P3" (nit). Optional.
	// Decoding accepts any JSON value (reviewPriority: a string is
	// normalized, an integer 0..3 is "P0".."P3") and anything unrecognized
	// becomes "" (unprioritised), never an error. A "P0" comment turns an
	// approve into a block (EffectiveReviewVerdict).
	Priority string `json:"priority,omitempty"`
}

// ReviewOutcome is the combined result of every reviewer that ran.
type ReviewOutcome struct {
	// Blocked is the gate decision.
	Blocked bool
	// Approvals / Blocks are the vote counts behind that decision.
	Approvals int
	Blocks    int
	// Quorum is the rule that produced it, echoed for operator-visible
	// explanation ("blocked 1/3 under any_block").
	Quorum string
}

// EvaluateReviewQuorum combines verdicts under the given quorum rule. It is a
// pure function.
//
// An empty verdict set is NOT blocked: no reviewer ran, so there is nothing to
// gate on. That is distinct from "reviewers ran and all approved", and callers
// that need to tell those apart should check len(verdicts) themselves — the
// caller in this codebase only dispatches the gate after at least one reviewer
// has completed.
func EvaluateReviewQuorum(verdicts []ReviewVerdict, quorum string) ReviewOutcome {
	out := ReviewOutcome{Quorum: quorum}
	for _, v := range verdicts {
		if EffectiveReviewVerdict(v) == ReviewVerdictBlock {
			out.Blocks++
			continue
		}
		out.Approvals++
	}
	if len(verdicts) == 0 {
		return out
	}

	switch quorum {
	case config.ReviewQuorumUnanimous:
		// Every reviewer must block. One dissenting approval lets it through.
		out.Blocked = out.Blocks == len(verdicts)
	case config.ReviewQuorumMajority:
		out.Blocked = out.Blocks*2 > len(verdicts)
	default:
		// config.ReviewQuorumAnyBlock, and any unrecognized value. Config
		// validation normalizes unknown values at load time; defaulting to
		// the strictest rule here means a State assembled outside the loader
		// still fails closed.
		out.Blocked = out.Blocks > 0
	}
	return out
}

// ReviewerProfileChain returns the ordered reviewer profiles for a config,
// falling back to the single ReviewerProfile when the list form is unset.
// Blank entries are dropped so a stray "- " in YAML cannot dispatch a
// nameless reviewer.
func ReviewerProfileChain(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	source := cfg.Agent.ReviewerProfiles
	if len(source) == 0 {
		if cfg.Agent.ReviewerProfile == "" {
			return nil
		}
		source = []string{cfg.Agent.ReviewerProfile}
	}
	out := make([]string, 0, len(source))
	for _, p := range source {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	// Reviewer fan-out is ENABLED as of #58. It was gated behind a
	// truncate-to-one for the v0.2.1 release while two lifecycle defects were
	// unfixed; both are now closed and pinned by tests:
	//
	//  1. The chain never advanced. advanceReviewChainForIssue was reached
	//     only from a TerminalSucceeded branch guarded on
	//     `liveEntry != nil && liveEntry.Kind == "reviewer"`. With
	//     tracker.completion_state set, the worker moves the issue terminal,
	//     so ReconcileTrackerStates deleted the run from state.Running before
	//     the reviewer's own exit event arrived — liveEntry was nil, the guard
	//     never fired, and the quorum never closed. The handler now reads
	//     the finishing run's own record (State.LatestRun, #127), which
	//     reconciliation does not delete.
	//
	//  2. The workspace was auto-cleared while a reviewer was still live. The
	//     clear decision keyed off runStartsAReview, which answers
	//     "would a FRESH review start?" and is false for a reviewer's own exit
	//     by design. The decision now also consults reviewChainInFlight, so
	//     the worktree survives until the quorum actually closes.
	//
	// A single-entry chain still behaves exactly as the long-standing
	// single-reviewer path did — the fan-out code is inert for it.

	return out
}

// ReviewRelDir is the per-issue directory reviewers write verdicts into,
// relative to the workspace and slash-separated (every daemon read and
// write in it goes through the worktree's root, worktree_files.go). It is
// namespaced by profile so sequential reviewers cannot overwrite each other.
func ReviewRelDir(identifier, profile string) string {
	return path.Join(".itervox", "review", identifier, profile)
}

// ReadReviewVerdict loads and normalizes the verdict a reviewer wrote for one
// issue/profile pair.
//
// A missing file is NOT an error the caller should ignore — it means the
// reviewer finished without recording a judgement. The caller converts that
// into a blocking verdict (see recordReviewVerdict), consistent with the
// fail-closed rule in NormalizeReviewVerdict.
//
// The reviewer wrote the file, and the event loop reads it
// (readFinishedVerdict), so it is read through the worktree's root
// (readWorktreeFile): a symlink, a FIFO or anything but a regular file is
// no verdict, never followed or waited on, and a file over
// maxReviewVerdictBytes is refused.
func ReadReviewVerdict(workdir, identifier, profile string, now time.Time) (ReviewVerdict, error) {
	raw, truncated, err := readWorktreeFile(workdir, path.Join(ReviewRelDir(identifier, profile), ReviewVerdictFileName), maxReviewVerdictBytes)
	if err != nil {
		return ReviewVerdict{}, fmt.Errorf("orchestrator: read review verdict: %w", err)
	}
	if truncated {
		return ReviewVerdict{}, fmt.Errorf("orchestrator: read review verdict: larger than %d bytes", maxReviewVerdictBytes)
	}
	var parsed ReviewVerdict
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ReviewVerdict{}, fmt.Errorf("orchestrator: parse review verdict: %w", err)
	}
	parsed = normalizeVerdictFindings(parsed)
	parsed.Profile = profile
	parsed.RecordedAt = now
	return parsed, nil
}

// AdvanceReviewChain records the verdict of the reviewer that just finished
// and reports what should happen next. It mutates only the maps on state, and
// is called from the event-loop goroutine.
//
// verdictErr carries the outcome of reading the reviewer's verdict file. A
// non-nil error becomes a BLOCKING verdict rather than being skipped: a
// reviewer that ran but recorded nothing has not approved anything, and
// silently dropping it would let a crashed reviewer shrink the quorum
// denominator until the gate passes by attrition.
//
// Returns the next reviewer profile to dispatch, or "" when the chain is
// complete — in which case the quorum outcome has been written to
// state.ReviewOutcomes.
func AdvanceReviewChain(
	state *State,
	identifier string,
	finishedProfile string,
	verdict ReviewVerdict,
	verdictErr error,
	chain []string,
	quorum string,
	now time.Time,
) (nextProfile string, done bool) {
	verdict = finishedVerdict(finishedProfile, verdict, verdictErr, now)
	state.ReviewVerdicts[identifier] = UpsertReviewVerdict(state.ReviewVerdicts[identifier], verdict)

	next := state.ReviewChainIndex[identifier] + 1
	if next < len(chain) {
		state.ReviewChainIndex[identifier] = next
		return chain[next], false
	}

	state.ReviewOutcomes[identifier] = EvaluateReviewQuorum(state.ReviewVerdicts[identifier], quorum)
	delete(state.ReviewChainIndex, identifier)
	return "", true
}

// finishedVerdict is the verdict recorded for a finished reviewer: what it
// wrote, normalized, or a block when it wrote nothing parseable.
func finishedVerdict(profile string, verdict ReviewVerdict, verdictErr error, now time.Time) ReviewVerdict {
	if verdictErr != nil {
		verdict = ReviewVerdict{
			Verdict: ReviewVerdictBlock,
			Reasons: []string{"no parseable verdict recorded: " + verdictErr.Error()},
		}
	}
	verdict = normalizeVerdictFindings(verdict)
	verdict.Profile = profile
	verdict.RecordedAt = now
	return verdict
}

// readFinishedVerdict reads a finished reviewer's verdict off the issue
// workspace (event loop; a small local file).
func (o *Orchestrator) readFinishedVerdict(identifier, profile string, now time.Time) (ReviewVerdict, error) {
	if o.workspace != nil {
		if wsPath := o.workspace.ResolvePath(identifier); wsPath != "" {
			return ReadReviewVerdict(wsPath, identifier, profile, now)
		}
	}
	return ReviewVerdict{}, errNoWorkspaceForReview
}

// startReview dispatches a fresh review of issue by the configured reviewers:
// a multi-reviewer chain from its first reviewer, with the previous round's
// verdicts cleared, or the single reviewer. When the first reviewer does not
// start and nothing will start it later (a missing or disabled profile, a dry
// run) the chain is closed again, so it never sits "in flight" with no
// reviewer running (#135).
func (o *Orchestrator) startReview(ctx context.Context, state *State, issue domain.Issue, reviewerProfile string, now time.Time) {
	chain := o.reviewerChainCfg()
	if len(chain) > 1 {
		ResetReviewChain(state, issue.Identifier)
		reviewerProfile = chain[0]
	}
	o.dispatchReviewerForIssue(ctx, state, issue, reviewerProfile, now)
	if len(chain) <= 1 {
		return
	}
	closeChainIfNotStarted(state, issue, reviewerProfile)
}

// closeChainIfNotStarted closes issue's reviewer chain when the reviewer just
// dispatched did not start and nothing will start it later (no run, retry or
// pending review), so the chain never sits "in flight" with no reviewer:
// a missing or disabled profile, a dry run, or a claim check that refused
// the issue (#116).
func closeChainIfNotStarted(state *State, issue domain.Issue, reviewerProfile string) {
	_, running := state.Running[issue.ID]
	_, retrying := state.RetryAttempts[issue.ID]
	_, pending := state.PendingReviews[issue.Identifier]
	if !running && !retrying && !pending {
		delete(state.ReviewChainIndex, issue.Identifier)
		slog.Warn("orchestrator: review not started; the reviewer chain is closed",
			"identifier", issue.Identifier, "reviewer", reviewerProfile)
	}
}

// recordSingleReview keeps the verdict of a single-reviewer review as the
// issue's review (#135), so the dashboard shows it like a chain's: the
// verdict replaces the previous round's, and the outcome is that one vote.
func (o *Orchestrator) recordSingleReview(state *State, identifier, profile, blockReason string, now time.Time) {
	verdict, err := o.readFinishedVerdict(identifier, profile, now)
	verdict = applyReviewerBlock(verdict, err, blockReason)
	v := finishedVerdict(profile, verdict, err, now)
	state.ReviewVerdicts[identifier] = []ReviewVerdict{v}
	state.ReviewOutcomes[identifier] = EvaluateReviewQuorum(state.ReviewVerdicts[identifier], o.cfg.Agent.ReviewQuorum)
	o.emitVerdictFeed(state, identifier, profile, true) // #213
	// A chain marker left by a multi-reviewer config before a reload is not
	// a review in progress.
	delete(state.ReviewChainIndex, identifier)
}

// advanceReviewChainForIssue is the event-loop side of the reviewer chain: it
// reads the finished reviewer's verdict off the issue workspace, records it,
// and either dispatches the next reviewer or logs the closed quorum.
//
// With a chain of one entry or fewer it only records the verdict as the
// issue's review (#135); nothing is dispatched or posted.
func (o *Orchestrator) advanceReviewChainForIssue(
	ctx context.Context,
	state State,
	issue domain.Issue,
	finishedProfile string,
	blockReason string,
	now time.Time,
) State {
	chain := o.reviewerChainCfg()
	if len(chain) <= 1 {
		o.recordSingleReview(&state, issue.Identifier, finishedProfile, blockReason, now)
		return state
	}
	if _, inFlight := state.ReviewChainIndex[issue.Identifier]; !inFlight {
		return state
	}

	verdict, verdictErr := o.readFinishedVerdict(issue.Identifier, finishedProfile, now)
	// The worker's in-memory block wins over a verdict file it could not
	// rewrite: a reviewer that changed the branch never counts as an approve.
	verdict = applyReviewerBlock(verdict, verdictErr, blockReason)

	next, done := AdvanceReviewChain(
		&state, issue.Identifier, finishedProfile, verdict, verdictErr,
		chain, o.cfg.Agent.ReviewQuorum, now,
	)
	o.emitVerdictFeed(&state, issue.Identifier, finishedProfile, done) // #213
	if !done {
		slog.Info("orchestrator: review chain advancing",
			"identifier", issue.Identifier, "finished", finishedProfile, "next", next)
		o.dispatchReviewerForIssue(ctx, &state, issue, next, now)
		closeChainIfNotStarted(&state, issue, next)
		return state
	}

	outcome := state.ReviewOutcomes[issue.Identifier]
	slog.Info("orchestrator: review quorum closed",
		"identifier", issue.Identifier,
		"blocked", outcome.Blocked,
		"approvals", outcome.Approvals,
		"blocks", outcome.Blocks,
		"quorum", outcome.Quorum)
	if o.logBuf != nil {
		o.logBuf.Add(issue.Identifier, makeBufLine("INFO", fmt.Sprintf(
			"review: quorum %s — %d approve / %d block → %s",
			outcome.Quorum, outcome.Approvals, outcome.Blocks,
			map[bool]string{true: "BLOCKED", false: "passed"}[outcome.Blocked])))
	}
	// #79: the closed quorum goes on the issue next to each reviewer's
	// verdict comment, posted off the event loop.
	o.postReviewComment(issue.ID, issue.Identifier, formatReviewOutcomeComment(outcome, state.ReviewVerdicts[issue.Identifier]))
	return state
}

// errNoWorkspaceForReview is the verdict-read error used when the issue has no
// resolvable workspace. It fails closed like any other unreadable verdict.
var errNoWorkspaceForReview = errors.New("orchestrator: no workspace path for review verdict")

// ResetReviewChain clears any prior review state for an issue so a re-review
// starts from an empty verdict set instead of inheriting stale votes from a
// previous run.
func ResetReviewChain(state *State, identifier string) {
	delete(state.ReviewVerdicts, identifier)
	delete(state.ReviewOutcomes, identifier)
	state.ReviewChainIndex[identifier] = 0
}

// UpsertReviewVerdict appends v to the issue's verdict list, replacing any
// existing verdict from the same profile so a re-run cannot double-vote.
func UpsertReviewVerdict(existing []ReviewVerdict, v ReviewVerdict) []ReviewVerdict {
	for i := range existing {
		if existing[i].Profile == v.Profile {
			existing[i] = v
			return existing
		}
	}
	return append(existing, v)
}

// reviewChainInFlight reports whether a multi-reviewer chain is still pending
// for this issue.
//
// AdvanceReviewChain deletes ReviewChainIndex when the quorum closes and
// increments it when another reviewer remains, so presence is the authoritative
// "more reviewing to come" signal. Used by the auto-clear decision to keep the
// worktree alive for the next reviewer (#58 defect 2).
func reviewChainInFlight(state State, identifier string) bool {
	if len(state.ReviewChainIndex) == 0 {
		return false
	}
	_, inFlight := state.ReviewChainIndex[identifier]
	return inFlight
}
