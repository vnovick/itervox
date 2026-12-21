package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/tracker"
)

// Read-only reviewers (#79). A reviewer judges the change and records a
// verdict; it never commits, pushes or moves the issue. This file holds the
// pieces around that contract:
//
//   - the reviewer's context: the diff against the base branch plus the
//     latest handoff, instead of the whole handoff history;
//   - detection of a reviewer that changed the branch anyway (committed,
//     which a push requires, or edited tracked files), which is flagged on
//     the issue and turns its verdict into a block;
//   - posting each verdict (reasons and line comments) and the closed
//     quorum on the issue, so the worker and the operator see them.

// reviewDiffBudgetBytes bounds the diff inlined into a reviewer's prompt.
const reviewDiffBudgetBytes = 40 * 1024

// isReviewerProfile reports whether name is a configured reviewer: the
// singular reviewer_profile or any entry of reviewer_profiles. Callers hold
// cfgMu (ReviewerProfile and the chain are runtime-mutable).
func isReviewerProfile(cfg *config.Config, name string) bool {
	if cfg == nil || name == "" {
		return false
	}
	return name == cfg.Agent.ReviewerProfile || slices.Contains(ReviewerProfileChain(cfg), name)
}

// reviewBaseCandidates lists the refs to diff a reviewer's branch against,
// best first.
func reviewBaseCandidates(prBase, agentBase string) []string {
	var out []string
	if prBase != "" {
		out = append(out, "origin/"+prBase, prBase)
	}
	if agentBase != "" {
		out = append(out, agentBase)
	}
	return append(out, "origin/HEAD", "origin/main", "main")
}

// buildReviewDiffBlock renders "## Changes to Review": the stat and the diff
// of HEAD against its merge base with the first resolvable base ref, the
// diff truncated to reviewDiffBudgetBytes. Empty when wsPath is not a git
// work tree.
func buildReviewDiffBlock(ctx context.Context, wsPath string, bases []string) string {
	if wsPath == "" {
		return ""
	}
	git := func(args ...string) (string, error) {
		out, err := gitexec.Command(ctx, wsPath, args...).Output()
		return string(out), err
	}
	if _, err := git("rev-parse", "--is-inside-work-tree"); err != nil {
		return ""
	}
	base, mergeBase := "", ""
	for _, b := range bases {
		out, err := git("merge-base", b, "HEAD")
		if err == nil && strings.TrimSpace(out) != "" {
			base, mergeBase = b, strings.TrimSpace(out)
			break
		}
	}
	if mergeBase == "" {
		return "## Changes to Review\n\nItervox could not find the base branch to diff against; review the branch with `git log` and `git diff` yourself."
	}
	stat, _ := git("diff", "--stat", mergeBase, "HEAD")
	diff, _ := git("diff", mergeBase, "HEAD")
	truncated := ""
	if len(diff) > reviewDiffBudgetBytes {
		diff = diff[:reviewDiffBudgetBytes]
		truncated = fmt.Sprintf("\n… diff truncated at %d KB; run `git diff %s HEAD` for the rest.", reviewDiffBudgetBytes/1024, mergeBase[:min(12, len(mergeBase))])
	}
	if strings.TrimSpace(stat) == "" {
		return fmt.Sprintf("## Changes to Review\n\nThe branch has no commits beyond `%s`.", base)
	}
	return fmt.Sprintf("## Changes to Review\n\nDiff of this branch against `%s` (merge base `%s`):\n\n```\n%s```\n\n```diff\n%s```%s",
		base, mergeBase[:min(12, len(mergeBase))], stat, diff, truncated)
}

// buildLatestHandoffBlock renders only the most recent handoff: a reviewer
// needs what the implementer just did, not the whole history. Read as the
// worker's block reads (buildHandoffContextBlock): inside the worktree,
// never through a symlink or blocking, redacted and cut to the budget.
func buildLatestHandoffBlock(wsPath string) string {
	root, names := listHandoffs(wsPath, func(n string) bool { return strings.HasSuffix(n, ".md") })
	if root == nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	if len(names) == 0 {
		return ""
	}
	latest := names[len(names)-1] // ISO8601 prefix: last is newest
	body, cut, err := handoffPromptBody(root, latest, DefaultHandoffBudgetBytes)
	if err != nil {
		return ""
	}
	if cut {
		body += handoffCutNote(latest)
	}
	return fmt.Sprintf("## Latest Handoff\n\n### %s\n\n%s", latest, body)
}

// reviewerBranchState is what a read-only reviewer must leave unchanged:
// HEAD, the content of every changed file, and the refs on the workspace's
// remotes as the remotes themselves report them (git ls-remote), so a push
// is seen whether it went through a remote name or its URL.
type reviewerBranchState struct {
	Head        string            `json:"head"`
	Dirty       map[string]string `json:"dirty"`        // path -> content hash ("deleted" when gone)
	RemoteRefs  map[string]string `json:"remote_refs"`  // "<remote> <ref>" -> commit
	ReflogCount int               `json:"reflog_count"` // entries in this worktree's HEAD reflog
}

// reviewerBookkeeping are the paths a reviewer is expected to write.
var reviewerBookkeeping = []string{HandoffDirRelPath + "/", ".itervox/review/", EvidenceDirRelPath + "/"}

// captureReviewerBranchState records the branch state of wsPath. ok is
// false outside a git work tree, where there is nothing to track. A
// worktree the daemon does not run git in (gitexec.Refused: its .git was
// changed, or the repository turns on per-worktree settings) is an error:
// the state cannot be recorded, and the caller must count the review's
// verdict as a block, not as untracked.
func captureReviewerBranchState(ctx context.Context, wsPath string) (reviewerBranchState, bool, error) {
	if wsPath == "" {
		return reviewerBranchState{}, false, nil
	}
	var refused error
	note := func(err error) {
		if refused == nil && gitexec.Refused(err) {
			refused = err
		}
	}
	git := func(args ...string) (string, error) {
		out, err := gitexec.Command(ctx, wsPath, args...).Output()
		note(err)
		return string(out), err
	}
	head, err := git("rev-parse", "HEAD")
	if refused != nil {
		return reviewerBranchState{}, false, refused
	}
	if err != nil {
		return reviewerBranchState{}, false, nil
	}
	st := reviewerBranchState{Head: strings.TrimSpace(head), Dirty: map[string]string{}, RemoteRefs: map[string]string{}}
	if out, err := git("status", "--porcelain", "-z", "--untracked-files=all"); err == nil {
		entries := strings.Split(out, "\x00")
		for i := 0; i < len(entries); i++ {
			e := entries[i]
			if len(e) < 4 {
				continue
			}
			path := e[3:]
			if e[0] == 'R' || e[0] == 'C' {
				i++ // a rename's source path follows; the destination is what changed
			}
			if slices.ContainsFunc(reviewerBookkeeping, func(p string) bool { return strings.HasPrefix(path, p) }) {
				continue
			}
			hash, err := git("hash-object", "--", path)
			if err != nil {
				hash = "deleted"
			}
			st.Dirty[path] = strings.TrimSpace(hash)
		}
	}
	if out, err := git("remote"); err == nil {
		for _, remote := range strings.Fields(out) {
			lsCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			refs, err := gitexec.Command(lsCtx, wsPath, "ls-remote", "--heads", "--tags", remote).Output()
			cancel()
			note(err)
			if err != nil {
				continue // unreachable remote: its pushes cannot be checked
			}
			for _, line := range strings.Split(strings.TrimSpace(string(refs)), "\n") {
				if sha, ref, ok := strings.Cut(line, "\t"); ok {
					st.RemoteRefs[remote+" "+ref] = sha
				}
			}
		}
	}
	if out, err := git("reflog", "show", "--format=%H", "HEAD"); err == nil {
		st.ReflogCount = len(strings.Fields(out))
	}
	if refused != nil {
		return reviewerBranchState{}, false, refused
	}
	return st, true, nil
}

// reviewerBaselineRel keeps the "before" state of a reviewer run, relative
// to the workspace (read and written through the worktree's root: the
// reviewer can write into its folder).
func reviewerBaselineRel(identifier, profile string) string {
	return path.Join(ReviewRelDir(identifier, profile), "branch-before.json")
}

// reviewerBaseline returns the branch state the reviewer first found. A new
// review (fresh) records it; a retry of the same review (attempt > 0)
// reuses the recorded one, so a change made before a failed turn is still
// caught. A file left by an abandoned or crashed review is overwritten by
// the next fresh review, never reused.
//
// tracked is false when the workspace has no readable branch (nothing to
// check). A non-nil error means the baseline could not be recorded: a retry
// could not tell what the reviewer found, so the review is not tracked and
// the caller counts its verdict as a block rather than trust an unchecked
// approve. Any stale file is removed so a retry never reads it.
func reviewerBaseline(ctx context.Context, wsPath, identifier, profile string, fresh bool) (reviewerBranchState, bool, error) {
	rel := reviewerBaselineRel(identifier, profile)
	if !fresh {
		if raw, _, err := readWorktreeFile(wsPath, rel, maxReviewerBaselineBytes); err == nil {
			var st reviewerBranchState
			if json.Unmarshal(raw, &st) == nil && st.Head != "" {
				return st, true, nil
			}
		}
	}
	st, ok, err := captureReviewerBranchState(ctx, wsPath)
	if err != nil {
		slog.Warn("review: cannot read the reviewer's branch; its verdict counts as a block",
			"identifier", identifier, "profile", profile, "error", err)
		return st, false, err
	}
	if !ok {
		return st, false, nil
	}
	if err := writeReviewerBaseline(wsPath, identifier, profile, st); err != nil {
		if rmErr := removeWorktreeFile(wsPath, rel); rmErr != nil {
			slog.Warn("review: cannot remove a stale reviewer baseline", "identifier", identifier, "profile", profile, "error", rmErr)
		}
		slog.Warn("review: cannot record the reviewer's branch baseline; its verdict counts as a block",
			"identifier", identifier, "profile", profile, "error", err)
		return st, false, err
	}
	return st, true, nil
}

func writeReviewerBaseline(wsPath, identifier, profile string, st reviewerBranchState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("orchestrator: encode reviewer baseline: %w", err)
	}
	if err := writeWorktreeFile(wsPath, reviewerBaselineRel(identifier, profile), data, 0o644); err != nil {
		return fmt.Errorf("orchestrator: record reviewer baseline: %w", err)
	}
	return nil
}

// clearReviewerBaseline drops the baseline once the review was checked.
func clearReviewerBaseline(wsPath, identifier, profile string) {
	_ = removeWorktreeFile(wsPath, reviewerBaselineRel(identifier, profile))
}

// visitedCommits are the commits this worktree's HEAD pointed at during
// the review: the start, the end and every reflog entry added since.
func visitedCommits(ctx context.Context, wsPath string, before, after reviewerBranchState) map[string]bool {
	visited := map[string]bool{before.Head: true, after.Head: true}
	if n := after.ReflogCount - before.ReflogCount; n > 0 {
		out, err := gitexec.Command(ctx, wsPath, "reflog", "show", "--format=%H", "-n", strconv.Itoa(n), "HEAD").Output()
		if err == nil {
			for _, sha := range strings.Fields(string(out)) {
				visited[sha] = true
			}
		}
	}
	return visited
}

// reviewerChanges describes how the branch changed between before and after;
// empty when the reviewer left it alone.
func reviewerChanges(ctx context.Context, wsPath string, before, after reviewerBranchState) []string {
	var out []string
	if after.Head != before.Head {
		if gitexec.Command(ctx, wsPath, "merge-base", "--is-ancestor", before.Head, after.Head).Run() == nil {
			out = append(out, fmt.Sprintf("HEAD moved forward %s → %s (a commit or pull)", short(before.Head), short(after.Head)))
		} else {
			out = append(out, fmt.Sprintf("HEAD moved %s → %s (a reset or checkout)", short(before.Head), short(after.Head)))
		}
	}
	// A remote ref that moved to a commit this worktree's HEAD visited was
	// pushed from here. Other workers' pushes and fetches do not match.
	visited := visitedCommits(ctx, wsPath, before, after)
	var pushed []string
	for key, sha := range after.RemoteRefs {
		if before.RemoteRefs[key] == sha || !visited[sha] {
			continue
		}
		remote, ref, _ := strings.Cut(key, " ")
		pushed = append(pushed, remote+"/"+strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/tags/"))
	}
	if len(pushed) > 0 {
		sort.Strings(pushed)
		out = append(out, "pushed "+strings.Join(pushed, ", "))
	}
	var edited []string
	for p, hash := range after.Dirty {
		if before.Dirty[p] != hash {
			edited = append(edited, p)
		}
	}
	for p := range before.Dirty {
		if _, still := after.Dirty[p]; !still && after.Head == before.Head {
			edited = append(edited, p) // reverted or committed away
		}
	}
	if len(edited) > 0 {
		sort.Strings(edited)
		if len(edited) > 5 {
			edited = append(edited[:5], fmt.Sprintf("and %d more", len(edited)-5))
		}
		out = append(out, "edited "+strings.Join(edited, ", "))
	}
	return out
}

func short(sha string) string { return sha[:min(12, len(sha))] }

// reviewerBranchChangedReason is the block reason of a reviewer that
// changed the branch.
func reviewerBranchChangedReason(changes []string) string {
	return "reviewer changed the branch, which reviewers must not do: " + strings.Join(changes, "; ")
}

// reviewerBaselineUnknownReason is the block reason of a reviewer whose
// starting branch state could not be recorded.
func reviewerBaselineUnknownReason(err error) string {
	return "the branch state this reviewer started from could not be recorded (" + err.Error() + "), so changes it made cannot be ruled out"
}

// reviewerAfterUnknownReason is the block reason when the branch could not
// be read once the reviewer was done (gitexec refused the worktree: its
// .git was changed during the review).
func reviewerAfterUnknownReason(err error) string {
	return "the branch state this reviewer left could not be read (" + err.Error() + "), so changes it made cannot be ruled out"
}

// flagReviewerVerdict rewrites the reviewer's verdict file as a block that
// records reason (how it changed the branch), so the quorum (and the posted
// comment) count it as one. A reviewer that changed the code has reviewed
// its own change, not the implementer's. The error reports a rewrite that
// failed; the caller then carries the block in memory (applyReviewerBlock),
// so the file's approve never counts.
func flagReviewerVerdict(wsPath, identifier, profile, reason string) error {
	v := ReviewVerdict{Verdict: ReviewVerdictBlock}
	rel := path.Join(ReviewRelDir(identifier, profile), ReviewVerdictFileName)
	if raw, truncated, err := readWorktreeFile(wsPath, rel, maxReviewVerdictBytes); err == nil && !truncated {
		_ = json.Unmarshal(raw, &v)
	}
	v.Verdict = ReviewVerdictBlock
	v.Reasons = append([]string{reason}, v.Reasons...)
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("orchestrator: encode flagged verdict: %w", err)
	}
	if err := writeWorktreeFile(wsPath, rel, data, 0o644); err != nil {
		return fmt.Errorf("orchestrator: record flagged verdict: %w", err)
	}
	return nil
}

// applyReviewerBlock turns a reviewer's verdict into a block when the
// worker found a reason it cannot count (reason non-empty): it changed the
// branch, or its baseline is unknown. A verdict that is already a block, or
// that could not be read (a block anyway), is returned unchanged, so a
// successful flagReviewerVerdict rewrite is not flagged twice.
func applyReviewerBlock(v ReviewVerdict, readErr error, reason string) ReviewVerdict {
	if reason == "" || readErr != nil || NormalizeReviewVerdict(v.Verdict) == ReviewVerdictBlock {
		return v
	}
	v.Verdict = ReviewVerdictBlock
	v.Reasons = append([]string{reason}, v.Reasons...)
	return v
}

// formatReviewVerdictComment is the issue comment for one reviewer's verdict.
func formatReviewVerdictComment(profile, backend string, v ReviewVerdict, readErr error, changes []string) string {
	var b strings.Builder
	who := "`" + profile + "`"
	if backend != "" {
		who += " (" + backend + ")"
	}
	switch {
	case readErr != nil:
		fmt.Fprintf(&b, "**Review by %s: ❌ no verdict recorded** (counts as a block)\n", who)
	case v.Verdict == ReviewVerdictApprove:
		fmt.Fprintf(&b, "**Review by %s: ✅ approve**\n", who)
	default:
		fmt.Fprintf(&b, "**Review by %s: ❌ changes requested**\n", who)
	}
	if len(changes) > 0 {
		fmt.Fprintf(&b, "\n⚠️ This reviewer changed the branch (%s). Reviewers are read-only, so its verdict counts as a block. Check those changes before merging.\n", strings.Join(changes, "; "))
	}
	if len(v.Reasons) > 0 {
		b.WriteString("\n")
		for _, r := range v.Reasons {
			fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(r))
		}
	}
	if len(v.Comments) > 0 {
		b.WriteString("\n**Line comments**\n\n")
		// Highest priority first, unprioritised last, each with its label.
		for _, c := range SortReviewCommentsByPriority(v.Comments) {
			loc := "`" + c.Path
			if c.Line > 0 {
				loc += fmt.Sprintf(":%d", c.Line)
			}
			loc += "`"
			if p := NormalizeReviewPriority(c.Priority); p != "" {
				loc = "**" + p + "** " + loc
			}
			fmt.Fprintf(&b, "- %s %s\n", loc, strings.TrimSpace(c.Body))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// formatReviewOutcomeComment is the issue comment when the quorum closes.
func formatReviewOutcomeComment(outcome ReviewOutcome, verdicts []ReviewVerdict) string {
	var b strings.Builder
	if outcome.Blocked {
		fmt.Fprintf(&b, "**Review result: ❌ changes requested** (%d approve / %d block, quorum `%s`)\n", outcome.Approvals, outcome.Blocks, outcome.Quorum)
	} else {
		fmt.Fprintf(&b, "**Review result: ✅ approved** (%d approve / %d block, quorum `%s`)\n", outcome.Approvals, outcome.Blocks, outcome.Quorum)
	}
	for _, v := range verdicts {
		fmt.Fprintf(&b, "- `%s`: %s\n", v.Profile, v.Verdict)
	}
	if outcome.Blocked {
		b.WriteString("\nThe reasons and line comments are in the reviewer comments above. Move the issue back to an active state to have the implementer address them.")
	}
	return strings.TrimRight(b.String(), "\n")
}

// postReviewComment posts body on the issue off the event loop.
func (o *Orchestrator) postReviewComment(issueID, identifier, body string) {
	goSafe(&o.commentWg, "review-comment", identifier, func() {
		ctx, cancel := context.WithTimeout(context.Background(), postRunTimeout)
		defer cancel()
		if err := o.writeSink().CreateComment(ctx, issueID, identifier, tracker.MarkManagedComment(body)); err != nil {
			slog.Warn("review: posting review comment failed", "identifier", identifier, "error", err)
		}
	}, o.withPanicFailure("review-comment", identifier, nil))
}
