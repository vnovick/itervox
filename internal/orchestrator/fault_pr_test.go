package orchestrator

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// drainFeed applies every EventFeedRecorded waiting on o.events and returns
// the feed events of kind.
func drainFeed(t *testing.T, o *Orchestrator, state *State, kind string) []FeedEvent {
	t.Helper()
	for {
		select {
		case e := <-o.events:
			if e.Type == EventFeedRecorded {
				*state = o.handleEvent(t.Context(), *state, e)
			}
		default:
			return feedOf(*state, kind)
		}
	}
}

// TestPRCheckThatFailsOnTheBaseStartsNoRun (#390, acceptance 4): a failing
// pr_check_completed whose check also fails on the base branch's head, or
// that ended for an infrastructure reason, starts no run and the feed says
// why; a check that fails only on the PR starts its run as before, and a
// rule with filter.run_on_base_failure runs anyway and sees
// trigger.base_also_failing.
func TestPRCheckThatFailsOnTheBaseStartsNoRun(t *testing.T) {
	baseRed := func(sha string) PREvent {
		ev := checkEvent(sha, "ci", "failure", time.Now())
		ev.BaseAlsoFailing, ev.BaseSHA = true, "base1"
		return ev
	}
	for _, tc := range []struct {
		name     string
		ev       PREvent
		runs     int
		reason   string
		baseVar  bool
		optedOut bool
	}{
		{"fails on the base too", baseRed("aaa"), 0, PRCheckSkipBaseAlsoFailing, false, false},
		{"cancelled", checkEvent("aaa", "ci", "cancelled", time.Now()), 0, PRCheckSkipCIInfra, false, false},
		{"startup_failure", checkEvent("aaa", "ci", "startup_failure", time.Now()), 0, PRCheckSkipCIInfra, false, false},
		{"stale", checkEvent("aaa", "ci", "stale", time.Now()), 0, PRCheckSkipCIInfra, false, false},
		// Negative: the PR's own failure is judged as today.
		{"fails on the PR only", checkEvent("aaa", "ci", "failure", time.Now()), 1, "", false, false},
		{"timed out on the PR only", checkEvent("aaa", "ci", "timed_out", time.Now()), 1, "", false, false},
		{"a rule that runs anyway", baseRed("aaa"), 1, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := PREventAutomation{ID: "fix-ci", TriggerType: config.AutomationTriggerPRCheckCompleted, ProfileName: "fixer",
				RunOnBaseFailure: tc.optedOut}
			o, state, issue := prEventsHarness(t, rule)
			managePR(&state, issue, time.Now().Add(-time.Hour), "aaa")
			require.Equal(t, tc.runs, deliverPREvent(t, o, &state, issue, tc.ev))
			skipped := drainFeed(t, o, &state, FeedPRCheckSkipped)
			if tc.reason == "" {
				assert.Empty(t, skipped)
				triggers := queuedTriggers(state)
				require.Len(t, triggers, 1)
				vars := automationTriggerBindings(&AutomationDispatch{Trigger: triggers[0]})["trigger"].(map[string]any)
				assert.Equal(t, tc.baseVar, vars["base_also_failing"])
				return
			}
			assert.Empty(t, queuedTriggers(state), "no run")
			require.Len(t, skipped, 1, "the feed says why")
			assert.Equal(t, tc.reason, skipped[0].Payload.Kind)
			assert.Equal(t, "ci", skipped[0].Payload.Reason)
			assert.Equal(t, testPRURL, skipped[0].Payload.PRURL)
			assert.Equal(t, "exogenous", skipped[0].Payload.FaultClass)
			// Nothing was claimed: the PR's next event is judged again.
			require.Equal(t, 1, deliverPREvent(t, o, &state, issue, checkEvent("bbb", "ci", "failure", time.Now())))
		})
	}
}
