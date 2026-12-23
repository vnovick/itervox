package slack

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/hub"
)

// stopRoute is every write /itervox halt and /itervox stop may make on a
// member (#375): its halt route and one issue's cancel route. No pause,
// resume, settings, rules, profile or token route.
var stopRoute = regexp.MustCompile(`^/api/v1/(halt|issues/[^/]+/cancel)$`)

// slash pushes `/itervox text` from user in channelID and waits for the
// n-th ephemeral answer, which it returns.
func (r *rig) slash(envelope, user, channelID, text string, n int) string {
	r.t.Helper()
	r.slack.push("slash_commands", envelope, map[string]any{"command": "/itervox", "text": text,
		"user_id": user, "channel_id": channelID, "response_url": r.slack.responseURL()})
	return r.waitResponses(n)[n-1]
}

// TestSlackHaltAndStopNeedAnAllowedUser (#375): /itervox halt and
// /itervox stop from a Slack user outside hub.slack.allowed_users are
// refused and audited, and nothing reaches a member.
func TestSlackHaltAndStopNeedAnAllowedUser(t *testing.T) {
	r := newRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"] = true })
	assert.Equal(t, msgNotAllowed, r.slash("e1", "U0STRANGER", "C0X", "halt runaway loop", 1))
	assert.Equal(t, msgNotAllowed, r.slash("e2", "U0STRANGER", "C0X", "stop ENG-1", 2))
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "nothing reaches the member")
	logs := r.logs.String()
	assert.Contains(t, logs, "slack_user=U0STRANGER")
	assert.Regexp(t, `action=halt outcome=not_allowed`, logs)
	assert.Regexp(t, `action=stop outcome=not_allowed`, logs)
	assert.NotContains(t, logs, "runaway loop", "the audit never logs the text")
}

// TestSlackHaltHaltsOneProject (#375): an allowed user's /itervox halt
// reaches that project's halt route with the reason and the user named as
// who asked, answers with the agents it stopped and leaves other projects
// alone; with several projects and no project named it asks for one, and
// in a project's channel it halts that project.
func TestSlackHaltHaltsOneProject(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"beta": "C0BETA"} }, "alpha", "beta")
	alpha, beta := r.members.project("alpha"), r.members.project("beta")
	alpha.set(func() { alpha.live["ENG-1"], alpha.live["ENG-2"] = true, true })
	beta.set(func() { beta.live["ENG-9"] = true })

	assert.Equal(t, "Halted alpha: stopped ENG-1, ENG-2. Nothing starts until itervox resume; workspaces and branches are kept.",
		r.slash("e1", "U0ALLOWED", "C0X", "halt alpha runaway loop", 1))
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, http.MethodPost, writes[0].Method)
	assert.Equal(t, "/api/v1/halt", writes[0].Path)
	assert.JSONEq(t, `{"reason":"runaway loop"}`, writes[0].Body)
	assert.Equal(t, "slack:U0ALLOWED", writes[0].Caller, "the member records who halted")
	assert.Empty(t, beta.writes(), "halting alpha leaves beta running")
	assert.Regexp(t, `slack_user=U0ALLOWED project=alpha issue="" action=halt outcome=ok`, r.logs.String())

	assert.Equal(t, "Several projects are on this hub; name one: /itervox halt PROJECT [reason] (alpha, beta).",
		r.slash("e2", "U0ALLOWED", "C0X", "halt it is looping", 2))
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, alpha.writes(), 1, "an unnamed halt among several projects halts nothing")
	assert.Empty(t, beta.writes())

	assert.Equal(t, "Halted beta: stopped ENG-9. Nothing starts until itervox resume; workspaces and branches are kept.",
		r.slash("e3", "U0ALLOWED", "C0BETA", "halt", 3))
	bw := r.waitWrites(beta, 1)
	assert.JSONEq(t, `{"reason":""}`, bw[0].Body)
	for _, w := range append(alpha.writes(), beta.writes()...) {
		assert.Regexp(t, stopRoute, w.Path)
	}
}

// TestSlackStopStopsOnlyThatWorker (#375): /itervox stop ISSUE [reason]
// reaches only that issue's cancel route, with the reason (a default one
// when none is given) and the user named; the project's other agent keeps
// running. An issue with nothing running, and a project not on the hub,
// are answered without a stop.
func TestSlackStopStopsOnlyThatWorker(t *testing.T) {
	r := newRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"], alpha.live["ENG-2"] = true, true })

	assert.Equal(t, "Stopped ENG-1 (alpha). It stays paused until someone resumes it: itervox resume ENG-1.",
		r.slash("e1", "U0ALLOWED", "C0X", "stop ENG-1 wrong approach", 1))
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/cancel", writes[0].Path)
	assert.JSONEq(t, `{"reason":"wrong approach"}`, writes[0].Body)
	assert.Equal(t, "slack:U0ALLOWED", writes[0].Caller)
	alpha.mu.Lock()
	still := alpha.live["ENG-2"]
	alpha.mu.Unlock()
	assert.True(t, still, "the other worker keeps running")

	r.slash("e2", "U0ALLOWED", "C0X", "stop alpha/ENG-2", 2)
	writes = r.waitWrites(alpha, 2)
	assert.Equal(t, "/api/v1/issues/ENG-2/cancel", writes[1].Path)
	assert.JSONEq(t, `{"reason":"`+slackStopReason+`"}`, writes[1].Body, "a stop from Slack is always recorded")

	assert.Equal(t, "Nothing to stop: ENG-7 is not running in alpha.", r.slash("e3", "U0ALLOWED", "C0X", "stop ENG-7", 3))
	assert.Equal(t, "No project nope on this hub.", r.slash("e4", "U0ALLOWED", "C0X", "stop nope/ENG-1", 4))
	assert.Equal(t, stopUsage, r.slash("e5", "U0ALLOWED", "C0X", "stop", 5))
	time.Sleep(100 * time.Millisecond)
	require.Len(t, alpha.writes(), 3, "the unknown project and the bare stop sent nothing")
	for _, w := range alpha.writes() {
		assert.Regexp(t, stopRoute, w.Path)
	}
	logs := r.logs.String()
	assert.Regexp(t, `issue=ENG-1 action=stop outcome=ok`, logs)
	assert.Regexp(t, `issue=ENG-7 action=stop outcome=member_refused`, logs)
	assert.NotContains(t, logs, "wrong approach", "the audit never logs the reason")
}

// TestSlackStopAmongSeveralProjects (#375): without a project, stop goes
// to the one project with a live run of the issue; with two it asks.
func TestSlackStopAmongSeveralProjects(t *testing.T) {
	r := newRig(t, nil, "alpha", "beta")
	alpha, beta := r.members.project("alpha"), r.members.project("beta")
	beta.set(func() { beta.live["ENG-3"] = true })
	r.slash("e1", "U0ALLOWED", "C0X", "stop ENG-3", 1)
	bw := r.waitWrites(beta, 1)
	assert.Equal(t, "/api/v1/issues/ENG-3/cancel", bw[0].Path)
	assert.Empty(t, alpha.writes())

	alpha.set(func() { alpha.live["ENG-4"] = true })
	beta.set(func() { beta.live["ENG-4"] = true })
	assert.Equal(t, "ENG-4 runs in several projects; name one: /itervox stop PROJECT/ENG-4 [reason]",
		r.slash("e2", "U0ALLOWED", "C0X", "stop ENG-4", 2))
	assert.Contains(t, r.slash("e3", "U0ALLOWED", "C0X", "stop ENG-5", 3), "No running agent for ENG-5")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, alpha.writes())
	assert.Len(t, beta.writes(), 1)
}

// hasAction reports whether a posted message has a button with actionID.
func hasAction(m postedMsg, actionID string) bool {
	for _, b := range m.Blocks {
		if b["type"] != "actions" {
			continue
		}
		els, _ := b["elements"].([]any)
		for _, e := range els {
			if el, _ := e.(map[string]any); el["action_id"] == actionID {
				return true
			}
		}
	}
	return false
}

// needsPersonNotification is a needs-person post about identifier, which
// keeps running.
func needsPersonNotification(project, identifier string) hub.Notification {
	n := inputNotification(project, identifier)
	n.Kind, n.Urgent, n.Title = hub.KindNeedsPerson, false, identifier+" needs a person"
	return n
}

// TestSlackStopButtonOnRunningAgentPosts (#375): a post about an issue
// whose agent is running (a question, an approval, a needs-person item)
// carries a Stop button, which asks to confirm; a post about an issue with
// no live run, a kind with no agent left to stop, and any post when nobody
// may act from Slack carry none.
func TestSlackStopButtonOnRunningAgentPosts(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-1"], alpha.approve["ENG-1"], alpha.live["ENG-1"] = "Agent wants to run: `vercel --prod`", true, true
		alpha.pending["ENG-2"], alpha.live["ENG-2"] = "Which database?", true
		alpha.live["ENG-3"] = true
		alpha.pending["ENG-4"] = "Which colour?" // waiting, nothing running
	})

	r.send(approvalNotification("alpha", "ENG-1"))
	approval := r.lastPost()
	assert.True(t, hasAction(approval, actionApprove))
	require.True(t, hasAction(approval, actionStop), "an approval of a running agent has Stop: %v", approval.Blocks)
	assert.Contains(t, fmt.Sprint(approval.Blocks), "confirm:map[", "Stop asks to confirm")
	assert.NotEqual(t, control(t, approval, actionApprove), control(t, approval, actionStop), "Stop has its own signed value")

	r.send(inputNotification("alpha", "ENG-2"))
	assert.True(t, hasAction(r.lastPost(), actionStop), "a question from a running agent has Stop")
	r.send(needsPersonNotification("alpha", "ENG-3"))
	assert.True(t, hasAction(r.lastPost(), actionStop), "a needs-person item of a running issue has Stop")

	r.send(inputNotification("alpha", "ENG-4"))
	assert.False(t, hasAction(r.lastPost(), actionStop), "no live run, no Stop")
	failed := needsPersonNotification("alpha", "ENG-3")
	failed.Kind = hub.KindRunFailed
	r.send(failed)
	assert.False(t, hasAction(r.lastPost(), actionStop), "a failed run has no agent to stop")
	stopped := needsPersonNotification("alpha", "ENG-3")
	stopped.Kind = hub.KindIssueStopped
	r.send(stopped)
	assert.False(t, hasAction(r.lastPost(), actionStop))
	assert.Empty(t, alpha.writes(), "rendering stops nothing")

	alerts := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS"; c.AllowedUsers = nil }, "alpha")
	ap := alerts.members.project("alpha")
	ap.set(func() { ap.live["ENG-3"] = true })
	alerts.send(needsPersonNotification("alpha", "ENG-3"))
	assert.False(t, hasAction(alerts.lastPost(), actionStop), "with nobody allowed to act there is no Stop")
}

// TestSlackStopButtonStopsOnlyThatWorker (#375): an allowed user's click
// on Stop reaches only that issue's cancel route, with the Slack reason
// and the user named, like /itervox stop; the project's other agent keeps
// running, the post shows who stopped it, and a second click stops
// nothing. A Stop signed for a run that has ended since never stops the
// issue's later run.
func TestSlackStopButtonStopsOnlyThatWorker(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"], alpha.live["ENG-2"] = true, true })

	r.send(needsPersonNotification("alpha", "ENG-1"))
	post := r.lastPost()
	value := control(t, post, actionStop)
	r.click("e1", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "Stopped ENG-1 (alpha). It stays paused until someone resumes it: itervox resume ENG-1.", r.waitResponses(1)[0])
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, http.MethodPost, writes[0].Method)
	assert.Equal(t, "/api/v1/issues/ENG-1/cancel", writes[0].Path)
	assert.JSONEq(t, `{"reason":"`+slackStopReason+`"}`, writes[0].Body, "a stop from Slack is always recorded")
	assert.Equal(t, "slack:U0ALLOWED", writes[0].Caller, "the member records who stopped it")
	alpha.mu.Lock()
	still := alpha.live["ENG-2"]
	alpha.mu.Unlock()
	assert.True(t, still, "the other worker keeps running")
	require.Eventually(t, func() bool { _, ups, _, _ := r.slack.snapshot(); return len(ups) == 1 }, 5*time.Second, 10*time.Millisecond)
	_, ups, _, _ := r.slack.snapshot()
	assert.Equal(t, post.TS, ups[0].TS)
	assert.Contains(t, ups[0].Text, "Stopped by <@U0ALLOWED>")
	assert.NotContains(t, fmt.Sprint(ups[0].Blocks), actionStop, "the Stop button is gone")

	r.click("e2", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "Nothing to stop: ENG-1 is not running in alpha.", r.waitResponses(2)[1])

	r.send(needsPersonNotification("alpha", "ENG-2"))
	old := r.lastPost()
	alpha.set(func() { alpha.runIDs["ENG-2"] = "run-later" }) // that run ended; a later one runs
	r.click("e3", "U0ALLOWED", actionStop, "", control(t, old, actionStop), old)
	assert.Equal(t, "The run this post was about has ended, so nothing was stopped. ENG-2 is running again in alpha; to stop that run: /itervox stop alpha/ENG-2.",
		r.waitResponses(3)[2], "a later run is not reported as nothing running")
	time.Sleep(100 * time.Millisecond)
	require.Len(t, alpha.writes(), 1, "neither the second click nor the old post stopped anything")
	for _, w := range alpha.writes() {
		assert.Regexp(t, stopRoute, w.Path)
	}
	logs := r.logs.String()
	assert.Regexp(t, `slack_user=U0ALLOWED project=alpha issue=ENG-1 action=stop outcome=ok`, logs)
	assert.Regexp(t, `issue=ENG-1 action=stop outcome=already_handled`, logs)
	assert.Regexp(t, `issue=ENG-2 action=stop outcome=already_handled`, logs)
}

// TestSlackStopButtonNeedsAnAllowedUser (#375): a click on Stop by a Slack
// user outside hub.slack.allowed_users is refused and audited, and a value
// not signed as a stop (an approval's, a forged one) is refused, as is a
// stop's value sent as an approval; nothing
// reaches the member and the agent keeps running.
func TestSlackStopButtonNeedsAnAllowedUser(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-1"], alpha.approve["ENG-1"], alpha.live["ENG-1"] = "Agent wants to run: `vercel --prod`", true, true
	})
	r.send(approvalNotification("alpha", "ENG-1"))
	post := r.lastPost()

	r.click("e1", "U0STRANGER", actionStop, "", control(t, post, actionStop), post)
	assert.Equal(t, msgNotAllowed, r.waitResponses(1)[0])
	r.click("e2", "U0ALLOWED", actionStop, "", control(t, post, actionApprove), post)
	assert.Equal(t, msgBadValue, r.waitResponses(2)[1], "an approval's value is not a stop")
	r.click("e3", "U0ALLOWED", actionStop, "", "iv1.forged.value", post)
	assert.Equal(t, msgBadValue, r.waitResponses(3)[2])
	r.click("e4", "U0ALLOWED", actionApprove, "", control(t, post, actionStop), post)
	assert.Equal(t, msgBadValue, r.waitResponses(4)[3], "a stop's value never approves")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "nothing reaches the member")
	alpha.mu.Lock()
	still := alpha.live["ENG-1"]
	alpha.mu.Unlock()
	assert.True(t, still)
	logs := r.logs.String()
	assert.Regexp(t, `slack_user=U0STRANGER project="" issue="" action=stop outcome=not_allowed`, logs)
	assert.Regexp(t, `action=stop outcome=bad_value`, logs)
}

// TestSlackFailedStopIsLogged: a stop the member did not take (an error
// status, or no answer at all) is logged with its status and error, so the
// agent that keeps running leaves a cause behind.
func TestSlackFailedStopIsLogged(t *testing.T) {
	r := newRig(t, nil, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"] = true })

	alpha.cancelStatus.Store(http.StatusInternalServerError)
	assert.Equal(t, "The project did not take the stop; try again or use the dashboard.", r.slash("e1", "U0ALLOWED", "C0X", "stop alpha/ENG-1", 1))
	assert.Regexp(t, `level=WARN msg="hub: slack: the project did not take the stop" project=alpha issue=ENG-1 status=500 error=<nil>`, r.logs.String())

	alpha.cancelStatus.Store(0)
	alpha.down.Store(true)
	r.slash("e2", "U0ALLOWED", "C0X", "stop alpha/ENG-1", 2)
	assert.Regexp(t, `level=WARN msg="hub: slack: the project did not take the stop" project=alpha issue=ENG-1 status=0 error="connection refused"`, r.logs.String())
}

// TestSlackStopButtonContextReadFailures: a Stop click whose run context
// cannot be read is logged with its status and error. A member that did
// not answer is told to try again; a refusal or an unreadable answer is
// told as such. Any failed read stopped nothing, so it releases its claim:
// once the member recovers, the same post's Stop stops the run.
func TestSlackStopButtonContextReadFailures(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"], alpha.live["ENG-2"] = true, true })

	r.send(needsPersonNotification("alpha", "ENG-1"))
	post := r.lastPost()
	value := control(t, post, actionStop)
	alpha.status.Store(http.StatusServiceUnavailable)
	r.click("e1", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, refusedText(0), r.waitResponses(1)[0])
	assert.Regexp(t, `level=WARN msg="hub: slack: stop not done: the issue's run could not be read" project=alpha issue=ENG-1 status=503 error=`, r.logs.String())
	alpha.status.Store(0)
	r.click("e2", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "Stopped ENG-1 (alpha). It stays paused until someone resumes it: itervox resume ENG-1.", r.waitResponses(2)[1],
		"a daemon that did not answer may answer the next click")

	r.send(needsPersonNotification("alpha", "ENG-2"))
	post = r.lastPost()
	value = control(t, post, actionStop)
	alpha.status.Store(http.StatusForbidden)
	r.click("e3", "U0ALLOWED", actionStop, "", value, post)
	refused := "The project would not say whether ENG-2 is running (HTTP Forbidden), so nothing was stopped; open the dashboard."
	assert.Equal(t, refused, r.waitResponses(3)[2])
	assert.Regexp(t, `level=WARN msg="hub: slack: stop not done: the issue's run could not be read" project=alpha issue=ENG-2 status=403`, r.logs.String())
	assert.Regexp(t, `issue=ENG-2 action=stop outcome=member_refused`, r.logs.String())
	r.click("e4", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, refused, r.waitResponses(4)[3], "a permanent refusal is answered the same way again")

	alpha.status.Store(0)
	alpha.refuse.Store(true)
	r.click("e5", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "The hub cannot ask this project, so nothing was stopped; open the dashboard.", r.waitResponses(5)[4])
	alpha.refuse.Store(false)

	alpha.badBody.Store(true)
	r.click("e6", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "The project's answer about ENG-2 could not be read, so nothing was stopped; open the dashboard.", r.waitResponses(6)[5],
		"an answer that does not parse is not shown as an HTTP status")
	assert.Regexp(t, `issue=ENG-2 status=200 error="slack: the project did not answer: unreadable run context: invalid character`, r.logs.String())
	alpha.badBody.Store(false)
	time.Sleep(100 * time.Millisecond)
	require.Len(t, alpha.writes(), 1, "no failed read stopped anything")

	r.click("e7", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "Stopped ENG-2 (alpha). It stays paused until someone resumes it: itervox resume ENG-2.", r.waitResponses(7)[6],
		"a failed read stopped nothing, so it leaves no claim: once the member recovers the same Stop works")
	require.Len(t, r.waitWrites(alpha, 2), 2)
}

// TestSlackStopButtonSecondClickInFlight: a click on a Stop whose first
// click is still in flight is told a stop is in progress, not that the
// agent is not running; nothing is stopped twice.
func TestSlackStopButtonSecondClickInFlight(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.live["ENG-1"] = true })
	r.send(needsPersonNotification("alpha", "ENG-1"))
	post := r.lastPost()
	value := control(t, post, actionStop)
	a, err := r.ch.verify(value)
	require.NoError(t, err)
	require.True(t, r.ch.claim(value, a.Expires), "the first click holds the claim")

	r.click("e1", "U0ALLOWED", actionStop, "", value, post)
	assert.Equal(t, "A stop of ENG-1 (alpha) from this post is already in progress; if it keeps running, use /itervox stop alpha/ENG-1.",
		r.waitResponses(1)[0])
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "the second click stops nothing")
	assert.Regexp(t, `issue=ENG-1 action=stop outcome=already_handled`, r.logs.String())
}

// TestSlackStopBlockLogsWhyItIsMissing: a post about a running agent that
// goes out without its Stop button because the member could not be asked,
// or the button could not be signed, logs why; a post with no live run
// logs nothing.
func TestSlackStopBlockLogsWhyItIsMissing(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.live["ENG-1"], alpha.live["ENG-2"] = true, true
		alpha.runIDs["ENG-2"] = "run\nbroken" // a run ID the signer refuses
	})
	const missing = `level=WARN msg="hub: slack: post sent without its Stop button`

	posts := func() int { ps, _, _, _ := r.slack.snapshot(); return len(ps) }
	r.send(needsPersonNotification("alpha", "ENG-5"))
	require.Equal(t, 1, posts())
	assert.False(t, hasAction(r.lastPost(), actionStop))
	assert.NotContains(t, r.logs.String(), missing, "no live run is not a failure")

	alpha.status.Store(http.StatusInternalServerError)
	r.send(needsPersonNotification("alpha", "ENG-1"))
	require.Equal(t, 2, posts(), "the post still goes out, without Stop")
	assert.Contains(t, r.lastPost().Text, "ENG-1")
	assert.False(t, hasAction(r.lastPost(), actionStop))
	assert.Regexp(t, missing+`: the issue's run could not be read" project=alpha issue=ENG-1 status=500`, r.logs.String())
	alpha.status.Store(0)

	r.send(needsPersonNotification("alpha", "ENG-2"))
	require.Equal(t, 3, posts(), "the post still goes out, without Stop")
	assert.Contains(t, r.lastPost().Text, "ENG-2")
	assert.False(t, hasAction(r.lastPost(), actionStop))
	assert.Regexp(t, missing+`: it could not be signed" project=alpha issue=ENG-2 error=`, r.logs.String())
}

// TestSlackNeedsPersonMentionsWhomTheKindIsFor (#387): a needs-person post
// whose kind needs_person.kinds names someone for mentions a Slack user
// (<@U…>) or user group (<!subteam^S…>), and names anyone else as escaped
// text; a post that names nobody has no such line.
func TestSlackNeedsPersonMentionsWhomTheKindIsFor(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	for _, tc := range []struct{ mention, want string }{
		{"U0123ABCD", "For <@U0123ABCD>"},
		{"S0456EFGH", "For <!subteam^S0456EFGH>"},
		{"release & owner", "For release &amp; owner"},
	} {
		n := needsPersonNotification("alpha", "ENG-3")
		n.Mention = tc.mention
		r.send(n)
		assert.Contains(t, fmt.Sprint(r.lastPost().Blocks), tc.want, tc.mention)
	}
	r.send(needsPersonNotification("alpha", "ENG-3"))
	assert.NotContains(t, fmt.Sprint(r.lastPost().Blocks), "For ", "nobody named")
}
