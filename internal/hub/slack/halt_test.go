package slack

import (
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
