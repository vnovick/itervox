package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// LabelTransition is one tracker.label_transitions entry (#368): when an
// issue in the daemon's scope moves into OnState, the daemon itself removes
// Remove and adds Add on that issue, with no agent run. Read once at load
// (not a cfgMu field).
type LabelTransition struct {
	// OnState is the tracker state that applies the transition, compared
	// ignoring case. Terminal states are allowed: no worker is started.
	OnState string
	// Add and Remove are label names. Labels are named, never created: an
	// add whose label the tracker does not have fails (and is retried), and
	// `itervox doctor` names it.
	Add    []string
	Remove []string
	// OnlyManaged (default true) limits the transition to issues an
	// itervox worker or reviewer run started on, as the daemon itself
	// recorded at dispatch.
	OnlyManaged bool
}

// labelTransitionKeys are the keys one entry may set.
var labelTransitionKeys = []string{"add", "on_state", "only_managed", "remove"}

// parseLabelTransitions reads tracker.label_transitions. A malformed entry
// fails the load, so a typo never silently disables a transition.
func parseLabelTransitions(raw any) ([]LabelTransition, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("config: tracker.label_transitions must be a list")
	}
	out := make([]LabelTransition, 0, len(items))
	for i, item := range items {
		t, err := parseLabelTransition(item)
		if err != nil {
			return nil, fmt.Errorf("config: tracker.label_transitions[%d]: %w", i, err)
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func parseLabelTransition(item any) (LabelTransition, error) {
	t := LabelTransition{OnlyManaged: true}
	m, ok := asStringMap(item)
	if !ok {
		return t, errors.New("an entry must be an object with on_state, add and/or remove")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !slices.Contains(labelTransitionKeys, k) {
			return t, fmt.Errorf("unknown key %q (an entry sets %s)", k, strings.Join(labelTransitionKeys, ", "))
		}
	}
	s, _ := m["on_state"].(string)
	t.OnState = strings.TrimSpace(s)
	if t.OnState == "" {
		return t, errors.New("on_state must be a non-empty string")
	}
	var err error
	if t.Add, err = labelTransitionNames(m, "add"); err != nil {
		return t, err
	}
	if t.Remove, err = labelTransitionNames(m, "remove"); err != nil {
		return t, err
	}
	if len(t.Add) == 0 && len(t.Remove) == 0 {
		return t, errors.New("set add, remove or both")
	}
	for _, a := range t.Add {
		if containsFold(t.Remove, a) {
			return t, fmt.Errorf("label %q is in both add and remove", a)
		}
	}
	if v, set := m["only_managed"]; set && v != nil {
		b, ok := v.(bool)
		if !ok {
			return t, errors.New("only_managed must be true or false")
		}
		t.OnlyManaged = b
	}
	return t, nil
}

// labelTransitionNames reads a list of label names, trimmed and
// de-duplicated ignoring case; a blank or non-string name is an error.
func labelTransitionNames(m map[string]any, key string) ([]string, error) {
	v, set := m[key]
	if !set || v == nil {
		return nil, nil
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of label names", key)
	}
	var out []string
	for _, r := range raw {
		s, ok := r.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%s holds a blank or non-string label name", key)
		}
		if s = strings.TrimSpace(s); !containsFold(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
}

// LabelTransitionsFor merges the transitions whose on_state is state
// (ignoring case) into one label edit. managed says whether itervox ran on
// the issue: a transition with OnlyManaged applies only then. A label both
// added by one matching transition and removed by another is added (the
// later entry cannot undo an earlier add silently; config order wins for
// adds). matched reports whether any transition applied.
func (t TrackerConfig) LabelTransitionsFor(state string, managed bool) (add, remove []string, matched bool) {
	state = strings.TrimSpace(state)
	if state == "" {
		return nil, nil, false
	}
	for _, lt := range t.LabelTransitions {
		if !strings.EqualFold(lt.OnState, state) || (lt.OnlyManaged && !managed) {
			continue
		}
		matched = true
		for _, a := range lt.Add {
			if !containsFold(add, a) {
				add = append(add, a)
			}
		}
		for _, r := range lt.Remove {
			if !containsFold(remove, r) {
				remove = append(remove, r)
			}
		}
	}
	var keep []string
	for _, r := range remove {
		if !containsFold(add, r) {
			keep = append(keep, r)
		}
	}
	return add, keep, matched
}

// LabelTransitionsWatchAll reports whether any transition applies to issues
// itervox did not run on (only_managed: false), so the daemon also watches
// the issues it only saw in its scope.
func (t TrackerConfig) LabelTransitionsWatchAll() bool {
	return slices.ContainsFunc(t.LabelTransitions, func(lt LabelTransition) bool { return !lt.OnlyManaged })
}

// LabelTransitionLabels lists every label the transitions add or remove,
// de-duplicated ignoring case, in config order (`itervox doctor`).
func (t TrackerConfig) LabelTransitionLabels() []string {
	var out []string
	for _, lt := range t.LabelTransitions {
		for _, n := range slices.Concat(lt.Remove, lt.Add) {
			if !containsFold(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}
