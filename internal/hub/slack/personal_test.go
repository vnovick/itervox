package slack

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenBook is the signed-in people's tokens, changeable while the hub
// runs (UserTokens is read for each draft).
type tokenBook struct {
	mu sync.Mutex
	m  map[string]Secret
}

func (b *tokenBook) get() map[string]Secret {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.m)
}

func (b *tokenBook) set(user string, tok Secret) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[user] = tok
}

// newPersonalRig starts a channel with drafts: personal, two allowed
// people and a fake MCP server; project alpha posts to C0ALPHA.
func newPersonalRig(t *testing.T, tweak func(*Config), projects ...string) (*rig, *fakeMCP, *tokenBook) {
	t.Helper()
	mcp := newFakeMCP(t)
	book := &tokenBook{m: map[string]Secret{}}
	r := newRig(t, func(c *Config) {
		c.Drafts = DraftsPersonal
		c.MCPURL = mcp.url()
		c.UserTokens = book.get
		c.AllowedUsers = []string{"U0ALLOWED", "U0SECOND"}
		c.Channels = map[string]string{"alpha": "C0ALPHA"}
		if tweak != nil {
			tweak(c)
		}
	}, projects...)
	return r, mcp, book
}

// askThenDraft posts ENG-1's question, then its drafted answer, and
// returns the question's message.
func askThenDraft(t *testing.T, r *rig) postedMsg {
	t.Helper()
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
	r.send(inputNotification("alpha", "ENG-1"))
	question := r.lastPost()
	alpha.set(func() {
		alpha.drafts["ENG-1"] = map[string]any{"text": "Postgres,\nas on ENG-9 <!channel>.", "sources": []any{"issue:ENG-9"}, "draftedBy": "manager"}
	})
	r.send(draftNotification("alpha", "ENG-1"))
	return question
}

// assertNoSecretsOrText fails when the logs carry a user token, the
// draft's text or the question's.
func assertNoSecretsOrText(t *testing.T, logs string) {
	t.Helper()
	for _, s := range []string{testUserToken, testSecondToken, testOutsiderToken, "xoxp-", "Postgres", "Which database"} {
		assert.NotContains(t, logs, s)
	}
}

// TestSlackPersonalDraftGoesToEachSignedInPersonsBox (manager.md §4.5,
// drafts: personal): the question goes out with an empty reply box; its
// drafted answer goes into the own box of each signed-in allowed person,
// in the question's thread, as escaped text, and the bot posts no public
// draft. A token whose owner is not allowed is never used. A repeated
// notification places nothing more. The log names each outcome, never a
// token or any text.
func TestSlackPersonalDraftGoesToEachSignedInPersonsBox(t *testing.T) {
	r, mcp, book := newPersonalRig(t, nil, "alpha")
	book.set("U0ALLOWED", testUserToken)
	book.set("U0SECOND", testSecondToken)
	book.set("U0OUTSIDER", testOutsiderToken)
	question := askThenDraft(t, r)
	assert.Empty(t, replyInitial(question), "the question's own box stays empty")
	assert.NotContains(t, fmt.Sprint(question.Blocks), "Suggested answer")

	posts, _, _, _ := r.slack.snapshot()
	assert.Len(t, posts, 1, "the bot posts no public draft")
	drafts, _, auths, _ := mcp.snapshot()
	text := "Postgres, as on ENG-9 &lt;!channel&gt;."
	assert.ElementsMatch(t, []fakeDraft{
		{User: "U0ALLOWED", Channel: "C0ALPHA", ThreadTS: question.TS, Text: text},
		{User: "U0SECOND", Channel: "C0ALPHA", ThreadTS: question.TS, Text: text},
	}, drafts)
	for _, a := range auths {
		assert.NotEqual(t, "Bearer "+testOutsiderToken, a, "an outsider's sign-in is never used")
	}

	r.send(draftNotification("alpha", "ENG-1"))
	again, _, _, _ := mcp.snapshot()
	assert.Len(t, again, 2, "a draft is placed once")
	posts, _, _, _ = r.slack.snapshot()
	assert.Len(t, posts, 1)

	logs := r.logs.String()
	assert.Contains(t, logs, "slack_user=U0ALLOWED project=alpha issue=ENG-1 outcome=placed")
	assert.Contains(t, logs, "slack_user=U0SECOND project=alpha issue=ENG-1 outcome=placed")
	assertNoSecretsOrText(t, logs)
}

// TestSlackPersonalDraftFallsBackToTheReadyToSendReply: when nobody got
// the draft (nobody signed in, a token Slack refuses, the MCP server
// blocked or failing, no draft tool, a draft already in the thread), the
// ready-to-send reply goes out in the question's thread as with drafts:
// thread; when one person got it, nothing is posted.
func TestSlackPersonalDraftFallsBackToTheReadyToSendReply(t *testing.T) {
	cases := []struct {
		name    string
		signIn  map[string]Secret
		setup   func(*fakeMCP)
		outcome string
	}{
		{"nobody signed in", nil, nil, ""},
		{"revoked token", map[string]Secret{"U0ALLOWED": "xoxp" + "-1-revoked-0000000000000"}, nil, draftTokenRejected},
		{"MCP blocked", map[string]Secret{"U0ALLOWED": testUserToken}, func(f *fakeMCP) { f.forbidden = true }, draftForbidden},
		{"MCP failing", map[string]Secret{"U0ALLOWED": testUserToken}, func(f *fakeMCP) { f.fail = true }, draftUnavailable},
		{"no draft tool", map[string]Secret{"U0ALLOWED": testUserToken}, func(f *fakeMCP) { f.noTool = true }, draftToolMissing},
		{"a draft already there", map[string]Secret{"U0ALLOWED": testUserToken, "U0SECOND": testSecondToken},
			func(f *fakeMCP) { f.exists["U0ALLOWED"], f.exists["U0SECOND"] = true, true }, draftExists},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, mcp, book := newPersonalRig(t, nil, "alpha")
			for u, tok := range c.signIn {
				book.set(u, tok)
			}
			if c.setup != nil {
				mcp.set(func() { c.setup(mcp) })
			}
			question := askThenDraft(t, r)
			posts, _, _, _ := r.slack.snapshot()
			require.Len(t, posts, 2, "the ready-to-send reply")
			reply := posts[1]
			assert.Equal(t, question.TS, reply.ThreadTS)
			assert.Equal(t, "Postgres, as on ENG-9 <!channel>.", replyInitial(reply))
			assert.Contains(t, fmt.Sprint(reply.Blocks), "Suggested answer")
			drafts, _, _, _ := mcp.snapshot()
			assert.Empty(t, drafts)
			logs := r.logs.String()
			assert.Contains(t, logs, "no personal draft placed")
			if c.outcome != "" {
				assert.Contains(t, logs, "outcome="+c.outcome)
			}
			assertNoSecretsOrText(t, logs)

			r.send(draftNotification("alpha", "ENG-1"))
			again, _, _, _ := r.slack.snapshot()
			assert.Len(t, again, 2, "the reply is posted once")
		})
	}

	r, mcp, book := newPersonalRig(t, nil, "alpha")
	book.set("U0ALLOWED", testUserToken)
	book.set("U0SECOND", testSecondToken)
	mcp.set(func() { mcp.exists["U0ALLOWED"] = true })
	askThenDraft(t, r)
	posts, _, _, _ := r.slack.snapshot()
	assert.Len(t, posts, 1, "one person got the draft: no public reply")
	drafts, _, _, _ := mcp.snapshot()
	require.Len(t, drafts, 1)
	assert.Equal(t, "U0SECOND", drafts[0].User)
}

// TestSlackPersonalDraftForTheRunsNextQuestion: when a question was
// answered elsewhere and the same run asks again, the new question's
// draft is placed in the new question's thread.
func TestSlackPersonalDraftForTheRunsNextQuestion(t *testing.T) {
	r, mcp, book := newPersonalRig(t, nil, "alpha")
	book.set("U0ALLOWED", testUserToken)
	first := askThenDraft(t, r)
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-1"] = "Which version?" // answered in the dashboard, then asked again
		alpha.drafts["ENG-1"] = map[string]any{"text": "16, as on ENG-9."}
	})
	r.send(inputNotification("alpha", "ENG-1"))
	second := r.lastPost()
	require.NotEqual(t, first.TS, second.TS)
	r.send(draftNotification("alpha", "ENG-1"))
	drafts, _, _, _ := mcp.snapshot()
	require.Len(t, drafts, 2)
	assert.Equal(t, fakeDraft{User: "U0ALLOWED", Channel: "C0ALPHA", ThreadTS: second.TS, Text: "16, as on ENG-9."}, drafts[1])
}

// TestSlackPersonalDraftPostsTheQuestionFirst: a draft whose question
// this channel never posted (the hub restarted since) posts the question
// with an empty box, then places the drafts in its thread; in a DM the
// thread is the DM's channel ID.
func TestSlackPersonalDraftPostsTheQuestionFirst(t *testing.T) {
	r, mcp, book := newPersonalRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "U0ALLOWED"} }, "alpha")
	book.set("U0ALLOWED", testUserToken)
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-3"] = "Ship it?"
		alpha.drafts["ENG-3"] = map[string]any{"text": "Yes: the checks passed on ENG-2."}
	})
	r.send(draftNotification("alpha", "ENG-3"))
	posts, _, _, _ := r.slack.snapshot()
	require.Len(t, posts, 1)
	q := posts[0]
	assert.Contains(t, fmt.Sprint(q.Blocks), ">Ship it?")
	assert.Empty(t, replyInitial(q))
	assert.NotEmpty(t, control(t, q, actionReply), "the question keeps its reply box")
	drafts, _, _, _ := mcp.snapshot()
	assert.Equal(t, []fakeDraft{{User: "U0ALLOWED", Channel: "D0ALLOWED", ThreadTS: q.TS, Text: "Yes: the checks passed on ENG-2."}}, drafts)
}

// TestSlackPersonalDraftNeverForAnApproval: a guardrail approval gets no
// draft in anyone's box and no reply (it keeps Approve and Reject), and a
// question already answered gets nothing either.
func TestSlackPersonalDraftNeverForAnApproval(t *testing.T) {
	r, mcp, book := newPersonalRig(t, nil, "alpha")
	book.set("U0ALLOWED", testUserToken)
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-4"], alpha.approve["ENG-4"] = "Agent wants to run: `vercel --prod`", true
		alpha.drafts["ENG-4"] = map[string]any{"text": "approve"}
		alpha.drafts["ENG-5"] = map[string]any{"text": "Blue"} // no question waits
	})
	r.send(approvalNotification("alpha", "ENG-4"))
	approval := r.lastPost()
	assert.NotEmpty(t, control(t, approval, actionApprove))
	r.send(draftNotification("alpha", "ENG-4"))
	r.send(draftNotification("alpha", "ENG-5"))
	posts, _, _, _ := r.slack.snapshot()
	assert.Len(t, posts, 1, "only the approval itself")
	_, methods, _, _ := mcp.snapshot()
	assert.Empty(t, methods, "Slack's MCP server is never asked")
}

// TestPersonalDraftTextCannotMention: the draft in a person's box is the
// reply box's text, escaped, so <!channel> and <@U…> stay text.
func TestPersonalDraftTextCannotMention(t *testing.T) {
	d := &draftView{Text: "Ship it <!channel>,\nask <@U0BOSS> & go"}
	assert.Equal(t, "Ship it &lt;!channel&gt;, ask &lt;@U0BOSS&gt; &amp; go", personalDraftText(d))
	// A draft longer than a reply box is never offered, in anyone's own box
	// or in the thread: it is refused whole, never cut (usableDraft).
	waiting := func(text string) runContext {
		var rc runContext
		body, err := json.Marshal(map[string]any{"run": map[string]any{
			"pendingInput": "Round totals?", "suggestion": map[string]any{"text": text}}})
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &rc))
		return rc
	}
	assert.Nil(t, usableDraft(waiting(strings.Repeat("a", MaxReplyChars+1))), "too long: not offered")
	fits := usableDraft(waiting(strings.Repeat("я", MaxReplyChars)))
	require.NotNil(t, fits, "at the bound, in characters: offered")
	assert.Equal(t, MaxReplyChars, utf8.RuneCountInString(personalDraftText(fits)), "and placed whole")
}
