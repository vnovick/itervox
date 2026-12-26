package config

import (
	"fmt"
	"path"
	"strings"
)

// MergePRPolicy is agent.merge_pr (#398): the conditions the merge_pr
// agent action adds for stacked pull requests that merge into a stack
// root. The zero value adds none, so merge_pr behaves as before.
//
// Every key fails the load when it is malformed (a string where a list
// belongs, a bad glob, a non-boolean switch): a typo must never turn a
// condition off.
type MergePRPolicy struct {
	// AllowedBases are path.Match globs: merge_pr refuses a pull request
	// whose base branch matches none of them (base_not_allowed). Empty:
	// any base.
	AllowedBases []string
	// BlockersFirst refuses while any blocker of the issue has an open
	// pull request, or has no merged one and is not terminal
	// (blocker_open).
	BlockersFirst bool
	// SameParent refuses unless the base branch is the branch of the
	// issue's parent or of another sub-issue of the same parent
	// (base_outside_parent). An issue with no parent is refused.
	SameParent bool
	// RequiredChecks are check names that must all pass on the pull
	// request's head when its base has no required checks. Empty keeps
	// the unarmed_gate refusal.
	RequiredChecks []string
}

// BaseAllowed reports whether base matches one of AllowedBases. An empty
// list allows any base; an empty base matches nothing.
func (p MergePRPolicy) BaseAllowed(base string) bool {
	if len(p.AllowedBases) == 0 {
		return true
	}
	if base == "" {
		return false
	}
	for _, g := range p.AllowedBases {
		if ok, err := path.Match(g, base); err == nil && ok {
			return true
		}
	}
	return false
}

// parseMergePRPolicy reads agent.merge_pr.
func parseMergePRPolicy(m map[string]any) (MergePRPolicy, error) {
	var p MergePRPolicy
	var err error
	if p.AllowedBases, err = strictStringList(m, "allowed_bases"); err != nil {
		return p, err
	}
	for _, g := range p.AllowedBases {
		if _, err := path.Match(g, ""); err != nil {
			return p, fmt.Errorf("config: agent.merge_pr.allowed_bases: %q is not a valid glob: %w", g, err)
		}
	}
	if p.BlockersFirst, err = strictBool(m, "blockers_first"); err != nil {
		return p, err
	}
	if p.SameParent, err = strictBool(m, "same_parent"); err != nil {
		return p, err
	}
	if p.RequiredChecks, err = strictStringList(m, "required_checks"); err != nil {
		return p, err
	}
	return p, nil
}

// strictStringList reads m[key] as a list of non-empty strings (trimmed),
// recording the read like strSliceField. Absent or null: nil. Anything
// else that is not such a list fails.
func strictStringList(m map[string]any, key string) ([]string, error) {
	got := strSliceField(m, key, nil)
	raw, set := m[key]
	if !set || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("config: agent.merge_pr.%s must be a list of strings, got %v", key, raw)
	}
	if len(got) != len(items) {
		return nil, fmt.Errorf("config: agent.merge_pr.%s must be a list of strings, got %v", key, raw)
	}
	out := make([]string, 0, len(got))
	for _, s := range got {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, fmt.Errorf("config: agent.merge_pr.%s has an empty entry", key)
		}
		out = append(out, s)
	}
	return out, nil
}

// strictBool reads m[key] as a boolean, recording the read like boolField.
// Absent or null: false. A value of another type fails.
func strictBool(m map[string]any, key string) (bool, error) {
	v := boolField(m, key, false)
	if raw, set := m[key]; set && raw != nil {
		if _, ok := raw.(bool); !ok {
			return false, fmt.Errorf("config: agent.merge_pr.%s must be true or false, got %v", key, raw)
		}
	}
	return v, nil
}
