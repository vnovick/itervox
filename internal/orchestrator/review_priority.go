package orchestrator

import (
	"slices"
	"strings"
)

// Review comment priorities, highest first.
const (
	ReviewPriorityP0 = "P0"
	ReviewPriorityP1 = "P1"
	ReviewPriorityP2 = "P2"
	ReviewPriorityP3 = "P3"
)

// p0ApproveReason is the reason recorded when a reviewer approved while
// reporting a P0 finding.
const p0ApproveReason = "approved with a P0 finding, which blocks merge: counted as a block"

// NormalizeReviewPriority maps a raw priority to "P0".."P3" (case and
// surrounding space ignored) or "" for anything else. Lenient on purpose: a
// priority is advisory ranking, so a bad value drops the label rather than
// failing the verdict.
func NormalizeReviewPriority(raw string) string {
	switch p := strings.ToUpper(strings.TrimSpace(raw)); p {
	case ReviewPriorityP0, ReviewPriorityP1, ReviewPriorityP2, ReviewPriorityP3:
		return p
	default:
		return ""
	}
}

// reviewPriorityRank orders priorities for display: P0 first, unprioritised
// last.
func reviewPriorityRank(priority string) int {
	switch NormalizeReviewPriority(priority) {
	case ReviewPriorityP0:
		return 0
	case ReviewPriorityP1:
		return 1
	case ReviewPriorityP2:
		return 2
	case ReviewPriorityP3:
		return 3
	default:
		return 4
	}
}

// SortReviewCommentsByPriority returns a copy of comments ordered P0 first,
// unprioritised last, keeping the reviewer's order within a priority.
func SortReviewCommentsByPriority(comments []ReviewComment) []ReviewComment {
	out := slices.Clone(comments)
	slices.SortStableFunc(out, func(a, b ReviewComment) int {
		return reviewPriorityRank(a.Priority) - reviewPriorityRank(b.Priority)
	})
	return out
}

// hasP0Comment reports whether any comment is a P0 finding.
func hasP0Comment(comments []ReviewComment) bool {
	return slices.ContainsFunc(comments, func(c ReviewComment) bool {
		return NormalizeReviewPriority(c.Priority) == ReviewPriorityP0
	})
}

// EffectiveReviewVerdict is the verdict the quorum counts: the normalized
// verdict, except that an approve carrying a P0 comment is a block. A
// reviewer cannot approve while reporting a merge-blocking finding; the
// contradiction resolves fail-closed, like an unrecognized verdict.
func EffectiveReviewVerdict(v ReviewVerdict) string {
	verdict := NormalizeReviewVerdict(v.Verdict)
	if verdict == ReviewVerdictApprove && hasP0Comment(v.Comments) {
		return ReviewVerdictBlock
	}
	return verdict
}

// normalizeVerdictFindings normalizes v's comment priorities and verdict,
// recording why when a P0 finding overturned an approve.
func normalizeVerdictFindings(v ReviewVerdict) ReviewVerdict {
	if len(v.Comments) > 0 {
		v.Comments = slices.Clone(v.Comments)
		for i := range v.Comments {
			v.Comments[i].Priority = NormalizeReviewPriority(v.Comments[i].Priority)
		}
	}
	effective := EffectiveReviewVerdict(v)
	if effective != NormalizeReviewVerdict(v.Verdict) {
		v.Reasons = append([]string{p0ApproveReason}, v.Reasons...)
	}
	v.Verdict = effective
	return v
}
