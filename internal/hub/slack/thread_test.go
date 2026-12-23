package slack

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var eventSeq atomic.Int64

// threadEvent is a message event in thread threadTS of channel.
func threadEvent(channel, user, threadTS, text string) map[string]any {
	return map[string]any{"type": "message", "channel": channel, "user": user, "text": text,
		"ts": fmt.Sprintf("1700000500.%06d", eventSeq.Add(1)), "thread_ts": threadTS, "channel_type": "channel"}
}

// event sends a message event over Socket Mode.
func (r *rig) event(envelopeID string, ev map[string]any) {
	r.t.Helper()
	r.slack.push("events_api", envelopeID, map[string]any{"type": "event_callback", "team_id": "T0TEAM", "event": ev})
}

// waitAcks waits until n envelopes were acknowledged.
func (r *rig) waitAcks(n int) {
	r.t.Helper()
	require.Eventually(r.t, func() bool { _, _, _, acks := r.slack.snapshot(); return len(acks) >= n },
		5*time.Second, 10*time.Millisecond, "expected %d acks", n)
}

// askQuestion posts identifier's question in alpha and returns its message.
func askQuestion(t *testing.T, r *rig, identifier, question string) postedMsg {
	t.Helper()
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending[identifier] = question })
	r.send(inputNotification("alpha", identifier))
	return r.lastPost()
}

// TestSlackThreadMessageAnswersOnce (drafts: personal): the first message
// an allowed person writes in a waiting question's thread is the answer,
// sent as their provide-input (via "slack", never fromAgent) in plain
// text; the question's message then says who answered, and a second
// message answers nothing. No message text is logged.
func TestSlackThreadMessageAnswersOnce(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	question := askQuestion(t, r, "ENG-1", "Which database?")

	r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres &amp; <https://docs.example.com/db|the doc>"))
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/provide-input", writes[0].Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, map[string]any{"message": "Postgres & the doc (https://docs.example.com/db)", "via": "slack"}, body)

	require.Eventually(t, func() bool { _, ups, _, _ := r.slack.snapshot(); return len(ups) == 1 }, 5*time.Second, 10*time.Millisecond)
	_, ups, _, _ := r.slack.snapshot()
	assert.Equal(t, question.TS, ups[0].TS)
	assert.Contains(t, ups[0].Text, "ENG-1 (alpha): Answered by <@U0ALLOWED> in Slack")

	r.event("e2", threadEvent("C0ALPHA", "U0SECOND", question.TS, "MySQL"))
	r.event("e3", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "No, MySQL"))
	r.waitAcks(3)
	time.Sleep(150 * time.Millisecond)
	assert.Len(t, alpha.writes(), 1, "the first message wins")
	assert.Empty(t, r.slack.ephemeralsSnapshot(), "later messages are just messages")

	// The same run asks again: its new question's thread answers once more.
	next := askQuestion(t, r, "ENG-1", "Which version?")
	r.event("e4", threadEvent("C0ALPHA", "U0SECOND", next.TS, "16"))
	writes = r.waitWrites(alpha, 2)
	assert.JSONEq(t, `{"message":"16","via":"slack"}`, writes[1].Body)

	logs := r.logs.String()
	assert.Contains(t, logs, "slack_user=U0ALLOWED project=alpha issue=ENG-1 action=thread_reply outcome=ok")
	for _, s := range []string{"Postgres", "MySQL", "Which database", "Which version"} {
		assert.NotContains(t, logs, s)
	}
}

// TestSlackThreadMessagesAtOnceAnswerOnce: two allowed people's messages
// arriving together still answer once.
func TestSlackThreadMessagesAtOnceAnswerOnce(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-2"] = "Which port?" })
	r.send(inputNotification("alpha", "ENG-2"))
	question := r.lastPost()
	key, ref, n := r.ch.requestByThread("C0ALPHA", question.TS)
	require.Equal(t, 1, n)
	done := make(chan struct{}, 2)
	for _, u := range []string{"U0ALLOWED", "U0SECOND"} {
		go func() {
			defer func() { done <- struct{}{} }()
			r.ch.answerFromThread(t.Context(), eventMessage{Channel: "C0ALPHA", User: u, Text: "8080 from " + u, TS: "1800000000.000001", ThreadTS: question.TS}, key, ref)
		}()
	}
	<-done
	<-done
	assert.Len(t, alpha.writes(), 1)
}

// TestSlackThreadMessageIgnoresWhatIsNotAnAnswer: the bot's own and other
// apps' messages, the question itself, other threads and channels, edits,
// deletions, joins, messages with files only and people outside the
// allow-list answer nothing and use nothing up; then a real answer does.
// With drafts: thread, thread messages are not read at all.
func TestSlackThreadMessageIgnoresWhatIsNotAnAnswer(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	question := askQuestion(t, r, "ENG-1", "Which database?")

	bot := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres")
	bot["bot_id"] = "B0BOT"
	top := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres")
	delete(top, "thread_ts")
	parent := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres")
	parent["ts"] = question.TS
	edit := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres")
	edit["subtype"] = "message_changed"
	edit["message"] = map[string]any{"text": "Postgres", "user": "U0ALLOWED", "thread_ts": question.TS}
	deletion := threadEvent("C0ALPHA", "", question.TS, "")
	deletion["subtype"] = "message_deleted"
	files := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "  ")
	files["subtype"] = "file_share"
	join := threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "<@U0ALLOWED> has joined the channel")
	join["subtype"] = "channel_join"
	for i, ev := range []map[string]any{
		bot, top, parent, edit, deletion, files, join,
		threadEvent("C0ALPHA", "U0ALLOWED", "1700000000.999999", "Postgres"), // another thread
		threadEvent("C0OTHER", "U0ALLOWED", question.TS, "Postgres"),         // another channel
		threadEvent("C0ALPHA", "U0OUTSIDER", question.TS, "Postgres"),        // not allowed
	} {
		r.event(fmt.Sprintf("n%d", i), ev)
	}
	r.waitAcks(10)
	time.Sleep(150 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "nothing answered")
	assert.Empty(t, r.slack.ephemeralsSnapshot())
	assert.Contains(t, r.logs.String(), "slack_user=U0OUTSIDER project=alpha issue=ENG-1 action=thread_reply outcome=not_allowed")

	r.event("ok", threadEvent("C0ALPHA", "U0SECOND", question.TS, "Postgres"))
	writes := r.waitWrites(alpha, 1)
	assert.JSONEq(t, `{"message":"Postgres","via":"slack"}`, writes[0].Body)

	// drafts: thread never reads thread messages.
	tr := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	ta := tr.members.project("alpha")
	tq := askQuestion(t, tr, "ENG-1", "Which database?")
	tr.event("t1", threadEvent("C0ALPHA", "U0ALLOWED", tq.TS, "Postgres"))
	tr.waitAcks(1)
	time.Sleep(150 * time.Millisecond)
	assert.Empty(t, ta.writes())
}

// TestSlackThreadMessageNeverAnswersAnApprovalOrAnAnsweredQuestion: a
// thread message answers only the question its thread was posted for,
// while it is pending: never a guardrail approval (its thread, or the same
// run waiting on one now), never a question answered elsewhere, and never
// the run's next question. The person is told once.
func TestSlackThreadMessageNeverAnswersAnApprovalOrAnAnsweredQuestion(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")

	alpha.set(func() { alpha.pending["ENG-2"], alpha.approve["ENG-2"] = "Agent wants to run: `vercel --prod`", true })
	r.send(approvalNotification("alpha", "ENG-2"))
	approval := r.lastPost()
	r.event("a1", threadEvent("C0ALPHA", "U0ALLOWED", approval.TS, "approve"))

	answered := askQuestion(t, r, "ENG-3", "Which colour?")
	nowApproval := askQuestion(t, r, "ENG-4", "Which region?")
	nextQuestion := askQuestion(t, r, "ENG-5", "Which port?")
	alpha.set(func() {
		delete(alpha.pending, "ENG-3") // answered in the dashboard
		alpha.pending["ENG-4"], alpha.approve["ENG-4"] = "Agent wants to run: `deploy`", true
		alpha.pending["ENG-5"] = "Which host?" // the same run asked again
	})
	r.event("a2", threadEvent("C0ALPHA", "U0ALLOWED", answered.TS, "Blue"))
	r.event("a3", threadEvent("C0ALPHA", "U0ALLOWED", nowApproval.TS, "approve"))
	r.event("a4", threadEvent("C0ALPHA", "U0ALLOWED", nextQuestion.TS, "db.internal"))
	r.waitAcks(4)
	var eph []ephemeralMsg
	require.Eventually(t, func() bool { eph = r.slack.ephemeralsSnapshot(); return len(eph) == 3 }, 5*time.Second, 10*time.Millisecond)
	for _, e := range eph {
		assert.Equal(t, msgHandled, e.Text)
		assert.Equal(t, "U0ALLOWED", e.User)
	}
	r.event("a5", threadEvent("C0ALPHA", "U0ALLOWED", answered.TS, "Blue, really"))
	r.waitAcks(5)
	time.Sleep(150 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "nothing was answered")
	assert.Len(t, r.slack.ephemeralsSnapshot(), 3, "told once")
}

// TestSlackThreadAnswerRetriesWhenTheProjectIsDown: when the project
// cannot be asked, the person is told and the answer is not used up: the
// next message answers.
func TestSlackThreadAnswerRetriesWhenTheProjectIsDown(t *testing.T) {
	r, _, _ := newPersonalRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	question := askQuestion(t, r, "ENG-1", "Which database?")
	alpha.down.Store(true)
	r.event("d1", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres"))
	require.Eventually(t, func() bool { return len(r.slack.ephemeralsSnapshot()) == 1 }, 5*time.Second, 10*time.Millisecond)
	e := r.slack.ephemeralsSnapshot()[0]
	assert.Equal(t, ephemeralMsg{Channel: "C0ALPHA", User: "U0ALLOWED", ThreadTS: question.TS, Text: refusedText(0)}, e)
	alpha.down.Store(false)
	r.event("d2", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, "Postgres"))
	writes := r.waitWrites(alpha, 1)
	assert.JSONEq(t, `{"message":"Postgres","via":"slack"}`, writes[0].Body)
}

// TestPlainFromSlack: Slack's markup in a message becomes what it shows.
func TestPlainFromSlack(t *testing.T) {
	for in, want := range map[string]string{
		"Postgres, as on ENG-9":                                      "Postgres, as on ENG-9",
		"ask <@U0BOSS> or <@U0ANN|ann> in <#C0OPS|ops>":              "ask @U0BOSS or @ann in #ops",
		"<!here> and <!channel>; <!subteam^S01|@db-team>":            "@here and @channel; @db-team",
		"<!date^1392734382^{date}|Feb 18, 2014>":                     "Feb 18, 2014",
		"see <https://docs.example.com/x|the doc>":                   "see the doc (https://docs.example.com/x)",
		"see <https://docs.example.com/x> or <http://ex.dev|ex.dev>": "see https://docs.example.com/x or ex.dev",
		"mail <mailto:ops@example.com|ops@example.com>":              "mail ops@example.com",
		"a &lt;b&gt; &amp;&amp; c &amp;lt;":                          "a <b> && c &lt;",
	} {
		assert.Equal(t, want, plainFromSlack(in), in)
	}
	assert.Equal(t, "x", strings.TrimSpace(plainFromSlack(" x ")))
}
