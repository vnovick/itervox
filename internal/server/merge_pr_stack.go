package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// agent.merge_pr (#398): the conditions merge_pr adds for stacked pull
// requests that merge into a stack root. Every one fails closed: a base,
// a blocker, a parent or a check that cannot be read refuses the merge
// with the reason, never lets it through.

// Refusal reasons of the agent.merge_pr conditions.
const (
	// MergePRReasonBaseNotAllowed: the base matches no allowed_bases glob.
	MergePRReasonBaseNotAllowed = "base_not_allowed"
	// MergePRReasonBlockerOpen: a blocker of the issue has an open pull
	// request, or no merged one and is not done (blockers_first).
	MergePRReasonBlockerOpen = "blocker_open"
	// MergePRReasonBlockerUnknown: a blocker, or its pull requests, could
	// not be read (blockers_first, fail closed).
	MergePRReasonBlockerUnknown = "blocker_unknown"
	// MergePRReasonBaseOutsideParent: the base is no branch of the issue's
	// parent or of its other sub-issues, or the issue has no parent
	// (same_parent).
	MergePRReasonBaseOutsideParent = "base_outside_parent"
	// MergePRReasonNotIssuesPR: blockers_first or same_parent is on and the
	// pull request is not the asking issue's (its head is not the issue's
	// branch and its runs did not record it), so the issue's blockers and
	// parent say nothing about it.
	MergePRReasonNotIssuesPR = "pr_not_issue"
	// MergePRReasonParentUnknown: the issue's parent could not be read
	// (same_parent, fail closed).
	MergePRReasonParentUnknown = "parent_unknown"
	// MergePRReasonChecksPending: a named check (required_checks) has not
	// finished on the head, or was not reported there at all.
	MergePRReasonChecksPending = "checks_pending"
	// MergePRReasonChecksUnknown: the head's checks could not be read
	// (required_checks, fail closed).
	MergePRReasonChecksUnknown = "checks_unknown"
)

// MergeStackReader is optionally implemented by the orchestrator client:
// agent.merge_pr's blockers_first and same_parent read the tracker through
// it. A client without it refuses every merge those conditions apply to.
type MergeStackReader interface {
	// MergeBlockers reads the issue's blockers from the tracker now.
	MergeBlockers(ctx context.Context, identifier string) ([]MergeBlocker, error)
	// MergeOwnPR reads the issue's own branch and managed pull requests.
	MergeOwnPR(ctx context.Context, identifier string) (MergeOwn, error)
	// MergeFamily reads the issue's parent and the parent's other
	// sub-issues from the tracker now.
	MergeFamily(ctx context.Context, identifier string) (MergeFamily, error)
}

// MergeBlocker is one blocker of an issue, as merge_pr's blockers_first
// needs it.
type MergeBlocker struct {
	// Identifier is "" when the tracker reported none.
	Identifier string
	// Branches are the blocker's branches a merged pull request may count
	// from: its deterministic worktree branch and the branches its runs
	// recorded, never a name anyone can write on the tracker.
	Branches []string
	// OpenBranches are further names the tracker gives for its branch;
	// they are searched for an open pull request only (which refuses),
	// never for a merged one (which would allow).
	OpenBranches []string
	// Unknown, when set, is why the blocker cannot be judged (a blocker in
	// another repository): the merge is refused with blocker_unknown.
	Unknown string
	// StateKnown: the tracker reported the blocker's state; Terminal: that
	// state is one of tracker.terminal_states.
	StateKnown bool
	Terminal   bool
	// PRURLs are the blocker's managed pull requests (the ones its runs
	// recorded).
	PRURLs []string
}

// MergeOwn is what makes a pull request the issue's own: the branches the
// daemon itself names for it (its deterministic worktree branch and the
// branches its runs recorded, never a name anyone can write on the
// tracker) and the pull requests its runs recorded.
type MergeOwn struct {
	Branches []string
	PRURLs   []string
}

// MergeFamily is an issue's place under its parent, as merge_pr's
// same_parent needs it.
type MergeFamily struct {
	// Parent is the parent's identifier; "" when the issue has none.
	Parent string
	// Branches are the branches of the parent and of its other
	// sub-issues, as their worktrees name them.
	Branches []string
}

// stackRefusal runs the conditions that read the tracker: the pull
// request must be the issue's own (the request names any PR number, and
// the issue's blockers and parent speak only for its own), then
// same_parent, then blockers_first. "" when they allow (or are off).
func (g MergePRGate) stackRefusal(ctx context.Context, base, prURL, head string, crossRepo *bool) string {
	p := g.Policy
	if !p.SameParent && !p.BlockersFirst {
		return ""
	}
	if g.Stack == nil || strings.TrimSpace(g.Identifier) == "" {
		why := ": this daemon cannot read the issue's "
		if g.Stack != nil {
			why = ": no issue named, so it has no "
		}
		if p.SameParent {
			return MergePRReasonParentUnknown + why + "parent"
		}
		return MergePRReasonBlockerUnknown + why + "blockers"
	}
	if r := g.ownPRRefusal(ctx, prURL, head, crossRepo); r != "" {
		return r
	}
	if p.SameParent {
		if r := g.sameParentRefusal(ctx, base); r != "" {
			return r
		}
	}
	if p.BlockersFirst {
		if r := g.blockersFirstRefusal(ctx); r != "" {
			return r
		}
	}
	return ""
}

// ownPRRefusal refuses a pull request that is not the issue's: its URL is
// not one the issue's runs recorded, and its head is not in this
// repository on one of the issue's branches (or a stack split's -code /
// -pipeline branch of one). A fork's head of the same name is not the
// issue's; nor is a head whose repository gh did not report.
func (g MergePRGate) ownPRRefusal(ctx context.Context, prURL, head string, crossRepo *bool) string {
	own, err := g.Stack.MergeOwnPR(ctx, g.Identifier)
	if err != nil {
		return MergePRReasonNotIssuesPR + ": " + g.Identifier + " could not be read: " + truncateForReason(err.Error())
	}
	if prURL != "" && slices.Contains(own.PRURLs, prURL) {
		return ""
	}
	if head != "" && crossRepo != nil && !*crossRepo {
		for _, b := range own.Branches {
			if b = strings.TrimSpace(b); b != "" && (head == b || head == b+"-code" || head == b+"-pipeline") {
				return ""
			}
		}
	}
	return MergePRReasonNotIssuesPR + ":" + reasonBase(head) + " (not a pull request of " + g.Identifier + ")"
}

func (g MergePRGate) sameParentRefusal(ctx context.Context, base string) string {
	fam, err := g.Stack.MergeFamily(ctx, g.Identifier)
	if err != nil {
		return MergePRReasonParentUnknown + ": " + truncateForReason(err.Error())
	}
	if strings.TrimSpace(fam.Parent) == "" {
		return MergePRReasonBaseOutsideParent + ":" + reasonBase(base) + " (" + g.Identifier + " has no parent issue)"
	}
	if base == "" || !slices.Contains(fam.Branches, base) {
		return MergePRReasonBaseOutsideParent + ":" + reasonBase(base) + " (not a branch of " + fam.Parent + " or of its sub-issues)"
	}
	return ""
}

func (g MergePRGate) blockersFirstRefusal(ctx context.Context) string {
	blockers, err := g.Stack.MergeBlockers(ctx, g.Identifier)
	if err != nil {
		return MergePRReasonBlockerUnknown + ": " + truncateForReason(err.Error())
	}
	for _, b := range blockers {
		if r := g.blockerRefusal(ctx, b); r != "" {
			return r
		}
	}
	return ""
}

// blockerRefusal judges one blocker: any open pull request (managed, or
// on its branch) refuses; a merged one and none open allows; without a
// merged one the blocker must be done.
func (g MergePRGate) blockerRefusal(ctx context.Context, b MergeBlocker) string {
	id := strings.TrimSpace(b.Identifier)
	if id == "" {
		return MergePRReasonBlockerUnknown + ": a blocker has no identifier, so its pull requests cannot be found"
	}
	if b.Unknown != "" {
		return MergePRReasonBlockerUnknown + ":" + id + " " + b.Unknown
	}
	trusted := nonEmpty(b.Branches)
	if len(trusted) == 0 {
		return MergePRReasonBlockerUnknown + ":" + id + " has no branch, so its pull requests cannot be found"
	}
	unknown := func(err error) string {
		return MergePRReasonBlockerUnknown + ":" + id + ": " + truncateForReason(err.Error())
	}
	// Any open pull request on any name of its branch refuses, a fork's
	// included.
	for _, br := range nonEmpty(append(slices.Clone(trusted), b.OpenBranches...)) {
		open, err := g.listPRs(ctx, br, "open", 1)
		if err != nil {
			return unknown(err)
		}
		if len(open) > 0 {
			return MergePRReasonBlockerOpen + ":" + id + " #" + fmt.Sprint(open[0].Number)
		}
	}
	// A merged one counts only from this repository, on a branch the
	// daemon names.
	anyMerged := false
	for _, br := range trusted {
		merged, err := g.listPRs(ctx, br, "merged", 100)
		if err != nil {
			return unknown(err)
		}
		for _, pr := range merged {
			if pr.IsCrossRepository != nil && !*pr.IsCrossRepository {
				anyMerged = true
			}
		}
	}
	for _, u := range b.PRURLs {
		pr, err := g.viewPR(ctx, u)
		if err != nil {
			return unknown(err)
		}
		switch strings.ToUpper(pr.State) {
		case "OPEN":
			return MergePRReasonBlockerOpen + ":" + id + " #" + fmt.Sprint(pr.Number)
		case "MERGED":
			anyMerged = true
		case "CLOSED":
		default:
			return unknown(fmt.Errorf("pull request %s is in state %q", u, pr.State))
		}
	}
	if anyMerged {
		return ""
	}
	if !b.StateKnown {
		return MergePRReasonBlockerUnknown + ":" + id + " has no merged pull request and its state is unknown"
	}
	if !b.Terminal {
		return MergePRReasonBlockerOpen + ":" + id + " (no merged pull request, and the issue is not done)"
	}
	return ""
}

type ghPRRef struct {
	Number            int    `json:"number"`
	State             string `json:"state"`
	URL               string `json:"url"`
	IsCrossRepository *bool  `json:"isCrossRepository"`
}

// nonEmpty is list without blank or repeated entries, in order.
func nonEmpty(list []string) []string {
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// listPRs lists up to limit pull requests whose head is branch, in state.
func (g MergePRGate) listPRs(ctx context.Context, branch, state string, limit int) ([]ghPRRef, error) {
	// --head=<branch> in one argument: a branch name never reads as a flag.
	out, err := g.GH(ctx, "pr", "list", "--head="+branch, "--state", state, "--json", "number,state,url,isCrossRepository",
		"--limit", fmt.Sprint(limit))
	if err != nil {
		return nil, fmt.Errorf("gh pr list --head %s: %w", branch, err)
	}
	var prs []ghPRRef
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, fmt.Errorf("parse gh pr list: %w", err)
	}
	return prs, nil
}

func (g MergePRGate) viewPR(ctx context.Context, url string) (ghPRRef, error) {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return ghPRRef{}, fmt.Errorf("%q is not a pull request address", url)
	}
	out, err := g.GH(ctx, "pr", "view", url, "--json", "number,state,url")
	if err != nil {
		return ghPRRef{}, fmt.Errorf("gh pr view %s: %w", url, err)
	}
	var pr ghPRRef
	if err := json.Unmarshal(out, &pr); err != nil {
		return ghPRRef{}, fmt.Errorf("parse gh pr view: %w", err)
	}
	return pr, nil
}

// baseStillRefusal re-reads the pull request's base: "" while it is still
// base, else base_not_allowed with the base it has now (or why it could
// not be read).
func (g MergePRGate) baseStillRefusal(ctx context.Context, pr int, base string) string {
	out, err := g.GH(ctx, "pr", "view", fmt.Sprint(pr), "--json", "baseRefName")
	if err != nil {
		return MergePRReasonBaseNotAllowed + ":(unknown) the base could not be read again: " + truncateForReason(err.Error())
	}
	var v struct {
		BaseRefName string `json:"baseRefName"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return MergePRReasonBaseNotAllowed + ":(unknown) the base read again could not be parsed: " + truncateForReason(err.Error())
	}
	if v.BaseRefName != base {
		return MergePRReasonBaseNotAllowed + ":" + reasonBase(v.BaseRefName) + " (the base changed while merge_pr checked " + reasonBase(base) + ")"
	}
	return ""
}

func reasonBase(base string) string {
	if base == "" {
		return "(unknown)"
	}
	return base
}

// headSHAPattern is a full git object name (SHA-1 or SHA-256).
var headSHAPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// maxCheckPages bounds the pages of check runs and statuses read for one
// head; more than that is unknown (fail closed).
const maxCheckPages = 10

type ghCheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HeadSHA    string `json:"head_sha"`
}

type ghCommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// namedChecksRefusal judges agent.merge_pr.required_checks on head sha,
// read from the forge's check runs and commit statuses for exactly that
// commit. Every name must have at least one result there and all of its
// results must have passed (a check run concluded success, a status
// success); "" when they did.
func (g MergePRGate) namedChecksRefusal(ctx context.Context, sha string) string {
	if !headSHAPattern.MatchString(sha) {
		return MergePRReasonChecksUnknown + ": the pull request's head commit could not be read"
	}
	runs, err := g.checkRuns(ctx, sha)
	if err != nil {
		return MergePRReasonChecksUnknown + ": " + truncateForReason(err.Error())
	}
	statuses, err := g.commitStatuses(ctx, sha)
	if err != nil {
		return MergePRReasonChecksUnknown + ": " + truncateForReason(err.Error())
	}
	var failed, pending []string
	for _, name := range g.Policy.RequiredChecks {
		seen, waiting := false, false
		var bad []string
		for _, r := range runs {
			if r.Name != name {
				continue
			}
			seen = true
			switch {
			case !strings.EqualFold(r.Status, "completed"):
				waiting = true
			case !strings.EqualFold(r.Conclusion, "success"):
				bad = append(bad, outcomeWord(r.Conclusion))
			}
		}
		for _, st := range statuses {
			if st.Context != name {
				continue
			}
			seen = true
			switch strings.ToLower(st.State) {
			case "success":
			case "pending":
				waiting = true
			default:
				bad = append(bad, outcomeWord(st.State))
			}
		}
		switch {
		case !seen:
			pending = append(pending, name+" (not reported)")
		case len(bad) > 0:
			failed = append(failed, name+" ("+strings.Join(bad, ", ")+")")
		case waiting:
			pending = append(pending, name)
		}
	}
	short := sha[:12]
	if len(failed) > 0 {
		return MergePRReasonChecksFailed + ":" + strings.Join(failed, ", ") + " on " + short
	}
	if len(pending) > 0 {
		return MergePRReasonChecksPending + ":" + strings.Join(pending, ", ") + " on " + short
	}
	return ""
}

// outcomeWord names a check's non-passing outcome for a reason.
func outcomeWord(s string) string {
	if s = strings.ToLower(strings.TrimSpace(s)); s == "" {
		return "no conclusion"
	}
	return s
}

// checkRuns reads the latest check runs of commit sha, every page.
func (g MergePRGate) checkRuns(ctx context.Context, sha string) ([]ghCheckRun, error) {
	var all []ghCheckRun
	for page := 1; page <= maxCheckPages; page++ {
		out, err := g.GH(ctx, "api", fmt.Sprintf("repos/{owner}/{repo}/commits/%s/check-runs?filter=latest&per_page=100&page=%d", sha, page))
		if err != nil {
			return nil, fmt.Errorf("read check runs: %w", err)
		}
		var resp struct {
			TotalCount *int         `json:"total_count"`
			CheckRuns  []ghCheckRun `json:"check_runs"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return nil, fmt.Errorf("read check runs: %w", err)
		}
		if resp.TotalCount == nil {
			return nil, fmt.Errorf("read check runs: the answer has no total_count")
		}
		for _, r := range resp.CheckRuns {
			if r.HeadSHA != sha {
				return nil, fmt.Errorf("read check runs: a check run is for another commit")
			}
		}
		all = append(all, resp.CheckRuns...)
		if len(all) >= *resp.TotalCount {
			return all, nil
		}
		if len(resp.CheckRuns) == 0 {
			break
		}
	}
	return nil, fmt.Errorf("read check runs: not every check run could be read")
}

// commitStatuses reads the latest status of each context on commit sha,
// every page.
func (g MergePRGate) commitStatuses(ctx context.Context, sha string) ([]ghCommitStatus, error) {
	var all []ghCommitStatus
	for page := 1; page <= maxCheckPages; page++ {
		out, err := g.GH(ctx, "api", fmt.Sprintf("repos/{owner}/{repo}/commits/%s/status?per_page=100&page=%d", sha, page))
		if err != nil {
			return nil, fmt.Errorf("read commit statuses: %w", err)
		}
		var resp struct {
			SHA        string           `json:"sha"`
			TotalCount *int             `json:"total_count"`
			Statuses   []ghCommitStatus `json:"statuses"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return nil, fmt.Errorf("read commit statuses: %w", err)
		}
		if resp.TotalCount == nil {
			return nil, fmt.Errorf("read commit statuses: the answer has no total_count")
		}
		if resp.SHA != sha {
			return nil, fmt.Errorf("read commit statuses: the answer is for another commit")
		}
		all = append(all, resp.Statuses...)
		if len(all) >= *resp.TotalCount {
			return all, nil
		}
		if len(resp.Statuses) == 0 {
			break
		}
	}
	return nil, fmt.Errorf("read commit statuses: not every status could be read")
}
