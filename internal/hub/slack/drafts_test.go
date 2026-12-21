package slack

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/hub"
)

// draftNotification is the input_suggested notification of an issue (the
// feed payload carries no run id).
func draftNotification(project, identifier string) hub.Notification {
	return hub.Notification{Channel: hub.ChannelSlack, Kind: hub.KindInputSuggested, Urgent: true, Project: project,
		Identifier: identifier, Title: identifier + " has a drafted answer", Body: project,
		URL: "/hub/p/" + project + "/?issue=" + identifier, TS: time.Now()}
}

// replyInitial is the starting text of a message's reply box; "" when the
// box opens empty (or there is none).
func replyInitial(m postedMsg) string {
	for _, b := range m.Blocks {
		if b["type"] != "input" {
			continue
		}
		el, _ := b["element"].(map[string]any)
		v, _ := el["initial_value"].(string)
		return v
	}
	return ""
}

func (p *fakeProject) set(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn()
}

// questionThenDraft posts ENG-1's question, then its drafted answer, and
// returns both messages.
func questionThenDraft(t *testing.T) (*rig, *fakeProject, postedMsg, postedMsg) {
	t.Helper()
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
	r.send(inputNotification("alpha", "ENG-1"))
	question := r.lastPost()
	alpha.set(func() {
		alpha.drafts["ENG-1"] = map[string]any{
			"text": "Postgres,\nas on ENG-9.", "sources": []any{"issue:ENG-9", "<!channel>"}, "draftedBy": "manager",
		}
	})
	r.send(draftNotification("alpha", "ENG-1"))
	return r, alpha, question, r.lastPost()
}

// TestSlackDraftOpensInItsOwnReplyBox (docs/design/manager.md §4.5): the
// question goes out with an empty box; the draft follows as a reply in its
// thread, with a box of its own that opens with the draft (on one line),
// who drafted it and its sources as escaped text. A repeated draft
// notification posts nothing.
func TestSlackDraftOpensInItsOwnReplyBox(t *testing.T) {
	r, _, question, draft := questionThenDraft(t)
	assert.Empty(t, replyInitial(question), "the question's box stays empty for writing your own")
	assert.Equal(t, question.TS, draft.ThreadTS, "the draft is a reply in the question's thread")
	assert.Equal(t, "C0ALPHA", draft.Channel)
	assert.Equal(t, "Postgres, as on ENG-9.", replyInitial(draft))
	assert.NotEqual(t, control(t, question, actionReply), "", "the question keeps its own box")
	blocks := fmt.Sprint(draft.Blocks)
	assert.Contains(t, blocks, "Suggested answer")
	assert.Contains(t, blocks, "drafted by manager")
	assert.Contains(t, blocks, "Sources: issue:ENG-9, &lt;!channel&gt;", "sources are text: no mention reaches the channel")
	assert.NotContains(t, blocks, "<!channel>")

	posts, _, _, _ := r.slack.snapshot()
	r.send(draftNotification("alpha", "ENG-1"))
	again, _, _, _ := r.slack.snapshot()
	assert.Len(t, again, len(posts), "a draft is posted once")
}

// TestSlackDraftSendIsAPersonsAnswer: Enter on the draft's box sends it as
// a person's reply (via "slack", never fromAgent) through the same signed,
// allow-listed, first-use path as a typed reply; both messages are then
// marked answered, and the question's own box answers nothing more.
func TestSlackDraftSendIsAPersonsAnswer(t *testing.T) {
	r, alpha, question, draft := questionThenDraft(t)
	r.click("e1", "U0OUTSIDER", actionReply, control(t, draft, actionReply), "Postgres, as on ENG-9.", draft)
	assert.Equal(t, msgNotAllowed, r.waitResponses(1)[0], "the allow-list applies to the draft too")
	assert.Empty(t, alpha.writes())

	r.click("e2", "U0ALLOWED", actionReply, control(t, draft, actionReply), "Postgres, as on ENG-9.", draft)
	writes := r.waitWrites(alpha, 1)
	require.Len(t, writes, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/provide-input", writes[0].Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, map[string]any{"message": "Postgres, as on ENG-9.", "via": "slack"}, body)

	var updates []postedMsg
	require.Eventually(t, func() bool { _, updates, _, _ = r.slack.snapshot(); return len(updates) >= 2 },
		5*time.Second, 10*time.Millisecond, "both messages are marked answered")
	marked := map[string]bool{}
	for _, u := range updates {
		marked[u.TS] = true
		assert.Contains(t, u.Text, "Answered by <@U0ALLOWED> in Slack")
	}
	assert.Equal(t, map[string]bool{question.TS: true, draft.TS: true}, marked)

	r.click("e3", "U0ALLOWED", actionReply, control(t, question, actionReply), "MySQL", question)
	assert.Equal(t, msgHandled, r.waitResponses(2)[1])
	assert.Len(t, alpha.writes(), 1, "the question was answered once")
}

// TestSlackQuestionBoxAnswerMarksTheDraftAnswered: a person who writes
// their own answer in the question's box (the draft waiting in its
// thread) answers once, via "slack"; both messages are then marked
// answered, so the draft's box no longer looks pending, and it answers
// nothing more.
func TestSlackQuestionBoxAnswerMarksTheDraftAnswered(t *testing.T) {
	r, alpha, question, draft := questionThenDraft(t)
	r.click("e1", "U0ALLOWED", actionReply, control(t, question, actionReply), "MySQL", question)
	writes := r.waitWrites(alpha, 1)
	require.Len(t, writes, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/provide-input", writes[0].Path)
	assert.JSONEq(t, `{"message":"MySQL","via":"slack"}`, writes[0].Body)

	var updates []postedMsg
	require.Eventually(t, func() bool { _, updates, _, _ = r.slack.snapshot(); return len(updates) >= 2 },
		5*time.Second, 10*time.Millisecond, "both messages are marked answered")
	marked := map[string]bool{}
	for _, u := range updates {
		marked[u.TS] = true
		assert.Contains(t, u.Text, "Answered by <@U0ALLOWED> in Slack")
	}
	assert.Equal(t, map[string]bool{question.TS: true, draft.TS: true}, marked)

	r.click("e2", "U0ALLOWED", actionReply, control(t, draft, actionReply), "Postgres, as on ENG-9.", draft)
	assert.Equal(t, msgHandled, r.waitResponses(1)[0])
	assert.Len(t, alpha.writes(), 1, "the question was answered once")
}

// TestSlackDraftInADMMarksBothMessagesAnswered: a project routed to a
// user ID posts in the app's DM with that person, and Slack updates a DM
// message only by the conversation's ID (D…), never the user ID. Whichever
// box answers, both messages are marked answered in that conversation.
func TestSlackDraftInADMMarksBothMessagesAnswered(t *testing.T) {
	for _, from := range []string{"draft", "question"} {
		t.Run("answered from the "+from, func(t *testing.T) {
			r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "U0ALICE"} }, "alpha")
			alpha := r.members.project("alpha")
			alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
			r.send(inputNotification("alpha", "ENG-1"))
			question := r.lastPost()
			alpha.set(func() { alpha.drafts["ENG-1"] = map[string]any{"text": "Postgres"} })
			r.send(draftNotification("alpha", "ENG-1"))
			draft := r.lastPost()
			require.Equal(t, "D0ALICE", question.Channel, "a user ID posts in the app's DM")
			require.Equal(t, question.TS, draft.ThreadTS, "the draft is in the question's thread")

			box := draft
			if from == "question" {
				box = question
			}
			r.click("e1", "U0ALLOWED", actionReply, control(t, box, actionReply), "Postgres", box)
			r.waitWrites(alpha, 1)
			var updates []postedMsg
			require.Eventually(t, func() bool { _, updates, _, _ = r.slack.snapshot(); return len(updates) >= 2 },
				5*time.Second, 10*time.Millisecond, "both messages are marked answered")
			marked := map[string]string{}
			for _, u := range updates {
				marked[u.TS] = u.Channel
			}
			assert.Equal(t, map[string]string{question.TS: "D0ALICE", draft.TS: "D0ALICE"}, marked)
		})
	}
}

// TestSlackDraftAlreadyThereFillsTheQuestionsBox: when the draft is there
// as the question's message is built (a retry after Slack was unreachable),
// the question's own box opens with it and no thread reply follows.
func TestSlackDraftAlreadyThereFillsTheQuestionsBox(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-2"] = "Which port?"
		alpha.drafts["ENG-2"] = map[string]any{"text": "8080, as in .env.example"}
	})
	r.send(inputNotification("alpha", "ENG-2"))
	q := r.lastPost()
	assert.Equal(t, "8080, as in .env.example", replyInitial(q))
	assert.Contains(t, fmt.Sprint(q.Blocks), "Suggested answer")

	posts, _, _, _ := r.slack.snapshot()
	r.send(draftNotification("alpha", "ENG-2"))
	again, _, _, _ := r.slack.snapshot()
	assert.Len(t, again, len(posts), "the draft was already shown")
}

// TestSlackDraftWithoutItsQuestionPostsBoth: a draft whose question this
// channel never posted (the hub restarted since, say) comes with the
// question, in a message of its own.
func TestSlackDraftWithoutItsQuestionPostsBoth(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-3"] = "Ship it?"
		alpha.drafts["ENG-3"] = map[string]any{"text": "Yes: the checks passed on ENG-2."}
	})
	r.send(draftNotification("alpha", "ENG-3"))
	m := r.lastPost()
	assert.Empty(t, m.ThreadTS)
	assert.Contains(t, fmt.Sprint(m.Blocks), ">Ship it?")
	assert.Equal(t, "Yes: the checks passed on ENG-2.", replyInitial(m))
}

// TestSlackDraftNeverForAnApprovalOrAnAnsweredQuestion: nothing is posted
// for a draft on a guardrail approval, on a question already answered, or
// when nobody may act in Slack.
func TestSlackDraftNeverForAnApprovalOrAnAnsweredQuestion(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() {
		alpha.pending["ENG-4"], alpha.approve["ENG-4"] = "Agent wants to run: `vercel --prod`", true
		alpha.drafts["ENG-4"] = map[string]any{"text": "approve"}
		alpha.drafts["ENG-5"] = map[string]any{"text": "Blue"} // no question waits
	})
	r.send(draftNotification("alpha", "ENG-4"))
	r.send(draftNotification("alpha", "ENG-5"))
	posts, _, _, _ := r.slack.snapshot()
	assert.Empty(t, posts)

	quiet := newRig(t, func(c *Config) {
		c.Channels = map[string]string{"alpha": "C0ALPHA"}
		c.AllowedUsers = nil
	}, "alpha")
	qa := quiet.members.project("alpha")
	qa.set(func() {
		qa.pending["ENG-6"] = "Which colour?"
		qa.drafts["ENG-6"] = map[string]any{"text": "Blue"}
	})
	quiet.send(draftNotification("alpha", "ENG-6"))
	posts, _, _, _ = quiet.slack.snapshot()
	assert.Empty(t, posts, "no reply box anyone may use: the draft stays in the dashboard")
}

// suggestInputMaxChars is suggest_input's longest draft, in characters
// (orchestrator.MaxSuggestionRunes).
const suggestInputMaxChars = 3000

// textOf describes s by its length and ending, so a failed comparison of
// two long texts stays readable.
func textOf(s string) string {
	runes := []rune(s)
	return fmt.Sprintf("%d characters ending %q", len(runes), string(runes[max(0, len(runes)-3):]))
}

// sameText fails unless got is want, describing both with textOf.
func sameText(t *testing.T, want, got, msg string) {
	t.Helper()
	if got != want {
		assert.Fail(t, msg, "want %s, got %s", textOf(want), textOf(got))
	}
}

// TestSlackDraftBoxKeepsAWholeNonASCIIDraft: a draft is bounded in
// characters, as suggest_input bounds it, never in bytes. A long non-ASCII
// draft the daemon accepted opens whole in its reply box, and Enter sends
// all of it; the daemon's longest draft fills the question's own box whole.
// A draft longer than the box is not offered at all rather than cut.
func TestSlackDraftBoxKeepsAWholeNonASCIIDraft(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	whole := strings.Repeat("д", 2000) // 4000 bytes
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
	r.send(inputNotification("alpha", "ENG-1"))
	alpha.set(func() { alpha.drafts["ENG-1"] = map[string]any{"text": whole} })
	r.send(draftNotification("alpha", "ENG-1"))
	draft := r.lastPost()
	assert.Equal(t, textOf(whole), textOf(replyInitial(draft)), "the box opens with the whole draft")
	r.click("e1", "U0ALLOWED", actionReply, control(t, draft, actionReply), replyInitial(draft), draft)
	writes := r.waitWrites(alpha, 1)
	var body struct{ Message, Via string }
	require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
	assert.Equal(t, textOf(whole), textOf(body.Message), "Enter sends the whole draft")
	assert.Equal(t, "slack", body.Via)

	longest := strings.Repeat("ж", suggestInputMaxChars)
	alpha.set(func() {
		alpha.pending["ENG-2"] = "Which port?"
		alpha.drafts["ENG-2"] = map[string]any{"text": longest}
	})
	r.send(inputNotification("alpha", "ENG-2"))
	assert.Equal(t, textOf(longest), textOf(replyInitial(r.lastPost())), "the daemon's longest draft fits the question's box whole")

	alpha.set(func() {
		alpha.pending["ENG-3"] = "Which region?"
		alpha.drafts["ENG-3"] = map[string]any{"text": longest + "ж"}
	})
	r.send(inputNotification("alpha", "ENG-3"))
	q := r.lastPost()
	assert.Empty(t, replyInitial(q), "a draft longer than the box is not offered")
	assert.NotContains(t, fmt.Sprint(q.Blocks), "Suggested answer")
	posts, _, _, _ := r.slack.snapshot()
	r.send(draftNotification("alpha", "ENG-3"))
	again, _, _, _ := r.slack.snapshot()
	assert.Len(t, again, len(posts), "nor posted in the thread, cut or whole")
}

// TestSlackTakesTheLongestFourByteDraftWhole: a reply is bounded in
// characters, never in bytes. The daemon's longest draft in four-byte
// characters (3000 characters, 12000 bytes: over 10 KiB) opens whole in
// its reply box and Enter sends all of it as the person's answer; sent
// from a person's own box as a thread message (drafts: personal) it
// answers whole too. A reply over the bound is still refused, and uses
// nothing up.
func TestSlackTakesTheLongestFourByteDraftWhole(t *testing.T) {
	longest := strings.Repeat("𝄞", suggestInputMaxChars)
	require.Greater(t, len(longest), 10*1024, "more bytes than 10 KiB")
	sent := func(t *testing.T, p *fakeProject) string {
		t.Helper()
		writes := p.writes()
		require.Len(t, writes, 1, "one answer")
		assert.Equal(t, "/api/v1/issues/ENG-1/provide-input", writes[0].Path)
		var body struct{ Message, Via string }
		require.NoError(t, json.Unmarshal([]byte(writes[0].Body), &body))
		assert.Equal(t, "slack", body.Via)
		return body.Message
	}

	t.Run("reply box", func(t *testing.T) {
		r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
		alpha := r.members.project("alpha")
		alpha.set(func() { alpha.pending["ENG-1"] = "Which clef?" })
		r.send(inputNotification("alpha", "ENG-1"))
		alpha.set(func() { alpha.drafts["ENG-1"] = map[string]any{"text": longest} })
		r.send(draftNotification("alpha", "ENG-1"))
		draft := r.lastPost()
		require.Equal(t, textOf(longest), textOf(replyInitial(draft)), "the box opens with the whole draft")
		box := control(t, draft, actionReply)

		r.click("e1", "U0ALLOWED", actionReply, box, strings.Repeat("𝄞", 10*1024+1), draft)
		r.waitResponses(1)
		assert.Empty(t, alpha.writes(), "a reply over the bound is refused")
		r.click("e2", "U0ALLOWED", actionReply, box, replyInitial(draft), draft)
		var responses []string
		require.Eventually(t, func() bool {
			_, _, responses, _ = r.slack.snapshot()
			return len(alpha.writes()) > 0 || len(responses) > 1
		}, 5*time.Second, 10*time.Millisecond)
		assert.Len(t, responses, 1, "Enter on the whole draft is not refused: %q", responses)
		sameText(t, longest, sent(t, alpha), "Enter sends the whole draft")
	})
	t.Run("thread message", func(t *testing.T) {
		r, _, _ := newPersonalRig(t, nil, "alpha")
		alpha := r.members.project("alpha")
		question := askQuestion(t, r, "ENG-1", "Which clef?")
		r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", question.TS, longest))
		var refused []ephemeralMsg
		require.Eventually(t, func() bool {
			refused = r.slack.ephemeralsSnapshot()
			return len(alpha.writes()) > 0 || len(refused) > 0
		}, 5*time.Second, 10*time.Millisecond)
		assert.Empty(t, refused, "the thread answer is not refused")
		sameText(t, longest, sent(t, alpha), "the whole answer")
	})
}

// draftShown is the draft text m shows: its sections from the one headed
// "*Suggested answer*" up to the next block that is not a section, joined,
// without the head line. Each section must be within Slack's limit, in
// characters, and none may end inside an escaped &, < or >.
func draftShown(t *testing.T, m postedMsg) string {
	t.Helper()
	var parts []string
	for _, b := range m.Blocks {
		text := ""
		if b["type"] == "section" {
			tb, _ := b["text"].(map[string]any)
			text, _ = tb["text"].(string)
		}
		switch {
		case len(parts) == 0 && !strings.HasPrefix(text, "*Suggested answer*"):
			continue
		case len(parts) > 0 && b["type"] != "section":
			return shownBody(t, parts)
		}
		assert.LessOrEqual(t, utf8.RuneCountInString(text), maxSectionText, "a section is within Slack's limit")
		if i := strings.LastIndex(text, "&"); i >= 0 {
			assert.Contains(t, text[i:], ";", "a section never ends inside an escaped character")
		}
		parts = append(parts, text)
	}
	return shownBody(t, parts)
}

// sourcesShown is the sources line m shows ("" when it has none).
func sourcesShown(m postedMsg) string {
	for _, b := range m.Blocks {
		if b["type"] != "context" {
			continue
		}
		els, _ := b["elements"].([]any)
		for _, e := range els {
			el, _ := e.(map[string]any)
			if text, _ := el["text"].(string); strings.HasPrefix(text, "Sources: ") {
				return text
			}
		}
	}
	return ""
}

func shownBody(t *testing.T, parts []string) string {
	t.Helper()
	require.NotEmpty(t, parts, "the message shows a draft")
	_, body, ok := strings.Cut(strings.Join(parts, ""), "\n")
	require.True(t, ok, "the head is a line of its own")
	return body
}

// TestSlackShowsTheWholeDraft: a draft is shown whole, never cut, in
// characters as Slack counts them: a long non-ASCII draft and the daemon's
// longest draft (escaped, so longer than one section holds) are shown in
// full, in the question's thread and in the question's own message, over
// as many sections as they need. Its sources line, bounded in characters
// too, lists every source the daemon accepts.
func TestSlackShowsTheWholeDraft(t *testing.T) {
	long := strings.Repeat("д", 2000) // 4000 bytes
	longest := strings.Repeat("<a & b>\n", suggestInputMaxChars/8-1) + "<a & b>."
	require.Equal(t, suggestInputMaxChars, utf8.RuneCountInString(longest))
	sources := make([]any, MaxDraftSources)
	for i := range sources {
		sources[i] = fmt.Sprintf("%d%s", i, strings.Repeat("и", MaxDraftSourceChars-1))
	}

	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
	r.send(inputNotification("alpha", "ENG-1"))
	alpha.set(func() {
		alpha.drafts["ENG-1"] = map[string]any{"text": long, "draftedBy": "manager", "sources": sources}
	})
	r.send(draftNotification("alpha", "ENG-1"))
	thread := r.lastPost()
	require.NotEmpty(t, thread.ThreadTS, "the draft is in the question's thread")
	sameText(t, long, draftShown(t, thread), "a long non-ASCII draft is shown whole")
	line := sourcesShown(thread)
	for i, s := range sources {
		assert.True(t, strings.Contains(line, s.(string)), "source %d is listed (the line shows %s)", i, textOf(line))
	}

	alpha.set(func() {
		alpha.pending["ENG-2"] = "Which hosts?"
		alpha.drafts["ENG-2"] = map[string]any{"text": longest, "draftedBy": "manager"}
	})
	r.send(inputNotification("alpha", "ENG-2"))
	question := r.lastPost()
	sameText(t, escape(longest), draftShown(t, question), "the longest draft is shown whole, escaped")
	assert.Equal(t, strings.Join(strings.Fields(longest), " "), replyInitial(question), "and its box opens with all of it")
}

// TestSectionTextsKeepEveryCharacter: a draft's text, laid out in
// sections, keeps every character in order, each section within the
// limit, and no section ends or starts inside an escaped &, < or > —
// wherever the entities fall against the cut, with no line break or space
// to cut at, and with every character an entity. Text cut short elsewhere
// is cut in characters, as Slack counts them.
func TestSectionTextsKeepEveryCharacter(t *testing.T) {
	texts := []string{
		strings.Repeat("&", MaxReplyChars),
		strings.Repeat("д", MaxReplyChars),
		strings.Repeat("a <b> & c\nd ", MaxReplyChars/12),
	}
	for pad := range 6 { // an entity across each position of the cut
		texts = append(texts, strings.Repeat("x", maxSectionText-40-pad)+strings.Repeat("<&>", 400))
	}
	for i, raw := range texts {
		for _, head := range []string{"*Suggested answer*\n", "*Suggested answer* (drafted by manager)\n"} {
			text := escape(raw)
			parts := sectionTexts(head, text)
			require.Greater(t, len(parts), 1, "text %d needs more than one section", i)
			assert.True(t, strings.Join(parts, "") == head+text, "text %d is kept whole, in order", i)
			for j, p := range parts {
				assert.LessOrEqual(t, utf8.RuneCountInString(p), maxSectionText, "text %d section %d", i, j)
				if amp := strings.LastIndex(p, "&"); amp >= 0 {
					assert.Contains(t, p[amp:], ";", "text %d section %d ends inside an entity", i, j)
				}
				for _, tail := range []string{"amp;", "lt;", "gt;", "mp;", "t;", ";"} {
					if strings.HasPrefix(p, tail) {
						t.Errorf("text %d section %d starts inside an entity: %q", i, j, p[:min(len(p), 8)])
					}
				}
			}
		}
	}
	assert.Equal(t, "дд…", truncate("дддд", 3))
	assert.Equal(t, "дддд", truncate("дддд", 4))
}

// TestSlackDraftSourcesCountCharacters: a source is bounded in characters
// like suggest_input bounds it, so a long non-ASCII source the daemon
// accepted is listed; one over the bound is left out.
func TestSlackDraftSourcesCountCharacters(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	cyrillic := strings.Repeat("и", 200) // 400 bytes, within 300 characters
	tooLong := strings.Repeat("s", 301)
	alpha.set(func() {
		alpha.pending["ENG-1"] = "Which database?"
		alpha.drafts["ENG-1"] = map[string]any{"text": "Postgres", "sources": []any{cyrillic, tooLong, "issue:ENG-9"}}
	})
	r.send(inputNotification("alpha", "ENG-1"))
	blocks := fmt.Sprint(r.lastPost().Blocks)
	assert.Contains(t, blocks, "Sources: "+cyrillic+", issue:ENG-9")
	assert.NotContains(t, blocks, tooLong)
}

// TestSlackDraftUnreachableMemberIsRetried: a drafted answer whose
// question the member could not be asked about (unreachable, a server
// error) is reported to the hub as not sent, so the hub sends it again;
// once the member answers, the draft goes in the question's thread. A
// call the hub refuses, or a refusal the member answers, cannot be fixed
// by a retry (which would hold every later Slack notification): it is
// logged and dropped.
func TestSlackDraftUnreachableMemberIsRetried(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Channels = map[string]string{"alpha": "C0ALPHA"} }, "alpha")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })
	r.send(inputNotification("alpha", "ENG-1"))
	question := r.lastPost()
	alpha.set(func() { alpha.drafts["ENG-1"] = map[string]any{"text": "Postgres"} })

	ctx := t.Context()
	alpha.down.Store(true)
	assert.Error(t, r.ch.Send(ctx, draftNotification("alpha", "ENG-1")), "the member did not answer: the hub retries")
	alpha.down.Store(false)
	alpha.status.Store(http.StatusServiceUnavailable)
	assert.Error(t, r.ch.Send(ctx, draftNotification("alpha", "ENG-1")), "a server error: the hub retries")
	alpha.status.Store(0)
	posts, _, _, _ := r.slack.snapshot()
	require.Len(t, posts, 1, "nothing posted while the member could not be asked")

	r.send(draftNotification("alpha", "ENG-1")) // the hub's retry
	draft := r.lastPost()
	assert.Equal(t, question.TS, draft.ThreadTS, "the retried draft goes in the question's thread")
	assert.Equal(t, "Postgres", replyInitial(draft))

	alpha.set(func() {
		alpha.pending["ENG-2"] = "Which port?"
		alpha.drafts["ENG-2"] = map[string]any{"text": "8080"}
	})
	alpha.refuse.Store(true)
	assert.NoError(t, r.ch.Send(ctx, draftNotification("alpha", "ENG-2")), "a call the hub refuses is not retried")
	alpha.refuse.Store(false)
	alpha.status.Store(http.StatusForbidden)
	assert.NoError(t, r.ch.Send(ctx, draftNotification("alpha", "ENG-2")), "nor a refusal the member answered")
	posts, _, _, _ = r.slack.snapshot()
	assert.Len(t, posts, 2, "nothing posted for ENG-2")
	assert.Equal(t, 2, strings.Count(r.logs.String(), "level=WARN msg=\"hub: slack: drafted answer not posted"), "each drop is logged")
}
