package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A thread message as the answer (hub.slack.drafts: personal). A person
// sends the draft from their own box, so the answer arrives as an ordinary
// message in the question's thread (a message event over Socket Mode).
// The first message from an allowed person in a waiting question's thread
// is the answer: it goes to the member as that person's provide-input
// (via "slack", never fromAgent), like the reply box. Here the thread and
// the sender bind the answer where the reply box uses a signed value: the
// thread must be one the hub posted a question in (the request refs,
// which expire with the action TTL), the question must still be the one
// it was posted for and still pending, and only the first message counts.
// Ignored: bot messages (this app's and other apps'), other threads,
// edits, deletions, messages with no text, messages after the request was
// answered, people outside hub.slack.allowed_users, and anything for a
// guardrail approval (those keep Approve and Reject only). No message text
// is logged.

// eventMessage is the part of a message event the channel reads.
type eventMessage struct {
	Type     string `json:"type"`
	Subtype  string `json:"subtype"`
	Channel  string `json:"channel"`
	User     string `json:"user"`
	BotID    string `json:"bot_id"`
	Text     string `json:"text"`
	TS       string `json:"ts"`
	ThreadTS string `json:"thread_ts"`
}

// eventsPayload is an events_api envelope's payload.
type eventsPayload struct {
	Type  string       `json:"type"`
	Event eventMessage `json:"event"`
}

// answerSubtypes are the message subtypes that can answer: a plain
// message, a thread reply also sent to the channel, and a message with
// files (its text only).
var answerSubtypes = map[string]bool{"": true, "thread_broadcast": true, "file_share": true}

// threadTarget is what a thread message may answer: a waiting question
// (key and ref) or a plan's questions (plan, #409). key is "" and plan
// nil when the thread holds more than one of them: the message is refused,
// never guessed.
type threadTarget struct {
	key  string
	ref  requestRef
	plan *planRef
}

// threadAnswer reads an events_api payload: the message and what it
// answers, when it is a reply in a question's or plan's thread that may
// answer. It runs on the Socket Mode reader before any goroutine is taken,
// so it only parses and looks the thread up in memory.
func (c *Channel) threadAnswer(raw json.RawMessage) (eventMessage, threadTarget, bool) {
	if !c.personal() {
		return eventMessage{}, threadTarget{}, false
	}
	var p eventsPayload
	if json.Unmarshal(raw, &p) != nil || p.Type != "event_callback" {
		return eventMessage{}, threadTarget{}, false
	}
	ev := p.Event
	if ev.Type != "message" || !answerSubtypes[ev.Subtype] || ev.BotID != "" || ev.User == "" ||
		ev.ThreadTS == "" || ev.ThreadTS == ev.TS {
		return eventMessage{}, threadTarget{}, false
	}
	key, ref, n := c.requestByThread(ev.Channel, ev.ThreadTS)
	plan, pn := c.planByThread(ev.Channel, ev.ThreadTS)
	switch {
	case n+pn == 0:
		return eventMessage{}, threadTarget{}, false
	case n+pn > 1:
		return ev, threadTarget{}, true // ambiguous: answerFromThread refuses it
	case pn == 1:
		return ev, threadTarget{plan: &plan}, true
	}
	return ev, threadTarget{key: key, ref: ref}, true
}

// splitRequestKey is requestKey's parts.
func splitRequestKey(key string) (project, memberKey, identifier, runID string) {
	parts := strings.SplitN(key, "\x00", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2], parts[3]
}

// requestByThread finds the request whose question is in thread threadTS
// of channelID: posted as its parent, or (thread_per_issue, #376) as a
// reply in the issue's thread. n is how many waiting questions the thread
// holds; a message answers only when it is exactly one (a shared thread
// with several is refused, never guessed).
func (c *Channel) requestByThread(channelID, threadTS string) (key string, ref requestRef, n int) {
	if channelID == "" || threadTS == "" {
		return "", requestRef{}, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, r := range c.refs {
		if (r.question == threadTS || r.thread == threadTS) && r.channelID == channelID && !now.After(r.expires) {
			n++
			if key == "" || k < key { // any one, stable, for the refusal's audit line
				key, ref = k, r
			}
		}
	}
	return key, ref, n
}

// msgAmbiguous answers a thread message that cannot be bound to one
// question.
const msgAmbiguous = "Itervox did not take that message as an answer: this thread has more than one waiting question. Use the reply box under the question you are answering."

// tsBefore reports whether Slack ts a is earlier than b ("sec.frac").
func tsBefore(a, b string) bool {
	as, af, _ := strings.Cut(a, ".")
	bs, bf, _ := strings.Cut(b, ".")
	if len(as) != len(bs) {
		return len(as) < len(bs)
	}
	if as != bs {
		return as < bs
	}
	n := max(len(af), len(bf))
	return af+strings.Repeat("0", n-len(af)) < bf+strings.Repeat("0", n-len(bf))
}

// answerFromThread carries out one thread answer.
// A message that cannot be bound to exactly one waiting question (key "")
// or that is older than its question is refused.
func (c *Channel) answerFromThread(ctx context.Context, ev eventMessage, key string, req requestRef) {
	user := ev.User
	if key == "" {
		if !c.allowed(user) {
			c.audit(user, "", "", "thread_reply", outcomeNotAllowed)
			return
		}
		c.audit(user, "", "", "thread_reply", outcomeInvalid)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, msgAmbiguous)
		return
	}
	project, memberKey, identifier, runID := splitRequestKey(key)
	if !c.allowed(user) {
		c.audit(user, project, identifier, "thread_reply", outcomeNotAllowed)
		return
	}
	if tsBefore(ev.TS, req.question) {
		c.audit(user, project, identifier, "thread_reply", outcomeHandled) // written before the question was asked
		return
	}
	text := strings.TrimSpace(plainFromSlack(ev.Text))
	if text == "" {
		return // files only: not an answer
	}
	// One answer per question message: the run may ask again later, in a
	// new message (and thread) under the same request key.
	claim := "thread\x00" + req.channelID + "\x00" + req.question
	if !c.claim(claim, req.expires) {
		c.audit(user, project, identifier, "thread_reply", outcomeHandled) // a second message
		return
	}
	members := c.actions()
	if members == nil {
		c.release(claim)
		return
	}
	ref, ok := members.Member(project)
	if !ok || ref.Key() != memberKey {
		c.forgetRequest(key)
		c.audit(user, project, identifier, "thread_reply", outcomeGone)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, msgGone)
		return
	}
	rc, _, err := fetchContextStatus(ctx, members, ref, identifier)
	if err != nil {
		c.release(claim) // a daemon that did not answer may take the next message
		c.audit(user, project, identifier, "thread_reply", outcomeFailed)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, refusedText(0))
		return
	}
	if !rc.pending(kindReply, runID) || questionDigest(rc.Run.PendingInput) != req.digest {
		c.forgetRequest(key) // answered, or now an approval or another question
		c.audit(user, project, identifier, "thread_reply", outcomeHandled)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, msgHandled)
		return
	}
	if utf8.RuneCountInString(text) > maxReplyChars {
		c.release(claim)
		c.audit(user, project, identifier, "thread_reply", outcomeInvalid)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS,
			fmt.Sprintf("Itervox did not take that message: an answer must be at most %d characters.", maxReplyChars))
		return
	}
	// A person's answer: via "slack", never fromAgent.
	status, _, err := members.Call(ctx, ref, http.MethodPost,
		"/api/v1/issues/"+url.PathEscape(identifier)+"/provide-input",
		provideInputBody{Message: text, Via: "slack"})
	if err != nil || status != http.StatusAccepted {
		c.release(claim)
		outcome := outcomeFailed
		if err == nil {
			outcome = outcomeRefused
		}
		c.log.Warn("hub: slack: the project did not take the answer", "project", project, "issue", identifier, "status", status, "error", err)
		c.audit(user, project, identifier, "thread_reply", outcome)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, refusedText(status))
		return
	}
	c.audit(user, project, identifier, "thread_reply", outcomeOK)
	c.markOthersDone(ctx, key, "", c.answeredMessage(project, identifier, "Answered", user))
}

// ephemeral answers a person in a thread with a message only they see.
func (c *Channel) ephemeral(ctx context.Context, channel, user, threadTS, text string) {
	body := map[string]any{"channel": channel, "user": user, "text": text}
	if threadTS != "" {
		body["thread_ts"] = threadTS
	}
	if err := c.call(ctx, "chat.postEphemeral", c.cfg.BotToken, body, nil); err != nil {
		c.log.Debug("hub: slack: could not answer in the thread", "error", err)
	}
}

// slackMarkupRe is one of Slack's <…> sequences in message text.
var slackMarkupRe = regexp.MustCompile(`<([^<>|]*)(?:\|([^<>]*))?>`)

// plainFromSlack is a message's text as plain text: Slack's own markup
// becomes what it shows (<@U1|ann> → @ann, <#C1|ops> → #ops, <!here> →
// @here, <https://x.dev|docs> → docs (https://x.dev)), and &amp;, &lt;
// and &gt; become &, < and >.
func plainFromSlack(text string) string {
	text = slackMarkupRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := slackMarkupRe.FindStringSubmatch(m)
		target, label := sub[1], sub[2]
		switch {
		case strings.HasPrefix(target, "@"), strings.HasPrefix(target, "#"):
			if label != "" {
				return target[:1] + strings.TrimPrefix(label, target[:1])
			}
			return target
		case strings.HasPrefix(target, "!"):
			if label != "" {
				return label
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(target, "!"), "^")
			return "@" + name
		case label == "":
			return target
		}
		bare := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(target, "mailto:"), "https://"), "http://")
		if label == target || label == bare {
			return label
		}
		return label + " (" + target + ")"
	})
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
}
