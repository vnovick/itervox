package slack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/hub"
)

// A drafted answer in Slack (suggest_input, docs/design/manager.md §4.5).
// The question goes out at once (requestBlocks); the draft usually follows a
// minute or two later as an input_suggested notification, and is posted in
// the question's thread: the draft, a reply box that opens with it filled
// in, and its sources. Enter sends it as it is, an edit sends the edit, and
// the question's own box stays empty for writing your own. Every send is
// the same signed, allow-listed, first-use provide-input a typed reply is
// (via "slack", never fromAgent): a draft answers nothing by itself. Once
// either box answers, both messages are marked answered.

// draftView is the drafted answer the member's run context carries.
type draftView struct {
	Text      string   `json:"text"`
	Sources   []string `json:"sources"`
	DraftedBy string   `json:"draftedBy"`
}

// Draft rendering bounds.
const (
	maxDraftSources   = 8
	maxDraftSourceLen = 300
	maxRequestRefs    = 500
)

// requestRef is where one waiting request's messages are: the question's
// and, once posted, the draft's thread reply. drafted records that a draft
// was shown (in the thread, in the question's own box, or in people's own
// boxes), so it is shown once. The ref also binds the question's thread to
// the request for a thread answer (thread.go): channelID is the channel
// Slack posted in (a DM's D… when the destination is a user ID) and digest
// the question it was posted for.
type requestRef struct {
	channel   string
	channelID string
	question  string
	digest    string
	draft     string
	drafted   bool
	expires   time.Time
}

// requestKey names a waiting request: its project, member, issue and run.
func requestKey(project, memberKey, identifier, runID string) string {
	return project + "\x00" + memberKey + "\x00" + identifier + "\x00" + runID
}

// questionDigest names a question's text, so a thread answers only the
// question it was posted for (a run may ask again).
func questionDigest(question string) string {
	sum := sha256.Sum256([]byte(question))
	return hex.EncodeToString(sum[:8])
}

// remember records where a request's message was posted to channel: the
// question's (m.draft false) or the draft's thread reply (m.draft true).
func (c *Channel) remember(channel string, m message, posted postedMessage) {
	if m.request == "" || posted.TS == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, r := range c.refs {
		if now.After(r.expires) {
			delete(c.refs, k)
		}
	}
	r := c.refs[m.request]
	if r.channel != "" && r.channel != channel {
		r = requestRef{} // routed to another channel since: start again there
	}
	if !m.draft && r.question != "" && r.question != posted.TS {
		r = requestRef{} // the run asked again: a new question, a new draft
	}
	r.channel = channel
	if posted.Channel != "" {
		r.channelID = posted.Channel
	} else if r.channelID == "" {
		r.channelID = channel
	}
	if m.draft {
		r.draft = posted.TS
	} else {
		r.question, r.digest = posted.TS, m.digest
	}
	r.drafted = r.drafted || m.drafted || m.draft
	r.expires = now.Add(c.cfg.ActionTTL)
	if _, known := c.refs[m.request]; !known && len(c.refs) >= maxRequestRefs {
		c.evictOldestLocked()
	}
	c.refs[m.request] = r
}

// markDrafted records that a request's draft was shown (in people's own
// boxes), so a repeated notification shows it no more.
func (c *Channel) markDrafted(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.refs[key]; ok {
		r.drafted = true
		c.refs[key] = r
	}
}

// evictOldestLocked drops the ref closest to expiry. c.mu is held.
func (c *Channel) evictOldestLocked() {
	var oldest string
	var at time.Time
	for k, r := range c.refs {
		if oldest == "" || r.expires.Before(at) {
			oldest, at = k, r.expires
		}
	}
	delete(c.refs, oldest)
}

// requestRefOf returns what is known about a request's messages.
func (c *Channel) requestRefOf(key string) (requestRef, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.refs[key]
	if ok && c.now().After(r.expires) {
		delete(c.refs, key)
		return requestRef{}, false
	}
	return r, ok
}

// forgetRequest drops a request once it is answered.
func (c *Channel) forgetRequest(key string) {
	c.mu.Lock()
	delete(c.refs, key)
	c.mu.Unlock()
}

// usableDraft is the run context's draft when it may be shown: a question
// (never an approval) that is still pending and has a non-empty draft.
func usableDraft(rc runContext) *draftView {
	if rc.Run == nil || rc.Run.PendingApproval || rc.Run.PendingInput == "" || rc.Run.Suggestion == nil {
		return nil
	}
	if strings.TrimSpace(rc.Run.Suggestion.Text) == "" {
		return nil
	}
	return rc.Run.Suggestion
}

// draftBlocks are a draft's text, who drafted it and its sources (the
// reply box is added by the caller).
func draftBlocks(d *draftView) []block {
	head := "*Suggested answer*"
	if d.DraftedBy != "" {
		head += " (drafted by " + escape(truncate(d.DraftedBy, 80)) + ")"
	}
	blocks := []block{section(head + "\n" + truncate(escape(d.Text), maxSectionText-len(head)-1))}
	if src := sourcesLine(d.Sources); src != "" {
		blocks = append(blocks, block{"type": "context", "elements": []block{{"type": "mrkdwn", "text": src}}})
	}
	return blocks
}

// sourcesLine lists a draft's sources as plain mrkdwn text.
func sourcesLine(sources []string) string {
	var parts []string
	for _, s := range sources {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || len(s) > maxDraftSourceLen {
			continue
		}
		parts = append(parts, escape(s))
		if len(parts) == maxDraftSources {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return truncate("Sources: "+strings.Join(parts, ", "), maxSectionText)
}

// draftInitialValue is a draft as a one-line reply box's starting text:
// the box sends on Enter, so the draft's line breaks become spaces.
func draftInitialValue(d *draftView) string {
	return truncate(strings.Join(strings.Fields(d.Text), " "), 3000)
}

// renderDraft builds the input_suggested message for channel: a thread
// reply under the question's message when the channel posted it, else the
// question with the draft on its own. ok is false when there is nothing
// to post: the request is answered, has no draft, the draft was already
// shown, or nobody may act on it here.
func (c *Channel) renderDraft(ctx context.Context, n hub.Notification, channel string) (message, bool) {
	members := c.actions()
	if members == nil || !c.interactive() {
		return message{}, false
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return message{}, false
	}
	rc, ok := fetchContext(ctx, members, ref, n.Identifier)
	if !ok || !rc.pending(kindReply, n.RunID) {
		return message{}, false
	}
	d := usableDraft(rc)
	if d == nil {
		return message{}, false
	}
	key := requestKey(ref.Project, ref.Key(), n.Identifier, rc.Run.RunID)
	known, have := c.requestRefOf(key)
	if have && known.drafted && known.channel == channel {
		return message{}, false // already shown here
	}
	box, ok := c.replyBox(ref, n.Identifier, rc.Run.RunID, "Send this answer (edit it first if you like)", draftInitialValue(d))
	if !ok {
		return message{}, false
	}
	msg := message{Text: n.Identifier + " has a drafted answer", request: key, draft: true, drafted: true}
	if have && known.channel == channel && known.question != "" {
		msg.ThreadTS = known.question
	} else {
		head := "*" + escape(n.Identifier+" has a drafted answer") + "*"
		if n.Project != "" {
			head += "\n" + escape(n.Project)
		}
		msg.Blocks = append(msg.Blocks, section(head),
			section(">"+strings.ReplaceAll(escape(truncate(rc.Run.PendingInput, maxSectionText)), "\n", "\n>")))
	}
	msg.Blocks = append(msg.Blocks, draftBlocks(d)...)
	msg.Blocks = append(msg.Blocks, box, c.linkBlock(n.URL))
	return msg, true
}

// replyBox is a signed reply box for a pending question, opening with
// initial (empty for a box to write in). ok is false when the value cannot
// be signed or carried.
func (c *Channel) replyBox(ref hub.MemberRef, identifier, runID, label, initial string) (block, bool) {
	value, err := c.sign(action{
		Kind: kindReply, Project: ref.Project, MemberKey: ref.Key(), Identifier: identifier,
		RunID: runID, Expires: c.now().Add(c.cfg.ActionTTL),
	})
	if err != nil || len(value) > maxBlockID {
		return nil, false // too long to carry: answer in the dashboard
	}
	element := block{
		"type": "plain_text_input", "action_id": actionReply, "max_length": 3000,
		"dispatch_action_config": block{"trigger_actions_on": []string{"on_enter_pressed"}},
		"placeholder":            plain("Type the answer and press Enter"),
	}
	if initial != "" {
		element["initial_value"] = initial
	}
	return block{
		"type": "input", "block_id": value, "dispatch_action": true, "optional": false,
		"label": plain(label), "element": element,
	}, true
}

// markOthersDone marks a request's messages answered (all but
// answeredTS, the one already updated: the question when the draft's box
// answered, and the other way round), then forgets the request.
func (c *Channel) markOthersDone(ctx context.Context, key, answeredTS string, msg message) {
	r, ok := c.requestRefOf(key)
	if !ok {
		return
	}
	c.forgetRequest(key)
	for _, ts := range []string{r.question, r.draft} {
		if ts == "" || ts == answeredTS {
			continue
		}
		if err := c.updateMessage(ctx, r.channelID, ts, msg); err != nil {
			c.log.Debug("hub: slack: could not update the request's other message", "error", err)
		}
	}
}
