package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issuefilter"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/tracker"
)

// What a plan split's sub-issues take from the parent (agent.plan_split,
// #388). Without the labels and assignee a dispatch filter reads, no
// sub-issue is ever dispatched; without the parent link they read as
// unrelated issues; without the hold the parent runs the whole plan while
// its sub-issues wait.

// splitInheritance is the part of each sub-issue's tracker.NewIssue that
// comes from the parent under agent.plan_split.
func (s *planService) splitInheritance(parent *domain.Issue) tracker.NewIssue {
	ps := s.cfg.Agent.PlanSplit
	var in tracker.NewIssue
	switch ps.LabelsMode() {
	case config.PlanSplitLabelsAll:
		in.Labels = config.NormalizeCreateIssueLabels(parent.Labels)
	case config.PlanSplitLabelsDispatch:
		in.Labels = dispatchLabels(parent.Labels, s.dispatchFilter())
	}
	if ps.CopyAssignee() {
		in.Assignees = slices.Clone(parent.Assignees)
	}
	if ps.LinkParent() {
		in.ParentID = parent.ID
	}
	if ps.HoldParent() {
		in.BlocksID = parent.ID
	}
	return in
}

// dispatchFilter is the tracker's read filter now: the runtime one where
// the tracker has one (a filter saved from the dashboard), else the
// configured tracker.filter or legacy scope keys.
func (s *planService) dispatchFilter() issuefilter.Filter {
	if fm, ok := s.tracker.(tracker.FilterManager); ok {
		return fm.Filter()
	}
	return s.cfg.Tracker.EffectiveFilter()
}

// filterLabels are the labels f's labels_any and labels_all conditions
// name, lower-cased. labels_none is left out: a sub-issue never needs a
// label to be dispatched because a filter excludes it.
func filterLabels(f issuefilter.Filter) map[string]bool {
	out := map[string]bool{}
	for _, g := range f {
		for _, l := range slices.Concat(g.LabelsAny, g.LabelsAll) {
			if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
				out[l] = true
			}
		}
	}
	return out
}

// dispatchLabels are the labels among the parent's that f's label
// conditions name: the ones a sub-issue needs to match f as the parent does.
func dispatchLabels(labels []string, f issuefilter.Filter) []string {
	want := filterLabels(f)
	var out []string
	for _, l := range config.NormalizeCreateIssueLabels(labels) {
		if want[strings.ToLower(strings.TrimSpace(l))] {
			out = append(out, l)
		}
	}
	return out
}

// isSplitChild reports whether identifier is a sub-issue a split created.
// Its step comes from an approved plan, so it never gets a plan of its own.
// It fails closed: with a plan file it cannot read (which may be the split
// that made identifier) it answers true, and the hook drafts nothing.
func (s *planService) isSplitChild(identifier string) bool {
	plans, errs := s.store.List()
	if len(errs) > 0 {
		s.logger.Warn("planner: a plan file is unreadable, so it is unknown whether this issue is a split's sub-issue; "+
			"no plan is drafted automatically for any issue until the file is fixed or removed",
			"issue_identifier", identifier, "plans_dir", s.store.Dir(), "error", errors.Join(errs...))
		return true
	}
	for _, p := range plans {
		if p.Status == issueplan.StatusSplit && p.Identifier != identifier &&
			slices.Contains(issueplan.ApprovedIdentifiers(p), identifier) {
			return true
		}
	}
	return false
}

// splitFilterGaps names what the dispatch filter needs that a split, under
// agent.plan_split, would not copy to its sub-issues: "labels" when a
// label condition is set and no label is copied, "assignee" when an
// assignee condition is set and the assignee is not. Empty when every
// sub-issue can match the filter the way its parent does.
func splitFilterGaps(f issuefilter.Filter, ps config.PlanSplitConfig) []string {
	var gaps []string
	if ps.LabelsMode() == config.PlanSplitLabelsNone && len(filterLabels(f)) > 0 {
		gaps = append(gaps, "labels")
	}
	if !ps.CopyAssignee() && len(f.Assignees()) > 0 {
		gaps = append(gaps, "assignee")
	}
	return gaps
}

// renderPlanSplitGaps writes doctor's agent.plan_split warning.
func renderPlanSplitGaps(b *strings.Builder, gaps []string) {
	for _, g := range gaps {
		switch g {
		case "labels":
			b.WriteString("WARNING: the tracker filter needs labels, but agent.plan_split.labels is none: a plan split's sub-issues would never be dispatched — set it to dispatch (the default)\n")
		case "assignee":
			b.WriteString("WARNING: the tracker filter needs an assignee, but agent.plan_split.assignee is none: a plan split's sub-issues would never be dispatched — set it to parent (the default)\n")
		}
	}
}

// failedFollowUps are the follow-up writes cerr says did not land: the
// ones a tracker.FollowUpError names, else (an error the adapter did not
// itemise) every one in asked for. Redoing a write that did land changes
// nothing (tracker.IssueLinker).
func failedFollowUps(cerr error, in tracker.NewIssue) []string {
	var fe *tracker.FollowUpError
	if errors.As(cerr, &fe) && len(fe.Failed) > 0 {
		return slices.Clone(fe.Failed)
	}
	return in.FollowUps()
}

// finishChild redoes the writes child still owes and records what is
// left; an error when any is.
func (s *planService) finishChild(ctx context.Context, identifier string, child issueplan.Child, source string, in tracker.NewIssue) (issueplan.Plan, error) {
	l, ok := s.tracker.(tracker.IssueLinker)
	var lerr error
	left := child.Pending
	if !ok {
		lerr = fmt.Errorf("%s still needs its %s write, and the tracker cannot redo it", child.Identifier, strings.Join(left, ", "))
	} else if lerr = l.LinkIssue(ctx, child.IssueID, source, in, child.Pending); lerr == nil {
		left = nil
	} else {
		left = failedFollowUps(lerr, in)
		left = slices.DeleteFunc(left, func(p string) bool { return !slices.Contains(child.Pending, p) })
		if len(left) == 0 {
			left = child.Pending
		}
	}
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, _ bool) error {
		for i := range cur.Children {
			if cur.Children[i].StepID == child.StepID {
				cur.Children[i].Pending = slices.Clone(left)
			}
		}
		cur.UpdatedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		if slices.Contains(left, issueplan.PendingBlocks) {
			s.setHoldWriteFailed(identifier, true) // the plan file cannot say the hold is still owed
		}
		return issueplan.Plan{}, errors.Join(err, lerr) // keep the tracker cause
	}
	s.syncPlanApproval(p) // releases the split hold once no hold write is owed
	if lerr != nil {
		return p, lerr
	}
	s.logger.Info("planner: sub-issue's tracker writes done", "issue_identifier", identifier, "sub_issue", child.Identifier)
	return p, nil
}

// childByStep is p's child for step, zero when it has none.
func childByStep(p issueplan.Plan, step string) issueplan.Child {
	for _, c := range p.Children {
		if c.StepID == step {
			return c
		}
	}
	return issueplan.Child{}
}
