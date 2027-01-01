package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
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

	r.send(planAnsweredNotification("alpha", "ENG-1", "answered in Slack"))
	_, updates, _, _ := r.slack.snapshot()
	assert.Len(t, updates, 1, "a post its own box answered is not marked again")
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

func planAnsweredNotification(project, identifier, words string) hub.Notification {
	n := planNotification(project, identifier)
	n.Kind, n.Title = hub.KindPlanAnswered, identifier+" plan "+words
	return n
}

// updatedText is the text of the chat.update calls so far, by message ts.
func updatedText(r *rig) map[string]string {
	_, updates, _, _ := r.slack.snapshot()
	out := map[string]string{}
	for _, u := range updates {
		out[u.TS] = u.Text
	}
	return out
}

// TestPlanPostMarkedWhenAnsweredElsewhere (#409 follow-up): a
// plan_answered notification posts nothing; it marks each remembered post
// of the plan whose revision the plan no longer asks with what happened,
// and leaves a later revision's post open. A member that does not answer
// is an error the hub retries.
func TestPlanPostMarkedWhenAnsweredElsewhere(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })
	r.send(planNotification("alpha", "ENG-1"))
	first := r.lastPost()
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(4) }) // answered on the dashboard; revision 4 asks again
	r.send(planNotification("alpha", "ENG-1"))
	second := r.lastPost()
	posts, _, _, _ := r.slack.snapshot()

	r.send(planAnsweredNotification("alpha", "ENG-1", "answered on the dashboard"))
	after, _, _, _ := r.slack.snapshot()
	assert.Len(t, after, len(posts), "nothing new is posted")
	got := updatedText(r)
	require.Contains(t, got, first.TS)
	assert.Contains(t, got[first.TS], "ENG-1 plan answered on the dashboard (alpha). These questions no longer take answers.")
	assert.NotContains(t, got, second.TS, "revision 4's questions are still open")

	r.send(planAnsweredNotification("alpha", "ENG-1", "answered on the dashboard"))
	_, updates, _, _ := r.slack.snapshot()
	assert.Len(t, updates, 1, "a marked post is forgotten")

	alpha.down.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.Error(t, r.ch.Send(ctx, planAnsweredNotification("alpha", "ENG-1", "approved")), "retried when the plan cannot be read")
	alpha.down.Store(false)
	alpha.set(func() { delete(alpha.plans, "ENG-1") }) // discarded
	r.send(planAnsweredNotification("alpha", "ENG-1", "discarded"))
	assert.Contains(t, updatedText(r)[second.TS], "ENG-1 plan discarded")
}

// TestPlanThreadMessageAnswersThePlan (drafts: personal): the first
// message an allowed person writes in a plan post's thread answers the
// plan as the box would (plan/continue, revision, via slack), the post
// says who answered, and a later message, a stranger or a thread that also
// holds a waiting question sends nothing.
func TestPlanThreadMessageAnswersThePlan(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })
	r.send(planNotification("alpha", "ENG-1"))
	post := r.lastPost()

	r.event("e0", threadEvent("C0ALPHA", "U0STRANGER", post.TS, "Q1: A"))
	require.Eventually(t, func() bool {
		return strings.Contains(r.logs.String(), "action=plan_thread_reply outcome=not_allowed")
	}, 5*time.Second, 10*time.Millisecond, "a stranger's message is refused")
	assert.Empty(t, alpha.writes())
	r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", post.TS, "Q1: B; keep it small"))
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/plan/continue", writes[0].Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, map[string]any{"answers": map[string]any{"q1": "five tries"}, "message": "keep it small",
		"revision": float64(3), "via": "slack"}, body)
	require.Eventually(t, func() bool {
		return strings.Contains(updatedText(r)[post.TS], "Answered by <@U0ALLOWED> in Slack")
	}, 5*time.Second, 10*time.Millisecond)

	r.event("e2", threadEvent("C0ALPHA", "U0SECOND", post.TS, "Q1: A"))
	r.waitAcks(3)
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, alpha.writes(), 1, "a later message and a stranger send nothing")
}

// TestPlanThreadMessageRefusedBesideAWaitingQuestion (thread_per_issue,
// drafts: personal): a thread that holds both a waiting question and a
// plan's questions takes no message as an answer; the person is told to
// use the reply box.
func TestPlanThreadMessageRefusedBesideAWaitingQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slack_threads.json")
	r, _, _ := newPersonalRig(t, func(c *Config) { c.ThreadPerIssue, c.ThreadsPath = true, path }, "alpha")
	alpha := r.members.project("alpha")
	question := askQuestion(t, r, "ENG-1", "Which database?")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })
	r.send(planNotification("alpha", "ENG-1"))
	require.Equal(t, question.TS, r.lastPost().ThreadTS, "the plan's questions are in the issue's thread")

	r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Q1: B"))
	require.Eventually(t, func() bool { return len(r.slack.ephemeralsSnapshot()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, msgAmbiguous, r.slack.ephemeralsSnapshot()[0].Text)
	assert.Empty(t, alpha.writes())
}

// TestPlanThreadMessageAnswersTheNewestQuestions (thread_per_issue,
// drafts: personal): each revision's questions are posted in the issue's
// thread, and the newer post replaces the older one there, so a thread
// message answers the questions the plan asks now.
func TestPlanThreadMessageAnswersTheNewestQuestions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slack_threads.json")
	r, _, _ := newPersonalRig(t, func(c *Config) { c.ThreadPerIssue, c.ThreadsPath = true, path }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(3) })
	r.send(planNotification("alpha", "ENG-1"))
	parent := r.lastPost()
	alpha.set(func() { alpha.plans["ENG-1"] = testPlan(4) })
	r.send(planNotification("alpha", "ENG-1"))
	require.Equal(t, parent.TS, r.lastPost().ThreadTS)

	r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "Q2: the slow lane"))
	writes := r.waitWrites(alpha, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, float64(4), body["revision"])
	assert.Empty(t, r.slack.ephemeralsSnapshot(), "not refused as ambiguous")
}
