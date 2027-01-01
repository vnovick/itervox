package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/hub"
)

// Rendering and delivery of notifications (hub.Channel.Send).

// Block Kit action IDs this channel answers.
const (
	actionReply   = "itervox_reply"
	actionApprove = "itervox_approve"
	actionReject  = "itervox_reject"
	actionOpen    = "itervox_open"
	actionStop    = "itervox_stop"
	// actionPlanReply is a plan's reply box (#409, plan.go).
	actionPlanReply = "itervox_plan_reply"
)

// Slack limits the rendering respects (lengths in characters, as Slack
// counts them).
const (
	maxSectionText = 2900 // a section's text is capped at 3000
	maxBlockID     = 255
	maxDigestLines = 40
)

type block = map[string]any

// message is a Slack message: fallback text plus blocks.
type message struct {
	Text   string
	Blocks []block
	// ThreadTS posts the message as a reply in that thread; Broadcast
	// also sends the reply to the channel (reply_broadcast).
	ThreadTS  string
	Broadcast bool
	// request names the waiting request the message carries a reply box
	// for (requestKey; "" for anything else): Send remembers where it was
	// posted. draft marks the draft's own message, drafted a message that
	// shows a drafted answer, and digest is the question's (questionDigest).
	request string
	draft   bool
	drafted bool
	digest  string
	// plan names the plan questions the message shows (plan.go): Send
	// remembers where it was posted.
	plan *planRef
}

// runContext is the part of a member's GET /api/v1/issues/{id}/context
// the channel reads.
type runContext struct {
	Run *struct {
		RunID           string `json:"runId"`
		Live            bool   `json:"live"`
		PendingInput    string `json:"pendingInput"`
		PendingApproval bool   `json:"pendingApproval"`
		// PendingRunID is the run that asked the pending request; RunID
		// can be a later run (an input_required helper that ran since).
		PendingRunID string `json:"pendingRunId"`
		// PendingReasons say why a held push needs a person (one line
		// each, file and line), guardrails.lanes.
		PendingReasons []string `json:"pendingReasons"`
		// Suggestion is the question's drafted answer (suggest_input).
		Suggestion *draftView `json:"suggestion"`
	} `json:"run"`
}

// fetchContext reads the member's run context of identifier; ok is false
// when the member has none (404) or could not be asked.
func fetchContext(ctx context.Context, members hub.MemberActions, ref hub.MemberRef, identifier string) (runContext, bool) {
	rc, _, err := fetchContextStatus(ctx, members, ref, identifier)
	return rc, err == nil && rc.Run != nil
}

// errNoAnswer is a run context the member could not be asked for.
var errNoAnswer = errors.New("slack: the project did not answer")

// fetchContextStatus is fetchContext that tells "the member has no such
// run context" (nil error, rc.Run nil) from "the member could not be
// asked" (errNoAnswer, wrapping the call's own error or the answer's parse
// error when there is one).
func fetchContextStatus(ctx context.Context, members hub.MemberActions, ref hub.MemberRef, identifier string) (runContext, int, error) {
	status, body, err := members.Call(ctx, ref, http.MethodGet, "/api/v1/issues/"+url.PathEscape(identifier)+"/context", nil)
	var rc runContext
	switch {
	case err != nil:
		return runContext{}, 0, fmt.Errorf("%w: %w", errNoAnswer, err)
	case status == http.StatusNotFound:
		return runContext{}, status, nil
	case status != http.StatusOK:
		return runContext{}, status, errNoAnswer
	}
	if err := json.Unmarshal(body, &rc); err != nil {
		return runContext{}, status, fmt.Errorf("%w: unreadable run context: %w", errNoAnswer, err)
	}
	return rc, status, nil
}

// retryable reports whether a run context read that failed may succeed
// when tried again: the member was not reached, or answered a server
// error. A call the hub refused (hub.ErrMemberActionRefused: no route
// table, an unauthenticated member), a refusal the member answered (a 4xx)
// and an answer that does not parse are not.
func retryable(status int, err error) bool {
	switch {
	case errors.Is(err, hub.ErrMemberActionRefused):
		return false
	case status == 0:
		return true
	}
	return status >= http.StatusInternalServerError || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
}

// pending reports whether the run context still waits on the request a
// signed action was issued for: one of that kind, asked by runID.
func (rc runContext) pending(kind, runID string) bool {
	if rc.Run == nil || rc.Run.PendingInput == "" || rc.Run.PendingApproval != (kind == kindApproval) {
		return false
	}
	return runID == "" || rc.requestRun() == runID
}

// liveRun is the ID of the context's live run; "" when no run is live.
func (rc runContext) liveRun() string {
	if rc.Run == nil || !rc.Run.Live {
		return ""
	}
	return rc.Run.RunID
}

// requestRun is the run the pending request belongs to, which a reply box
// or a decision is signed for: the run that asked, or — from a member that
// does not name it — the run context's own run.
func (rc runContext) requestRun() string {
	return cmp.Or(rc.Run.PendingRunID, rc.Run.RunID)
}

// Send implements hub.Channel: one chat.postMessage per destination
// channel. A digest is one message. An error the Web API calls permanent
// (a missing channel, a revoked token) is logged and the notification
// dropped; any other error is returned so the hub retries it. So is a
// drafted answer whose question the member could not be asked about
// (renderDraft).
func (c *Channel) Send(ctx context.Context, n hub.Notification) error {
	groups := c.destinations(n)
	if len(groups) == 0 {
		c.log.Debug("hub: slack: no channel set for the project; notification not sent", "project", n.Project, "kind", n.Kind)
		return nil
	}
	for _, g := range groups {
		if g.n.Kind == hub.KindPlanAnswered { // marks earlier posts; posts nothing
			if err := c.closePlanPosts(ctx, g.n); err != nil {
				return err
			}
			continue
		}
		if g.n.Kind == hub.KindInputSuggested && c.personal() {
			if err := c.sendPersonalDraft(ctx, g.n, g.channel); err != nil {
				return err
			}
			continue
		}
		msg, ok, err := c.render(ctx, g.n, g.channel)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := c.post(ctx, g.n, g.channel, msg); err != nil {
			return err
		}
	}
	return nil
}

// post sends msg to channel and remembers a request's message. A Web API
// error a retry cannot fix is logged and the message dropped (nil); any
// other error is returned for the hub to retry. With thread_per_issue a
// notification about an issue goes to the issue's thread (postInThread).
func (c *Channel) post(ctx context.Context, n hub.Notification, channel string, msg message) error {
	if c.threads != nil && threaded(n) {
		return c.postInThread(ctx, n, channel, msg)
	}
	posted, err := c.postMessage(ctx, channel, msg)
	if err != nil {
		return c.postFailed(n, channel, err)
	}
	c.remember(channel, msg, posted)
	return nil
}

// postFailed is post's answer to a failed chat.postMessage: nil (logged,
// dropped) for an error a retry cannot fix, else err for the hub to retry.
func (c *Channel) postFailed(n hub.Notification, channel string, err error) error {
	if permanent(err) {
		c.log.Warn("hub: slack: notification dropped", "project", n.Project, "kind", n.Kind, "channel", channel, "error", err)
		return nil
	}
	return err
}

// threaded reports whether n belongs in its issue's thread: a notification
// about one issue. A digest (or a test) stays top-level.
func threaded(n hub.Notification) bool {
	return n.Kind != hub.NotificationDigest && n.Kind != hub.NotificationTest && n.Project != "" && n.Identifier != ""
}

// postInThread posts msg in its issue's thread in channel (#376): a reply
// under the stored thread (or the thread msg already names: a draft under
// its question), else the message itself starts the thread and its ts is
// stored. A thread Slack no longer has is replaced by a new one, so the
// post is never lost. Posts about one issue are serialized, so two at once
// start one thread.
func (c *Channel) postInThread(ctx context.Context, n hub.Notification, channel string, msg message) error {
	entry := threadEntry{Channel: channel, Project: n.Project, Issue: n.Identifier}
	if members := c.actions(); members != nil {
		if ref, ok := members.Member(n.Project); ok {
			entry.Member = ref.Key()
		}
	}
	unlock := c.threads.lock(entry.key())
	defer unlock()
	parent := cmp.Or(c.threads.get(entry.key()), msg.ThreadTS)
	if parent != "" {
		reply := msg
		reply.ThreadTS, reply.Broadcast = parent, slices.Contains(c.cfg.ReplyBroadcast, n.Kind)
		posted, err := c.postMessage(ctx, channel, reply)
		switch {
		case err == nil:
			entry.TS, entry.ChannelID = parent, cmp.Or(posted.Channel, channel)
			c.threads.put(entry)
			c.remember(channel, reply, posted)
			return nil
		case !threadGone(err):
			return c.postFailed(n, channel, err)
		}
		c.log.Info("hub: slack: the issue's thread is gone; starting a new one",
			"project", n.Project, "issue", n.Identifier, "channel", channel, "error", err)
	}
	msg.ThreadTS, msg.Broadcast = "", false
	posted, err := c.postMessage(ctx, channel, msg)
	if err != nil {
		return c.postFailed(n, channel, err)
	}
	if posted.TS != "" {
		entry.TS, entry.ChannelID = posted.TS, cmp.Or(posted.Channel, channel)
		c.threads.put(entry)
	}
	c.remember(channel, msg, posted)
	return nil
}

type destination struct {
	channel string
	n       hub.Notification
}

// destinations splits n by Slack channel: one message per channel, a
// digest's items grouped by their project's channel.
func (c *Channel) destinations(n hub.Notification) []destination {
	if n.Kind != hub.NotificationDigest {
		ch := c.channelFor(n.Project)
		if ch == "" {
			return nil
		}
		return []destination{{channel: ch, n: n}}
	}
	var out []destination
	index := map[string]int{}
	for _, it := range n.Items {
		ch := c.channelFor(it.Project)
		if ch == "" {
			continue
		}
		i, ok := index[ch]
		if !ok {
			i = len(out)
			index[ch] = i
			d := n
			d.Items = nil
			out = append(out, destination{channel: ch, n: d})
		}
		out[i].n.Items = append(out[i].n.Items, it)
	}
	for i := range out {
		out[i].n.Title = fmt.Sprintf("%d updates", len(out[i].n.Items))
	}
	return out
}

// render builds the message of n for channel. An input request or
// guardrail approval gets its question and, when someone may act and the
// request is still pending, a signed reply box or Approve/Reject buttons;
// a drafted answer is a reply in the question's thread (renderDraft), and
// nothing when it cannot be shown (ok false) or an error the hub retries
// when the member could not be asked; anything else (or a request that
// cannot be confirmed) is a plain alert with a dashboard link.
func (c *Channel) render(ctx context.Context, n hub.Notification, channel string) (message, bool, error) {
	switch n.Kind {
	case hub.NotificationDigest:
		return c.renderDigest(n), true, nil
	case hub.KindInputSuggested:
		return c.renderDraft(ctx, n, channel)
	case hub.KindPlanQuestions:
		return c.renderPlanQuestions(ctx, n), true, nil
	}
	msg := message{Text: n.Title}
	head := "*" + escape(n.Title) + "*"
	if n.Project != "" {
		head += "\n" + escape(n.Project)
	}
	msg.Blocks = append(msg.Blocks, section(head))
	if n.Kind == hub.KindNeedsPerson && n.Mention != "" { // #387: whom the item's kind is for
		msg.Blocks = append(msg.Blocks, section(mentionText(n.Mention)))
	}
	mentionAt := len(msg.Blocks)
	link := n.URL
	var known *runContext
	if n.Kind == hub.KindInputRequired || n.Kind == hub.KindGuardrailApproval {
		req := c.requestBlocks(ctx, n)
		msg.Blocks = append(msg.Blocks, req.blocks...)
		msg.request, msg.drafted, msg.digest = req.key, req.drafted, req.digest
		if req.lanes {
			link = lanesLink(link)
		}
		known = req.run
	}
	if stop, ok := c.stopBlock(ctx, n, known); ok {
		msg.Blocks = append(msg.Blocks, stop)
	}
	msg.Blocks = append(msg.Blocks, c.linkBlock(link))
	question := ""
	if known != nil {
		question = known.Run.PendingInput
	}
	if who, ok := c.mentionBlock(n.Kind, question); ok { // #376: under the title
		msg.Blocks = slices.Insert(msg.Blocks, mentionAt, who)
	}
	return msg, true, nil
}

// lanesLink is an issue's dashboard link opened on its Lanes view (the
// Changes tab's diagram of a held push): `lanes=1` next to `issue=`.
func lanesLink(link string) string {
	if !strings.Contains(link, "?issue=") {
		return link
	}
	return link + "&lanes=1"
}

// reasonsBlock lists why a held push needs a person (guardrails.lanes).
func reasonsBlock(reasons []string) block {
	lines := make([]string, 0, len(reasons))
	for _, r := range reasons {
		lines = append(lines, "• "+escape(r))
	}
	return section(truncate("*Why this needs a person*\n"+strings.Join(lines, "\n"), maxSectionText))
}

// requestView is a request's question and controls (requestBlocks).
type requestView struct {
	blocks []block
	// lanes marks a held push with reasons (its link opens the Lanes view).
	lanes bool
	// key names the request when the message carries a reply box,
	// drafted marks a box that opens with the drafted answer, and digest
	// is the question's (questionDigest).
	key     string
	drafted bool
	digest  string
	// run is the run context the request was read from (nil when the
	// member was not asked or did not answer), so the Stop button
	// (stopBlock) does not ask again.
	run *runContext
}

// requestBlocks are the question and controls of an input request or a
// guardrail approval; none when the member cannot confirm it is pending.
// A question whose drafted answer is already there (a retry after Slack
// was unreachable, say) gets it in its reply box, except with drafts:
// personal, where the draft goes to people's own boxes (personal.go).
func (c *Channel) requestBlocks(ctx context.Context, n hub.Notification) requestView {
	var out requestView
	members := c.actions()
	if members == nil {
		return out
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return out
	}
	kind := kindReply
	if n.Kind == hub.KindGuardrailApproval {
		kind = kindApproval
	}
	rc, ok := fetchContext(ctx, members, ref, n.Identifier)
	if ok {
		out.run = &rc
	}
	if !ok || !rc.pending(kind, n.RunID) {
		return out
	}
	out.blocks = []block{section(">" + strings.ReplaceAll(escape(truncate(rc.Run.PendingInput, maxSectionText)), "\n", "\n>"))}
	if out.lanes = kind == kindApproval && len(rc.Run.PendingReasons) > 0; out.lanes {
		out.blocks = append(out.blocks, reasonsBlock(rc.Run.PendingReasons))
	}
	if !c.interactive() {
		return out
	}
	if kind == kindApproval {
		value, err := c.sign(action{
			Kind: kind, Project: ref.Project, MemberKey: ref.Key(), Identifier: n.Identifier,
			RunID: rc.requestRun(), Expires: c.now().Add(c.cfg.ActionTTL),
		})
		if err != nil {
			return out
		}
		out.blocks = append(out.blocks, block{"type": "actions", "elements": []block{
			button(actionApprove, "Approve", value, "primary"),
			button(actionReject, "Reject", value, "danger"),
		}})
		return out
	}
	label, initial := "Reply", ""
	if d := usableDraft(rc); d != nil && !c.personal() {
		out.blocks = append(out.blocks, draftBlocks(d)...)
		label, initial, out.drafted = "Send this answer (edit it first if you like)", draftInitialValue(d), true
	}
	box, ok := c.replyBox(ref, n.Identifier, rc.requestRun(), label, initial)
	if !ok {
		return out
	}
	out.blocks = append(out.blocks, box)
	out.key = requestKey(ref.Project, ref.Key(), n.Identifier, rc.requestRun())
	out.digest = questionDigest(rc.Run.PendingInput)
	return out
}

// stopKinds are the notifications about an issue whose agent may still be
// running: they get a Stop button while the member reports a live run
// (#375). A failed run, a merged PR, a halt or a stop has no agent left to
// stop; a digest has no single issue.
var stopKinds = map[string]bool{hub.KindInputRequired: true, hub.KindGuardrailApproval: true, hub.KindNeedsPerson: true}

// stopBlock is the Stop button of a post about a running agent (#375): a
// signed value bound to the project, member, issue and the live run, so a
// click stops that run only (stopButton), the same way /itervox stop does.
// known is the run context already read for the post (nil: ask the
// member). None when nobody may act, the kind has no agent to stop, or
// the member reports no live run.
func (c *Channel) stopBlock(ctx context.Context, n hub.Notification, known *runContext) (block, bool) {
	if !c.interactive() || !stopKinds[n.Kind] || n.Identifier == "" {
		return nil, false
	}
	members := c.actions()
	if members == nil {
		return nil, false
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return nil, false
	}
	var rc runContext
	if known != nil {
		rc = *known
	} else {
		var status int
		var err error
		if rc, status, err = fetchContextStatus(ctx, members, ref, n.Identifier); err != nil {
			c.log.Warn("hub: slack: post sent without its Stop button: the issue's run could not be read",
				"project", n.Project, "issue", n.Identifier, "status", status, "error", err)
			return nil, false
		}
	}
	runID := rc.liveRun()
	if runID == "" {
		return nil, false
	}
	value, err := c.sign(action{
		Kind: kindStop, Project: ref.Project, MemberKey: ref.Key(), Identifier: n.Identifier,
		RunID: runID, Expires: c.now().Add(c.cfg.ActionTTL),
	})
	if err != nil {
		c.log.Warn("hub: slack: post sent without its Stop button: it could not be signed",
			"project", n.Project, "issue", n.Identifier, "error", err)
		return nil, false
	}
	stop := button(actionStop, "Stop", value, "danger")
	stop["confirm"] = block{
		"title":   plain("Stop " + truncate(n.Identifier, 60) + "?"),
		"text":    plain("Stops this issue's agent now. The issue stays paused until someone resumes it; its workspace and branch are kept."),
		"confirm": plain("Stop"),
		"deny":    plain("Cancel"),
		"style":   "danger",
	}
	return block{"type": "actions", "elements": []block{stop}}, true
}

// renderDigest renders a digest as one message: a line per item.
func (c *Channel) renderDigest(n hub.Notification) message {
	var lines []string
	for i, it := range n.Items {
		if i == maxDigestLines {
			lines = append(lines, fmt.Sprintf("…and %d more", len(n.Items)-maxDigestLines))
			break
		}
		line := "• " + escape(it.Title)
		if it.Project != "" {
			line += " (" + escape(it.Project) + ")"
		}
		lines = append(lines, line)
	}
	link := n.URL
	if projects := digestProjects(n.Items); len(projects) == 1 {
		link = "/hub/p/" + url.PathEscape(projects[0]) + "/"
	} else if link == "" {
		link = "/hub/"
	}
	return message{
		Text: n.Title,
		Blocks: []block{
			section("*" + escape(n.Title) + "*"),
			section(truncate(strings.Join(lines, "\n"), maxSectionText)),
			c.linkBlock(link),
		},
	}
}

func digestProjects(items []hub.Notification) []string {
	var out []string
	seen := map[string]bool{}
	for _, it := range items {
		if !seen[it.Project] {
			seen[it.Project] = true
			out = append(out, it.Project)
		}
	}
	return out
}

// linkBlock is the "Open in dashboard" link.
func (c *Channel) linkBlock(link string) block {
	if link == "" {
		link = "/hub/"
	}
	if m := c.actions(); m != nil {
		link = m.AbsoluteURL(link)
	}
	if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") {
		return block{"type": "actions", "elements": []block{
			{"type": "button", "action_id": actionOpen, "text": plain("Open in dashboard"), "url": link},
		}}
	}
	return block{"type": "context", "elements": []block{{"type": "mrkdwn", "text": "Dashboard: " + escape(link)}}}
}

func section(text string) block {
	return block{"type": "section", "text": block{"type": "mrkdwn", "text": text}}
}

func plain(text string) block { return block{"type": "plain_text", "text": text} }

func button(id, text, value, style string) block {
	return block{"type": "button", "action_id": id, "text": plain(text), "value": value, "style": style}
}

// escape makes text safe for mrkdwn: Slack's control characters only.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// truncate cuts s to at most n characters, as Slack counts its text
// limits, ending a cut text with "…".
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	kept := 0
	for i := range s {
		if kept == n-1 {
			return s[:i] + "…"
		}
		kept++
	}
	return s
}
