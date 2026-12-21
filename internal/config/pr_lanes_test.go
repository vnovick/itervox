package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// prLaneAutomations are the automation rules the pr_lanes tests group.
const prLaneAutomations = `
  "automations": [
    {"id": "check-done", "profile": "fixer", "trigger": {"type": "pr_check_completed"}},
    {"id": "review-changes", "profile": "fixer", "trigger": {"type": "pr_review_submitted"}},
    {"id": "conflict", "profile": "fixer", "trigger": {"type": "pr_mergeable_changed"}},
    {"id": "sweep", "profile": "fixer", "trigger": {"type": "cron", "cron": "0 * * * *"}},
  ],`

// prLaneProject writes a project settings file with the test automations and
// lanes (a JSON list) and returns the workflow path.
func prLaneProject(t *testing.T, lanes string) string {
	t.Helper()
	return layeredProject(t, "", "", "{"+prLaneAutomations+"\n  \"pr_lanes\": "+lanes+",\n}")
}

// TestPRLanesParseWithDefaults (#389): a lane loads from a settings file
// with every key it leaves out at its default, and max_rounds takes both
// its object form (per_kind keys lower-cased) and a bare number.
func TestPRLanesParseWithDefaults(t *testing.T) {
	wf := prLaneProject(t, `[
    {"id": "pr-fix", "automations": ["check-done", "review-changes", "conflict", "sweep"],
     "max_rounds": {"default": 2, "per_kind": {"Greptile": 3, "ci": 0}}},
    {"id": "other", "automations": [], "coalesce": false, "coalesce_window_seconds": 0, "once_per_head": false,
     "concurrency": "per_pr", "on_cap": "needs_person", "max_rounds": 2}
  ]`)
	_, err := config.Load(wf)
	require.Error(t, err, "a lane with no automations is refused")
	assert.Contains(t, err.Error(), "pr_lanes[1] (other): automations is required")

	wf = prLaneProject(t, `[
    {"id": "pr-fix", "automations": ["check-done", "review-changes", "conflict"],
     "max_rounds": {"default": 2, "per_kind": {"Greptile": 3, "ci": 0}}},
    {"id": "sweeps", "automations": ["sweep"], "coalesce": false, "coalesce_window_seconds": 0,
     "once_per_head": false, "concurrency": "per_pr", "on_cap": "needs_person", "max_rounds": 2}
  ]`)
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.Len(t, cfg.PRLanes, 2)

	fix := cfg.PRLanes[0]
	assert.Equal(t, "pr-fix", fix.ID)
	assert.Equal(t, []string{"check-done", "review-changes", "conflict"}, fix.Automations)
	assert.Equal(t, config.PRLaneConcurrencyPerPR, fix.Concurrency, "concurrency defaults to per_pr")
	assert.True(t, fix.Coalesce, "coalesce defaults to true")
	assert.Equal(t, config.DefaultPRLaneCoalesceWindowSeconds, fix.CoalesceWindowSeconds, "the window defaults to 60 seconds")
	assert.Equal(t, 60, fix.CoalesceWindowSeconds)
	assert.True(t, fix.OncePerHead, "once_per_head defaults to true")
	assert.Equal(t, config.PRLaneOnCapNeedsPerson, fix.OnCap, "on_cap defaults to needs_person")
	assert.Equal(t, 2, fix.MaxRounds.Default)
	assert.Equal(t, map[string]int{"greptile": 3, "ci": 0}, fix.MaxRounds.PerKind, "per_kind keys are lower-cased")
	assert.Equal(t, 3, fix.MaxRounds.For("greptile"))
	assert.Equal(t, 0, fix.MaxRounds.For("ci"), "an explicit 0 makes that kind unlimited")
	assert.Equal(t, 2, fix.MaxRounds.For("review"), "a kind without its own cap takes the default")

	sweeps := cfg.PRLanes[1]
	assert.False(t, sweeps.Coalesce)
	assert.Equal(t, 0, sweeps.CoalesceWindowSeconds, "an explicit 0 window is kept")
	assert.False(t, sweeps.OncePerHead)
	assert.Equal(t, 2, sweeps.MaxRounds.Default, "a bare number is the default cap")
	assert.Empty(t, sweeps.MaxRounds.PerKind)

	lane, ok := cfg.PRLaneOf("review-changes")
	require.True(t, ok)
	assert.Equal(t, "pr-fix", lane.ID)
	_, ok = cfg.PRLaneOf("nightly")
	assert.False(t, ok, "an automation in no lane has none")
	got, ok := cfg.PRLane("sweeps")
	require.True(t, ok)
	assert.Equal(t, []string{"sweep"}, got.Automations)

	// Explain names the layer the list came from.
	settings, err := config.Explain(wf)
	require.NoError(t, err)
	var found bool
	for _, s := range settings {
		if s.Key == "pr_lanes" {
			found = true
			assert.Equal(t, config.LayerProject, s.Layer)
			assert.False(t, s.Unread, "the loader reads pr_lanes")
		}
	}
	assert.True(t, found, "Explain lists pr_lanes")
}

// TestPRLanesAbsentMeansNone (#389): a project without pr_lanes loads with
// no lane, so every automation behaves as before.
func TestPRLanesAbsentMeansNone(t *testing.T) {
	wf := layeredProject(t, "", "", "{"+prLaneAutomations+"\n}")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.PRLanes)
	_, ok := cfg.PRLaneOf("check-done")
	assert.False(t, ok)
}

// TestPRLanesRefusals (#389): each malformed lane fails the load with an
// error that names the lane and what is wrong.
func TestPRLanesRefusals(t *testing.T) {
	cases := []struct {
		name  string
		lanes string
		want  string
	}{
		{"not a list", `{"id": "x"}`, `"pr_lanes" must be a list`},
		{"entry not an object", `["pr-fix"]`, "pr_lanes[0]: a lane must be an object"},
		{"missing id", `[{"automations": ["check-done"]}]`, "pr_lanes[0]: id is required"},
		{"id not a string", `[{"id": 7, "automations": ["check-done"]}]`, "pr_lanes[0]: id must be a string"},
		{"duplicate id", `[{"id": "a", "automations": ["check-done"]}, {"id": "a", "automations": ["sweep"]}]`,
			`pr_lanes[1] (a): another lane already has the id "a"`},
		{"missing automations", `[{"id": "a"}]`, "pr_lanes[0] (a): automations is required"},
		{"automations not a list", `[{"id": "a", "automations": "check-done"}]`, "automations must be a list of automation ids"},
		{"empty automation id", `[{"id": "a", "automations": [""]}]`, "automations[0] must be an automation id"},
		{"unknown automation", `[{"id": "a", "automations": ["check-done", "nope"]}]`,
			`pr_lanes[0] (a): automation "nope" is not defined in automations`},
		{"automation in two lanes", `[{"id": "a", "automations": ["check-done"]}, {"id": "b", "automations": ["sweep", "check-done"]}]`,
			`pr_lanes[1] (b): automation "check-done" is already in lane "a": an automation belongs to one lane at most`},
		{"automation listed twice", `[{"id": "a", "automations": ["check-done", "check-done"]}]`,
			`automation "check-done" is listed twice`},
		{"concurrency", `[{"id": "a", "automations": ["check-done"], "concurrency": "per_issue"}]`,
			`pr_lanes[0] (a): concurrency must be "per_pr" (got "per_issue")`},
		{"on_cap", `[{"id": "a", "automations": ["check-done"], "on_cap": "pause"}]`,
			`pr_lanes[0] (a): on_cap must be "needs_person" (got "pause")`},
		{"coalesce not a bool", `[{"id": "a", "automations": ["check-done"], "coalesce": "yes"}]`, "coalesce must be true or false"},
		{"once_per_head not a bool", `[{"id": "a", "automations": ["check-done"], "once_per_head": 1}]`, "once_per_head must be true or false"},
		{"negative window", `[{"id": "a", "automations": ["check-done"], "coalesce_window_seconds": -1}]`,
			"coalesce_window_seconds must be a whole number from 0 to 86400"},
		{"window too long", `[{"id": "a", "automations": ["check-done"], "coalesce_window_seconds": 86401}]`,
			"coalesce_window_seconds must be a whole number from 0 to 86400"},
		{"fractional window", `[{"id": "a", "automations": ["check-done"], "coalesce_window_seconds": 1.5}]`,
			"coalesce_window_seconds must be a whole number"},
		{"max_rounds string", `[{"id": "a", "automations": ["check-done"], "max_rounds": "two"}]`,
			`max_rounds must be a number or {"default": n, "per_kind": {"<kind>": n}}`},
		{"max_rounds negative", `[{"id": "a", "automations": ["check-done"], "max_rounds": -2}]`, "max_rounds must be 0 (unlimited) or more"},
		{"max_rounds unknown key", `[{"id": "a", "automations": ["check-done"], "max_rounds": {"defualt": 2}}]`,
			`max_rounds: unknown key "defualt"`},
		{"max_rounds default", `[{"id": "a", "automations": ["check-done"], "max_rounds": {"default": -1}}]`,
			"max_rounds.default must be a whole number, 0 (unlimited) or more"},
		{"per_kind not an object", `[{"id": "a", "automations": ["check-done"], "max_rounds": {"per_kind": [2]}}]`,
			"max_rounds.per_kind must be an object"},
		{"per_kind negative", `[{"id": "a", "automations": ["check-done"], "max_rounds": {"per_kind": {"ci": -1}}}]`,
			"max_rounds.per_kind.ci must be a whole number, 0 (unlimited) or more"},
		{"per_kind duplicate after lower-casing", `[{"id": "a", "automations": ["check-done"], "max_rounds": {"per_kind": {"CI": 1, "ci": 2}}}]`,
			`max_rounds.per_kind: kind "ci" is set twice`},
		{"unknown key", `[{"id": "a", "automations": ["check-done"], "max_round": 2}]`,
			`pr_lanes[0] (a): unknown key "max_round"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Load(prLaneProject(t, tc.lanes))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// laneRule is an automation rule with trigger type triggerType.
func laneRule(id, triggerType string) config.AutomationConfig {
	return config.AutomationConfig{ID: id, Trigger: config.AutomationTriggerConfig{Type: triggerType}}
}

// TestValidatePRLanesAgainstNewAutomations (#389): the check a runtime save
// of the automations runs refuses a list that drops a rule a lane names.
func TestValidatePRLanesAgainstNewAutomations(t *testing.T) {
	lanes := []config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"check-done", "sweep"}}}
	keep := []config.AutomationConfig{laneRule("check-done", config.AutomationTriggerPRCheckCompleted),
		laneRule("sweep", config.AutomationTriggerCron), laneRule("unrelated", config.AutomationTriggerRunFailed)}
	assert.NoError(t, config.ValidatePRLanes(lanes, keep))
	err := config.ValidatePRLanes(lanes, []config.AutomationConfig{laneRule("check-done", config.AutomationTriggerPRCheckCompleted)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `automation "sweep" is not defined in automations`)
	assert.NoError(t, config.ValidatePRLanes(nil, nil), "no lanes, nothing to check")
}

// TestPRLaneRefusesRulesOfOtherTriggers (#389): a lane takes only the rules
// of the four PR events, cron and tracker_comment_added. Any other trigger
// fails the load, and the runtime check of an automations save, with an
// error that names the rule and its trigger; a rule outside every lane may
// have any trigger.
func TestPRLaneRefusesRulesOfOtherTriggers(t *testing.T) {
	assert.Equal(t, []string{"pr_check_completed", "pr_synchronized", "pr_review_submitted", "pr_mergeable_changed",
		"cron", "tracker_comment_added"}, config.PRLaneTriggerTypes)
	for _, trig := range config.PRLaneTriggerTypes {
		assert.True(t, config.IsPRLaneTrigger(trig), trig)
		assert.NoError(t, config.ValidatePRLanes([]config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"r"}}},
			[]config.AutomationConfig{laneRule("r", trig)}), trig)
	}
	for _, trig := range []string{config.AutomationTriggerRateLimited, config.AutomationTriggerInputRequired,
		config.AutomationTriggerRunFailed, config.AutomationTriggerPROpened, config.AutomationTriggerPRMerged,
		config.AutomationTriggerIssueEnteredState, config.AutomationTriggerIssueMovedBacklog,
		config.AutomationTriggerBlockersResolved, ""} {
		assert.False(t, config.IsPRLaneTrigger(trig), trig)
		err := config.ValidatePRLanes([]config.PRLaneConfig{{ID: "pr-fix", Automations: []string{"check-done", "fallback"}}},
			[]config.AutomationConfig{laneRule("check-done", config.AutomationTriggerPRCheckCompleted), laneRule("fallback", trig),
				laneRule("outside", trig)})
		require.Error(t, err, trig)
		assert.Contains(t, err.Error(), `pr_lanes[0] (pr-fix): automation "fallback" has trigger "`+trig+`", which a lane does not take`, trig)
	}

	// Through a settings file: the load fails, naming the rule and trigger.
	wf := layeredProject(t, "", "", `{
  "automations": [
    {"id": "check-done", "profile": "fixer", "trigger": {"type": "pr_check_completed"}},
    {"id": "switch", "profile": "fixer", "trigger": {"type": "run_failed"}},
  ],
  "pr_lanes": [{"id": "pr-fix", "automations": ["check-done", "switch"]}],
}`)
	_, err := config.Load(wf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `automation "switch" has trigger "run_failed", which a lane does not take`)
}
