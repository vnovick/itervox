package main

import (
	"strings"
	"testing"
	"time"

	"github.com/vnovick/itervox/internal/server"
)

// #390: `itervox watch` names a failure from outside the run, a systemic
// fault and a PR check that started no run, and leaves a plain failure as
// it was.
func TestWatchPrintsFaultEvents(t *testing.T) {
	w := &watcher{}
	for _, tc := range []struct {
		ev   server.FeedEvent
		want string
		not  string
	}{
		{server.FeedEvent{Kind: "run_failed", Identifier: "ENG-1",
			Payload: server.FeedPayload{Outcome: "failed", FaultClass: "exogenous", FaultCause: "provider"}},
			"failed: failed (outside the run: provider)", ""},
		{server.FeedEvent{Kind: "run_failed", Identifier: "ENG-1",
			Payload: server.FeedPayload{Outcome: "failed", FaultClass: "unknown"}},
			"failed: failed", "outside the run"},
		{server.FeedEvent{Kind: "systemic_fault", Payload: server.FeedPayload{FaultCause: "tracker", Count: 3, Backend: "claude", Until: time.Now()}},
			"SYSTEMIC FAULT: tracker (3 issues); new dispatches for it are held", "claude"},
		{server.FeedEvent{Kind: "systemic_fault", Payload: server.FeedPayload{FaultCause: "network", Count: 3}},
			"SYSTEMIC FAULT: network (3 issues); no dispatch held", ""},
		{server.FeedEvent{Kind: "systemic_fault_cleared", Payload: server.FeedPayload{FaultCause: "network"}},
			"systemic fault cleared: network", ""},
		{server.FeedEvent{Kind: "pr_check_skipped", Identifier: "ENG-1",
			Payload: server.FeedPayload{Kind: "base_also_failing", Reason: "ci", Outcome: "failure"}},
			"check ci failure starts no run: it also fails on the base branch", ""},
		{server.FeedEvent{Kind: "pr_check_skipped", Identifier: "ENG-1",
			Payload: server.FeedPayload{Kind: "ci_infra", Reason: "ci", Outcome: "cancelled"}},
			"check ci cancelled starts no run: it ended for an infrastructure reason", ""},
	} {
		line, _ := w.eventText(tc.ev)
		if !strings.Contains(line, tc.want) {
			t.Errorf("%s: line = %q, want %q", tc.ev.Kind, line, tc.want)
		}
		if tc.not != "" && strings.Contains(line, tc.not) {
			t.Errorf("%s: line = %q, must not contain %q", tc.ev.Kind, line, tc.not)
		}
	}
}
