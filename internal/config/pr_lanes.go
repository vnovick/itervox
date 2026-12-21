package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// PR lanes (#389): a group of automations that share a pull request. At
// most one run per pull request across the group; events that arrive close
// together, or while the group's run is going, start one run with all of
// them; rounds are counted per kind and capped. The orchestrator keeps each
// lane's per-PR state (State.PRLanes). pr_lanes is load-time config: read
// only after startup, NOT in the cfgMu allowlist.

// PR lane values.
const (
	// PRLaneConcurrencyPerPR is the only concurrency: at most one run per
	// pull request across the lane's automations.
	PRLaneConcurrencyPerPR = "per_pr"
	// PRLaneOnCapNeedsPerson is the only on_cap: a capped kind raises one
	// needs-person item per (issue, PR, kind, head) and starts no run.
	PRLaneOnCapNeedsPerson = "needs_person"
	// DefaultPRLaneCoalesceWindowSeconds is coalesce_window_seconds when the
	// lane does not set it.
	DefaultPRLaneCoalesceWindowSeconds = 60
	// MaxPRLaneCoalesceWindowSeconds bounds coalesce_window_seconds (a day).
	MaxPRLaneCoalesceWindowSeconds = 24 * 60 * 60
)

// prLaneKeys are the keys a pr_lanes entry may set.
var prLaneKeys = []string{"automations", "coalesce", "coalesce_window_seconds", "concurrency", "id", "max_rounds", "on_cap", "once_per_head"}

// PRLaneTriggerTypes are the triggers a rule in a PR lane may have: the four
// PR events, and the cron sweep and tracker comment a lane bridges to the
// issue's pull request. Any other trigger (a rate_limited fallback, an
// input_required answer, run_failed, ...) depends on its own dispatch: a
// lane would hold it back for the coalesce window, fold it into another
// rule's run, or drop it (once_per_head, a round cap), while its producer
// counts it as dispatched.
var PRLaneTriggerTypes = []string{
	AutomationTriggerPRCheckCompleted, AutomationTriggerPRSynchronized,
	AutomationTriggerPRReviewSubmitted, AutomationTriggerPRMergeableChanged,
	AutomationTriggerCron, AutomationTriggerTrackerComment,
}

// IsPRLaneTrigger reports whether a rule with triggerType may be in a PR
// lane (PRLaneTriggerTypes).
func IsPRLaneTrigger(triggerType string) bool {
	return slices.Contains(PRLaneTriggerTypes, triggerType)
}

// PRLaneConfig is one entry of the pr_lanes list.
type PRLaneConfig struct {
	ID string
	// Automations are the ids of the automation rules in the lane: each a
	// defined rule with one of PRLaneTriggerTypes, and in one lane at most
	// (ValidatePRLanes).
	Automations []string
	// Concurrency is PRLaneConcurrencyPerPR.
	Concurrency string
	// Coalesce: the events that arrive within the window, or while the
	// lane's run is going, start one run with all of them. Off: each event
	// starts its own run, still one at a time per pull request.
	Coalesce bool
	// CoalesceWindowSeconds is how long the lane waits after its first
	// pending event before it starts a run. 0 starts a lone event at once;
	// events that arrive during a run still wait for its end and start one
	// follow-up run.
	CoalesceWindowSeconds int
	// OncePerHead: a run that only events other than the four PR events
	// (a cron sweep, a tracker comment) would start is skipped when the lane
	// already ran on the pull request's head and no PR event arrived since
	// that run started.
	OncePerHead bool
	// MaxRounds caps the rounds per kind.
	MaxRounds PRLaneMaxRounds
	// OnCap is PRLaneOnCapNeedsPerson.
	OnCap string
}

// PRLaneMaxRounds is a lane's round caps: PerKind[kind] when set, else
// Default. 0 is unlimited.
type PRLaneMaxRounds struct {
	Default int
	// PerKind is keyed by kind, lower case: a check name, "review",
	// "conflict", "push", or another trigger's type.
	PerKind map[string]int
}

// For is kind's cap (0: unlimited).
func (m PRLaneMaxRounds) For(kind string) int {
	if n, ok := m.PerKind[kind]; ok {
		return n
	}
	return m.Default
}

// PRLane returns the lane named id.
func (c *Config) PRLane(id string) (PRLaneConfig, bool) {
	i := slices.IndexFunc(c.PRLanes, func(l PRLaneConfig) bool { return l.ID == id })
	if i < 0 {
		return PRLaneConfig{}, false
	}
	return c.PRLanes[i], true
}

// PRLaneOf returns the lane automationID belongs to.
func (c *Config) PRLaneOf(automationID string) (PRLaneConfig, bool) {
	if automationID == "" {
		return PRLaneConfig{}, false
	}
	i := slices.IndexFunc(c.PRLanes, func(l PRLaneConfig) bool { return slices.Contains(l.Automations, automationID) })
	if i < 0 {
		return PRLaneConfig{}, false
	}
	return c.PRLanes[i], true
}

// parsePRLanes reads the pr_lanes list. A malformed entry fails the load
// with an error that names it: a typo must not quietly turn a lane off.
func parsePRLanes(raw any) ([]PRLaneConfig, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("config: pr_lanes must be a list of lanes")
	}
	lanes := make([]PRLaneConfig, 0, len(items))
	for i, item := range items {
		lane, err := parsePRLane(item)
		if err != nil {
			return nil, fmt.Errorf("config: %s: %w", prLaneName(i, lane.ID), err)
		}
		lanes = append(lanes, lane)
	}
	if len(lanes) == 0 {
		return nil, nil
	}
	return lanes, nil
}

// prLaneName names a lane in an error: its index and, when known, its id.
func prLaneName(i int, id string) string {
	if id == "" {
		return fmt.Sprintf("pr_lanes[%d]", i)
	}
	return fmt.Sprintf("pr_lanes[%d] (%s)", i, id)
}

// parsePRLane reads one lane, with the defaults for what it leaves out. The
// returned lane carries the id even on an error, for the error's name.
func parsePRLane(item any) (PRLaneConfig, error) {
	lane := PRLaneConfig{
		Concurrency:           PRLaneConcurrencyPerPR,
		Coalesce:              true,
		CoalesceWindowSeconds: DefaultPRLaneCoalesceWindowSeconds,
		OncePerHead:           true,
		OnCap:                 PRLaneOnCapNeedsPerson,
	}
	m, ok := asStringMap(item)
	if !ok {
		return lane, errors.New("a lane must be an object")
	}
	if id, ok := m["id"].(string); ok {
		lane.ID = strings.TrimSpace(id)
	} else if v, set := m["id"]; set && v != nil {
		return lane, errors.New("id must be a string")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !slices.Contains(prLaneKeys, k) {
			return lane, fmt.Errorf("unknown key %q (a lane sets %s)", k, strings.Join(prLaneKeys, ", "))
		}
	}
	var err error
	if lane.Automations, err = prLaneStrings(m, "automations"); err != nil {
		return lane, err
	}
	if s, set, err := prLaneString(m, "concurrency"); err != nil {
		return lane, err
	} else if set && s != PRLaneConcurrencyPerPR {
		return lane, fmt.Errorf("concurrency must be %q (got %q)", PRLaneConcurrencyPerPR, s)
	}
	if s, set, err := prLaneString(m, "on_cap"); err != nil {
		return lane, err
	} else if set && s != PRLaneOnCapNeedsPerson {
		return lane, fmt.Errorf("on_cap must be %q (got %q)", PRLaneOnCapNeedsPerson, s)
	}
	if lane.Coalesce, err = prLaneBool(m, "coalesce", true); err != nil {
		return lane, err
	}
	if lane.OncePerHead, err = prLaneBool(m, "once_per_head", true); err != nil {
		return lane, err
	}
	if v, set := m["coalesce_window_seconds"]; set && v != nil {
		n, ok := wholeNumber(v)
		if !ok || n < 0 || n > MaxPRLaneCoalesceWindowSeconds {
			return lane, fmt.Errorf("coalesce_window_seconds must be a whole number from 0 to %d", MaxPRLaneCoalesceWindowSeconds)
		}
		lane.CoalesceWindowSeconds = n
	}
	if lane.MaxRounds, err = parsePRLaneMaxRounds(m["max_rounds"]); err != nil {
		return lane, err
	}
	return lane, nil
}

// parsePRLaneMaxRounds reads max_rounds: {"default": n, "per_kind": {kind:
// n}}, or a number as the default alone. Absent: unlimited.
func parsePRLaneMaxRounds(raw any) (PRLaneMaxRounds, error) {
	var out PRLaneMaxRounds
	if raw == nil {
		return out, nil
	}
	if n, ok := wholeNumber(raw); ok {
		if n < 0 {
			return out, errors.New("max_rounds must be 0 (unlimited) or more")
		}
		out.Default = n
		return out, nil
	}
	m, ok := asStringMap(raw)
	if !ok {
		return out, errors.New(`max_rounds must be a number or {"default": n, "per_kind": {"<kind>": n}}`)
	}
	for k := range m {
		if k != "default" && k != "per_kind" {
			return out, fmt.Errorf("max_rounds: unknown key %q (keys: default, per_kind)", k)
		}
	}
	if v, set := m["default"]; set && v != nil {
		n, ok := wholeNumber(v)
		if !ok || n < 0 {
			return out, errors.New("max_rounds.default must be a whole number, 0 (unlimited) or more")
		}
		out.Default = n
	}
	if v, set := m["per_kind"]; set && v != nil {
		kinds, ok := asStringMap(v)
		if !ok {
			return out, errors.New(`max_rounds.per_kind must be an object: {"<kind>": n}`)
		}
		out.PerKind = make(map[string]int, len(kinds))
		for k, v := range kinds {
			kind := strings.ToLower(strings.TrimSpace(k))
			if kind == "" {
				return out, errors.New("max_rounds.per_kind: a kind is empty")
			}
			n, ok := wholeNumber(v)
			if !ok || n < 0 {
				return out, fmt.Errorf("max_rounds.per_kind.%s must be a whole number, 0 (unlimited) or more", k)
			}
			if _, dup := out.PerKind[kind]; dup {
				return out, fmt.Errorf("max_rounds.per_kind: kind %q is set twice", kind)
			}
			out.PerKind[kind] = n
		}
	}
	return out, nil
}

// prLaneString reads an optional string key.
func prLaneString(m map[string]any, key string) (s string, set bool, err error) {
	v, set := m[key]
	if !set || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	return strings.TrimSpace(s), true, nil
}

// prLaneBool reads an optional boolean key.
func prLaneBool(m map[string]any, key string, def bool) (bool, error) {
	v, set := m[key]
	if !set || v == nil {
		return def, nil
	}
	b, ok := v.(bool)
	if !ok {
		return def, fmt.Errorf("%s must be true or false", key)
	}
	return b, nil
}

// prLaneStrings reads a list of strings.
func prLaneStrings(m map[string]any, key string) ([]string, error) {
	v, set := m[key]
	if !set || v == nil {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of automation ids", key)
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%s[%d] must be an automation id", key, i)
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, nil
}

// wholeNumber reads a YAML or JSON number that is a whole number.
func wholeNumber(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n != math.Trunc(n) || math.Abs(n) > math.MaxInt32 {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

// ValidatePRLanes checks the lanes against the automation rules: every lane
// has an id no other lane has and at least one automation, every automation
// a lane names is defined with one of PRLaneTriggerTypes, and none is in two
// lanes (or twice in one). Load calls it; so does a runtime save of the
// automations, so a rule a lane names can be neither removed nor given
// another trigger.
func ValidatePRLanes(lanes []PRLaneConfig, automations []AutomationConfig) error {
	defined := make(map[string]bool, len(automations))
	trigger := make(map[string]string, len(automations))
	for _, a := range automations {
		if a.ID != "" {
			defined[a.ID] = true
			trigger[a.ID] = a.Trigger.Type
		}
	}
	ids := make(map[string]bool, len(lanes))
	owner := map[string]string{}
	for i, lane := range lanes {
		name := prLaneName(i, lane.ID)
		if lane.ID == "" {
			return fmt.Errorf("config: %s: id is required", name)
		}
		if ids[lane.ID] {
			return fmt.Errorf("config: %s: another lane already has the id %q", name, lane.ID)
		}
		ids[lane.ID] = true
		if lane.Concurrency != "" && lane.Concurrency != PRLaneConcurrencyPerPR {
			return fmt.Errorf("config: %s: concurrency must be %q", name, PRLaneConcurrencyPerPR)
		}
		if lane.OnCap != "" && lane.OnCap != PRLaneOnCapNeedsPerson {
			return fmt.Errorf("config: %s: on_cap must be %q", name, PRLaneOnCapNeedsPerson)
		}
		if len(lane.Automations) == 0 {
			return fmt.Errorf("config: %s: automations is required: the ids of the automation rules in the lane", name)
		}
		for _, id := range lane.Automations {
			if !defined[id] {
				return fmt.Errorf("config: %s: automation %q is not defined in automations", name, id)
			}
			if t := trigger[id]; !IsPRLaneTrigger(t) {
				return fmt.Errorf("config: %s: automation %q has trigger %q, which a lane does not take (a lane's rules are %s)",
					name, id, t, strings.Join(PRLaneTriggerTypes, ", "))
			}
			if prev, taken := owner[id]; taken {
				if prev == lane.ID {
					return fmt.Errorf("config: %s: automation %q is listed twice", name, id)
				}
				return fmt.Errorf("config: %s: automation %q is already in lane %q: an automation belongs to one lane at most", name, id, prev)
			}
			owner[id] = lane.ID
		}
	}
	return nil
}
