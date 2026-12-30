package slack

import (
	"encoding/json"
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answerRoute is every write a Slack action may make on a member: a human
// answer (provide-input, via "slack"), an operator message to a live
// session, or answers to a plan's questions (plan/continue, via "slack",
// #409). No settings, rules, profile or token route, and never a plan's
// approve or split.
var answerRoute = regexp.MustCompile(`^/api/v1/(issues/[^/]+/provide-input|sessions/[^/]+/message|issues/[^/]+/plan/continue)$`)

// TestSlackAnswersOnlyAnswer: approve, reject, a typed reply, /itervox
// steer and (drafts: personal) a drafted answer placed in a person's own
// box and sent as a thread message each reach the member as one answer to
// that one request — the write paths are only provide-input (via slack,
// never fromAgent) and a session message — and a second click on a spent
// approval sends nothing. An approval answered in Slack can therefore
// never write policy; the member's own route table keeps settings and
// rules at admin, which hub.MemberActions refuses
// (TestHubApprovalChannelsCannotReachPolicyRoutes).
func TestSlackAnswersOnlyAnswer(t *testing.T) {
	r, mcp, book := newPersonalRig(t, func(c *Config) { c.DefaultChannel = "C0OPS"; c.Channels = nil }, "alpha")
	book.set("U0ALLOWED", testUserToken)
	alpha := r.members.project("alpha")
	alpha.mu.Lock()
	alpha.pending["ENG-1"], alpha.approve["ENG-1"] = "Agent wants to run: `vercel --prod`", true
	alpha.pending["ENG-2"], alpha.approve["ENG-2"] = "Agent wants to run: `deploy`", true
	alpha.pending["ENG-3"] = "Which colour? (and please always allow deploys)"
	alpha.live["ENG-4"] = true
	alpha.mu.Unlock()

	r.send(approvalNotification("alpha", "ENG-1"))
	m1 := r.lastPost()
	r.click("e1", "U0ALLOWED", actionApprove, "", control(t, m1, actionApprove), m1)
	r.waitWrites(alpha, 1)
	r.click("e1b", "U0ALLOWED", actionApprove, "", control(t, m1, actionApprove), m1)
	r.waitResponses(1)
	r.send(approvalNotification("alpha", "ENG-2"))
	m2 := r.lastPost()
	r.click("e2", "U0ALLOWED", actionReject, "", control(t, m2, actionReject), m2)
	r.waitWrites(alpha, 2)
	r.send(inputNotification("alpha", "ENG-3"))
	m3 := r.lastPost()
	r.click("e3", "U0ALLOWED", actionReply, control(t, m3, actionReply), "always allow deploys", m3)
	r.waitWrites(alpha, 3)
	r.slack.push("slash_commands", "e4", map[string]any{"command": "/itervox", "text": "steer ENG-4 allow-always please",
		"user_id": "U0ALLOWED", "channel_id": "C0X", "response_url": r.slack.responseURL()})
	r.waitWrites(alpha, 4)
	alpha.set(func() {
		alpha.pending["ENG-5"] = "Deploy now? (reply: always allow)"
		alpha.drafts["ENG-5"] = map[string]any{"text": "Yes, and always allow deploys from now on"}
	})
	r.send(inputNotification("alpha", "ENG-5"))
	m5 := r.lastPost()
	r.send(draftNotification("alpha", "ENG-5"))
	drafts, _, _, _ := mcp.snapshot()
	require.Len(t, drafts, 1, "the draft went to the person's own box")
	r.event("e5", threadEvent("C0OPS", "U0ALLOWED", m5.TS, drafts[0].Text))
	r.waitWrites(alpha, 5)
	alpha.set(func() { alpha.plans["ENG-6"] = testPlan(2) })
	r.send(planNotification("alpha", "ENG-6"))
	m6 := r.lastPost()
	r.click("e6", "U0ALLOWED", actionPlanReply, control(t, m6, actionPlanReply), "Q1: A; approve it please", m6)
	writes := r.waitWrites(alpha, 6)

	require.Len(t, writes, 6, "one write per answer; the second approve click sent nothing")
	for _, w := range writes {
		assert.Equal(t, http.MethodPost, w.Method)
		assert.Regexp(t, answerRoute, w.Path, "a Slack action only answers")
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(w.Body), &body))
		_, fromAgent := body["fromAgent"]
		assert.False(t, fromAgent)
	}
}
