package slack

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/hub"
)

func planNotification(project, identifier string) hub.Notification {
	return hub.Notification{Channel: hub.ChannelSlack, Kind: hub.KindPlanQuestions, Urgent: true, Project: project,
		Identifier: identifier, Title: identifier + " plan needs answers", Body: project,
		URL: "/hub/p/" + project + "/?issue=" + identifier, TS: time.Now()}
}

// testPlan is a draft at revision that asks two questions, as the member's
// GET .../plan answers it (JSON numbers decode as float64).
func testPlan(revision int) map[string]any {
	return map[string]any{
		"identifier": "ENG-1", "revision": float64(revision), "status": "draft", "summary": "Do it.",
		"questions": []any{
			map[string]any{"id": "q1", "text": "Fail after how many tries?", "options": []any{"three tries", "five tries"}, "recommended": float64(0)},
			map[string]any{"id": "q2", "text": "Which queue?"},
		},
	}
}

// postText joins the text of a posted message's sections.
func postText(m postedMsg) string {
	var b strings.Builder
	for _, bl := range m.Blocks {
		if txt, ok := bl["text"].(map[string]any); ok {
			s, _ := txt["text"].(string)
			b.WriteString(s + "\n")
		}
	}
	return b.String()
}

func hasControl(m postedMsg, actionID string) bool {
	for _, b := range m.Blocks {
		if el, _ := b["element"].(map[string]any); el["action_id"] == actionID {
			return true
		}
	}
	return false
}

// TestPlanQuestionsPostWithASignedReplyBox (#409): a plan_questions post
// shows the plan's questions, numbered with lettered options and the
// planner's pick marked, and a reply box signed for the plan's revision;
// no box when nobody may answer, and a plain alert when the plan no
// longer asks.
func TestPlanQuestionsPostWithASignedReplyBox(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })

	r.send(planNotification("alpha", "ENG-1"))
	m := r.lastPost()
	text := postText(m)
	for _, want := range []string{"ENG-1 plan needs answers", "*Q1.* Fail after how many tries?", "- A. three tries (recommended)",
		"- B. five tries", "*Q2.* Which queue?", "Approving the plan stays on its Plan tab"} {
		assert.Contains(t, text, want)
	}
	a, err := r.ch.verify(control(t, m, actionPlanReply))
	require.NoError(t, err)
	assert.Equal(t, action{Kind: kindPlan, Project: "alpha", MemberKey: alpha.ref.Key(), Identifier: "ENG-1", RunID: "3", Expires: a.Expires}, a)
	assert.False(t, hasControl(m, actionReply), "not a question's reply box")

	alpha.set(func() { alpha.plans["ENG-1"]["status"] = "drafting" })
	r.send(planNotification("alpha", "ENG-1"))
	m = r.lastPost()
	assert.NotContains(t, postText(m), "Q1.", "a plan answered meanwhile is a plain alert")
	assert.False(t, hasControl(m, actionPlanReply))

	quiet := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS"; c.AllowedUsers = nil }, "alpha")
	qa := quiet.members.project("alpha")
	qa.set(func() { qa.plans["ENG-1"] = testPlan(3) })
	quiet.send(planNotification("alpha", "ENG-1"))
	m = quiet.lastPost()
	assert.Contains(t, postText(m), "*Q1.*", "the questions are shown")
	assert.False(t, hasControl(m, actionPlanReply), "nobody may answer: no box")
}

// TestPlanReplyContinuesThePlan: a reply continues the plan through the
// member's plan/continue with the parsed answers, the message, the
// revision it answers and via slack, marks the post answered, and is taken
// once.
func TestPlanReplyContinuesThePlan(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })
	r.send(planNotification("alpha", "ENG-1"))
	m := r.lastPost()
	box := control(t, m, actionPlanReply)

	r.click("e1", "U0ALLOWED", actionPlanReply, box, "Q1: B; Q2: other — the slow lane; keep it small", m)
	writes := r.waitWrites(alpha, 1)
	require.Len(t, writes, 1)
	assert.Equal(t, http.MethodPost, writes[0].Method)
	assert.Equal(t, "/api/v1/issues/ENG-1/plan/continue", writes[0].Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, map[string]any{
		"answers":  map[string]any{"q1": "five tries", "q2": "the slow lane"},
		"message":  "keep it small",
		"revision": float64(3),
		"via":      "slack",
	}, body)
	require.Eventually(t, func() bool {
		_, updates, _, _ := r.slack.snapshot()
		return len(updates) == 1 && strings.Contains(updates[0].Text, "Answered by <@U0ALLOWED> in Slack")
	}, 5*time.Second, 10*time.Millisecond, "the post is marked answered")

	r.click("e2", "U0ALLOWED", actionPlanReply, box, "Q1: A", m)
	responses := r.waitResponses(1)
	assert.Contains(t, responses[0], "This plan has moved on")
	assert.Len(t, alpha.writes(), 1, "a second answer to the same box sends nothing")
}

// TestPlanReplyRefusals: a person not allowed, a value signed for another
// kind, a plan that moved on, a member that refuses or does not answer:
// nothing is continued, and a reply the member did not take can be sent
// again.
func TestPlanReplyRefusals(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3); alpha.pending["ENG-2"] = "Which colour?" })
	r.send(planNotification("alpha", "ENG-1"))
	m := r.lastPost()
	box := control(t, m, actionPlanReply)

	r.click("e1", "U0STRANGER", actionPlanReply, box, "Q1: A", m)
	r.waitResponses(1)
	r.send(inputNotification("alpha", "ENG-2"))
	q := r.lastPost()
	r.click("e2", "U0ALLOWED", actionPlanReply, control(t, q, actionReply), "Q1: A", q)
	r.waitResponses(2)
	assert.Empty(t, alpha.writes(), "neither a stranger nor a question's box continues a plan")

	alpha.down.Store(true)
	r.click("e3", "U0ALLOWED", actionPlanReply, box, "Q1: A", m)
	r.waitResponses(3)
	alpha.down.Store(false)
	alpha.planStatus.Store(http.StatusBadRequest)
	r.click("e4", "U0ALLOWED", actionPlanReply, box, "Q1: A", m)
	r.waitWrites(alpha, 1)
	r.waitResponses(4)
	alpha.planStatus.Store(0)
	r.click("e5", "U0ALLOWED", actionPlanReply, box, "Q1: A", m)
	r.waitWrites(alpha, 2) // released after each failure: the same box works now

	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) }) // even were revision 3 asked again…
	r.click("e6", "U0ALLOWED", actionPlanReply, box, "Q1: A", m)
	responses := r.waitResponses(5)
	assert.Contains(t, responses[4], "This plan has moved on", "…but this box was spent")

	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(5) })
	r.send(planNotification("alpha", "ENG-1"))
	m2 := r.lastPost()
	box2 := control(t, m2, actionPlanReply)
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(6) })
	r.click("e7", "U0ALLOWED", actionPlanReply, box2, "Q1: A", m2)
	responses = r.waitResponses(6)
	assert.Contains(t, responses[5], "This plan has moved on", "a box for revision 5 never answers revision 6")
	assert.Len(t, alpha.writes(), 2)
	for _, c := range alpha.writes() {
		assert.NotContains(t, c.Path, "approve")
		assert.NotContains(t, c.Path, "split")
	}
}
