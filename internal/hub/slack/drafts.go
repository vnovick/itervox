package slack

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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

// Draft bounds, in characters. MaxReplyChars is a reply box's max_length
// (Slack counts it in characters); MaxDraftSources and MaxDraftSourceChars
// bound the sources line. They are suggest_input's own bounds
// (orchestrator.MaxSuggestionRunes, MaxSuggestionSources and
// MaxSuggestionSourceRunes, which this package cannot import; pinned by
// cmd/itervox's TestSlackDraftBoundsMatchSuggestInput), so every draft the
// daemon accepts is offered whole.
const (
	MaxReplyChars       = 3000
	MaxDraftSources     = 8
	MaxDraftSourceChars = 300
)

// maxRequestRefs bounds the requests whose messages are remembered.
const maxRequestRefs = 500

// requestRef is where one waiting request's messages are: the question's
// and, once posted, the draft's thread reply. drafted records that a draft
// was shown (in the thread, in the question's own box, or in people's own
// boxes), so it is shown once. The ref also binds the question's thread to
// the request for a thread answer (thread.go): channelID is the channel
// Slack posted in (a DM's D… when the destination is a user ID) and digest
// the question it was posted for. thread is the thread the question is
// in: its own ts, or with thread_per_issue the issue's thread (#376).
type requestRef struct {
	channel   string
	channelID string
	question  string
	thread    string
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
	if m.plan != nil {
		c.rememberPlan(channel, m, posted)
		return
	}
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
		r.question, r.digest, r.thread = posted.TS, m.digest, cmp.Or(m.ThreadTS, posted.TS)
		c.supersedeLocked(m.request, r)
	}
	r.drafted = r.drafted || m.drafted || m.draft
	r.expires = now.Add(c.cfg.ActionTTL)
	if _, known := c.refs[m.request]; !known && len(c.refs) >= maxRequestRefs {
		c.evictOldestLocked()
	}
	c.refs[m.request] = r
}

// supersedeLocked forgets the earlier questions of key's issue in r's
// thread (#376: with thread_per_issue an issue's questions share one
// thread): a member waits on one question per issue, so the new one
// replaces them, and a thread message never answers an older one. c.mu is
// held.
func (c *Channel) supersedeLocked(key string, r requestRef) {
	project, member, identifier, _ := splitRequestKey(key)
	for k, o := range c.refs {
		if k == key || o.channelID != r.channelID || o.thread != r.thread {
			continue
		}
		if p, m, id, _ := splitRequestKey(k); p == project && m == member && id == identifier {
			delete(c.refs, k)
		}
	}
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
// (never an approval) that is still pending and has a non-empty draft that
// fits a reply box. A longer draft (suggest_input never accepts one) is
// not offered rather than cut, so Enter never sends part of a draft.
func usableDraft(rc runContext) *draftView {
	if rc.Run == nil || rc.Run.PendingApproval || rc.Run.PendingInput == "" || rc.Run.Suggestion == nil {
		return nil
	}
	if v := draftInitialValue(rc.Run.Suggestion); v == "" || utf8.RuneCountInString(v) > MaxReplyChars {
		return nil
	}
	return rc.Run.Suggestion
}

// draftBlocks are a draft's text, who drafted it and its sources (the
// reply box is added by the caller). The text is shown whole, as the box
// sends it, never cut: escaped, the longest draft is longer than one
// section holds, so it goes on in as many sections as it needs.
func draftBlocks(d *draftView) []block {
	head := "*Suggested answer*"
	if d.DraftedBy != "" {
		head += " (drafted by " + escape(truncate(d.DraftedBy, 80)) + ")"
	}
	var blocks []block
	for _, text := range sectionTexts(head+"\n", escape(d.Text)) {
		blocks = append(blocks, section(text))
	}
	if src := sourcesLine(d.Sources); src != "" {
		blocks = append(blocks, block{"type": "context", "elements": []block{{"type": "mrkdwn", "text": src}}})
	}
	return blocks
}

// sectionTexts lays escaped text out after head in section texts of at
// most maxSectionText characters each. Nothing is dropped: joined, they
// are head and text (sectionCut says where text is cut).
func sectionTexts(head, text string) []string {
	var out []string
	room := maxSectionText - utf8.RuneCountInString(head)
	for utf8.RuneCountInString(text) > room {
		cut := sectionCut(text, room)
		out = append(out, head+text[:cut])
		head, text, room = "", text[cut:], maxSectionText
	}
	return append(out, head+text)
}

// sectionCut is the byte index at which to cut escaped text, longer than n
// characters: the part before it holds at most n characters, ends between
// two characters and outside an &amp;, &lt; or &gt; entity (it holds more
// only when n is shorter than the entity text starts with), and ends after
// a line break, else a space, when one falls in its latter half.
func sectionCut(text string, n int) int {
	end, kept := len(text), 0
	for i := range text {
		if kept == max(n, 1) {
			end = i
			break
		}
		kept++
	}
	// escape made every & an entity's start: never end inside one.
	if amp := strings.LastIndexByte(text[:end], '&'); amp >= 0 && !strings.Contains(text[amp:end], ";") {
		if amp > 0 {
			end = amp
		} else if semi := strings.IndexByte(text, ';'); semi >= 0 {
			end = semi + 1
		}
	}
	for _, sep := range []byte{'\n', ' '} {
		if i := strings.LastIndexByte(text[:end], sep); i >= 0 && i+1 > end/2 {
			return i + 1
		}
	}
	return end
}

// sourcesLine lists a draft's sources as plain mrkdwn text.
func sourcesLine(sources []string) string {
	var parts []string
	for _, s := range sources {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || utf8.RuneCountInString(s) > MaxDraftSourceChars {
			continue
		}
		parts = append(parts, escape(s))
		if len(parts) == MaxDraftSources {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return truncate("Sources: "+strings.Join(parts, ", "), maxSectionText)
}

// draftInitialValue is a draft as a one-line reply box's starting text:
// the box sends on Enter, so the draft's line breaks become spaces. It is
// never cut: usableDraft offers no draft longer than the box.
func draftInitialValue(d *draftView) string {
	return strings.Join(strings.Fields(d.Text), " ")
}

// renderDraft builds the input_suggested message for channel: a thread
// reply under the question's message when the channel posted it, else the
// question with the draft on its own. ok is false when there is nothing
// to post: the request is answered, has no draft, the draft was already
// shown, or nobody may act on it here. The error is set when the member
// could not be asked about the question (unreachable, a server error), so
// the hub sends the draft again; a read a retry cannot fix is logged and
// dropped instead, since the hub's retry would hold every later Slack
// notification behind it.
func (c *Channel) renderDraft(ctx context.Context, n hub.Notification, channel string) (message, bool, error) {
	members := c.actions()
	if members == nil || !c.interactive() {
		return message{}, false, nil
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return message{}, false, nil
	}
	rc, status, err := fetchContextStatus(ctx, members, ref, n.Identifier)
	switch {
	case err != nil && retryable(status, err):
		return message{}, false, fmt.Errorf("slack: drafted answer of %s (%s) not posted: %w", n.Identifier, n.Project, err)
	case err != nil:
		c.log.Warn("hub: slack: drafted answer not posted: its question could not be read",
			"project", n.Project, "issue", n.Identifier, "status", status, "error", err)
		return message{}, false, nil
	case !rc.pending(kindReply, n.RunID):
		return message{}, false, nil
	}
	d := usableDraft(rc)
	if d == nil {
		return message{}, false, nil
	}
	key := requestKey(ref.Project, ref.Key(), n.Identifier, rc.requestRun())
	known, have := c.requestRefOf(key)
	if have && known.drafted && known.channel == channel {
		return message{}, false, nil // already shown here
	}
	box, ok := c.replyBox(ref, n.Identifier, rc.requestRun(), "Send this answer (edit it first if you like)", draftInitialValue(d))
	if !ok {
		return message{}, false, nil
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
	if who, ok := c.mentionBlock(n.Kind, rc.Run.PendingInput); ok { // #376
		msg.Blocks = append(msg.Blocks, who)
	}
	msg.Blocks = append(msg.Blocks, draftBlocks(d)...)
	msg.Blocks = append(msg.Blocks, box, c.linkBlock(n.URL))
	return msg, true, nil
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
		"type": "plain_text_input", "action_id": actionReply, "max_length": MaxReplyChars,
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
			project, _, identifier, _ := splitRequestKey(key)
			c.log.Warn("hub: slack: could not mark the request's other message answered",
				"project", project, "issue", identifier, "error", err)
		}
	}
}
