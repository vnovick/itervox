package config

import (
	"fmt"
	"strings"
)

// agent.plan_split (#388): what a plan split copies from the parent to each
// sub-issue, and what happens to the parent. The defaults copy the labels
// the dispatch filter needs, the parent's assignee and the parent link, and
// hold the parent until its sub-issues are done, so a split works under any
// dispatch filter with no extra settings.

// agent.plan_split.labels values.
const (
	// PlanSplitLabelsDispatch copies the parent's labels that the tracker
	// filter's labels_any / labels_all conditions name. The default.
	PlanSplitLabelsDispatch = "dispatch"
	// PlanSplitLabelsAll copies every label of the parent.
	PlanSplitLabelsAll = "all"
	// PlanSplitLabelsNone copies no label.
	PlanSplitLabelsNone = "none"
)

// agent.plan_split.assignee values.
const (
	// PlanSplitAssigneeParent gives each sub-issue the parent's assignee.
	// The default.
	PlanSplitAssigneeParent = "parent"
	// PlanSplitAssigneeNone leaves the sub-issues unassigned.
	PlanSplitAssigneeNone = "none"
)

// agent.plan_split.parent values.
const (
	// PlanSplitParentLink makes each sub-issue a sub-issue of the parent in
	// the tracker (Linear, GitHub). Unset, parent follows
	// parent_after_split (see LinkParent).
	PlanSplitParentLink = "link"
	// PlanSplitParentNone does not link them.
	PlanSplitParentNone = "none"
)

// agent.plan_split.parent_after_split values.
const (
	// PlanSplitParentHold keeps the parent where it is and records each
	// sub-issue as its blocker, so the dispatch gate holds it until they
	// are done. The default.
	PlanSplitParentHold = "hold"
	// PlanSplitParentRun is the behaviour before #388: a parent in an
	// active state moves to the first backlog state, and nothing holds it.
	PlanSplitParentRun = "run"
)

// PlanSplitConfig is agent.plan_split. An empty field is its default (see
// the accessors), so a Config built in code splits like the loader's.
type PlanSplitConfig struct {
	Labels           string
	Assignee         string
	Parent           string
	ParentAfterSplit string
}

// LabelsMode is Labels, PlanSplitLabelsDispatch when empty.
func (c PlanSplitConfig) LabelsMode() string { return orDefault(c.Labels, PlanSplitLabelsDispatch) }

// CopyAssignee reports whether sub-issues get the parent's assignee.
func (c PlanSplitConfig) CopyAssignee() bool {
	return orDefault(c.Assignee, PlanSplitAssigneeParent) == PlanSplitAssigneeParent
}

// LinkParent reports whether sub-issues are linked under the parent. An
// unset parent follows ParentAfterSplit: hold links (in Linear the link is
// itself a hold), run does not, so labels none, assignee none and
// parent_after_split run alone give the split from before #388.
func (c PlanSplitConfig) LinkParent() bool {
	if c.Parent == "" {
		return c.HoldParent()
	}
	return c.Parent == PlanSplitParentLink
}

// HoldParent reports whether the parent waits for its sub-issues.
func (c PlanSplitConfig) HoldParent() bool {
	return orDefault(c.ParentAfterSplit, PlanSplitParentHold) == PlanSplitParentHold
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// parsePlanSplitConfig reads agent.plan_split; an unknown value fails the
// load (a typo must not quietly hold, or run, a parent).
func parsePlanSplitConfig(m map[string]any) (PlanSplitConfig, error) {
	field := func(key, def string, allowed ...string) (string, error) {
		if raw, ok := m[key]; ok && raw != nil {
			if _, isStr := raw.(string); !isStr {
				return "", fmt.Errorf("config: agent.plan_split.%s must be one of %s, got %v", key, strings.Join(allowed, ", "), raw)
			}
		}
		v := strings.ToLower(strings.TrimSpace(strField(m, key, def)))
		for _, a := range allowed {
			if v == a {
				return v, nil
			}
		}
		return "", fmt.Errorf("config: agent.plan_split.%s must be one of %s, got %q", key, strings.Join(allowed, ", "), v)
	}
	var c PlanSplitConfig
	var err error
	if c.Labels, err = field("labels", PlanSplitLabelsDispatch, PlanSplitLabelsDispatch, PlanSplitLabelsAll, PlanSplitLabelsNone); err != nil {
		return c, err
	}
	if c.Assignee, err = field("assignee", PlanSplitAssigneeParent, PlanSplitAssigneeParent, PlanSplitAssigneeNone); err != nil {
		return c, err
	}
	if raw, set := m["parent"]; set && raw != nil && strings.TrimSpace(fmt.Sprint(raw)) != "" {
		if c.Parent, err = field("parent", "", PlanSplitParentLink, PlanSplitParentNone); err != nil {
			return c, err
		}
	} else {
		strField(m, "parent", "") // unset: follows parent_after_split
	}
	if c.ParentAfterSplit, err = field("parent_after_split", PlanSplitParentHold, PlanSplitParentHold, PlanSplitParentRun); err != nil {
		return c, err
	}
	return c, nil
}
