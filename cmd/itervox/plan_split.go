package main

import (
	"slices"
	"strings"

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
		in.Labels = uniqueFold(parent.Labels)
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
	for _, l := range uniqueFold(labels) {
		if want[strings.ToLower(strings.TrimSpace(l))] {
			out = append(out, l)
		}
	}
	return out
}

// uniqueFold drops blank labels and repeats that differ only in case.
func uniqueFold(labels []string) []string {
	var out []string
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if l != "" && !slices.ContainsFunc(out, func(have string) bool { return strings.EqualFold(have, l) }) {
			out = append(out, l)
		}
	}
	return out
}

// isSplitChild reports whether identifier is a sub-issue a split created.
// Its step comes from an approved plan, so it never gets a plan of its own.
func (s *planService) isSplitChild(identifier string) bool {
	plans, _ := s.store.List()
	for _, p := range plans {
		if p.Status != issueplan.StatusSplit {
			continue
		}
		for _, c := range p.Children {
			if c.Identifier == identifier {
				return true
			}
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
