package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/hub"
	"github.com/vnovick/itervox/internal/planreply"
)

// Plan questions in Slack (#409). A plan_questions notification posts the
// draft's open questions, read from the member's GET .../plan: numbered,
// options lettered, the planner's pick marked, with a reply box signed for
// the plan's revision (kindPlan). A reply is read by planreply ("Q1: B",
// "Q2: other — …", every other line a message) and sent to the member's
// POST .../plan/continue with that revision and via "slack": the path the
// dashboard's answers take. It never approves: approving a plan stays on
// its Plan tab. The checks are a reply box's: an allow-listed user, a
// value this hub signed, the same member, a first use, and a plan that
// still asks that revision's questions.

// planDraftStatus is a finished draft's status (issueplan.StatusDraft).
const planDraftStatus = "draft"

// Answers to a plan reply that could not be sent.
const (
	msgPlanMovedOn = "This plan has moved on: its questions were answered, or it was approved or discarded. Open the dashboard to see it."
	msgPlanHint    = "Separate answers with ;  as in  Q1: B; Q2: other — your own words. Anything else goes to the planner as a message. Press Enter to send."
)

// planView is the part of a member's GET /api/v1/issues/{id}/plan the
// channel reads.
type planView struct {
	Revision  int                  `json:"revision"`
	Status    string               `json:"status"`
	Questions []planreply.Question `json:"questions"`
}

// asks reports whether the plan still waits on answers to its questions,
// those of revision when it is not 0.
func (p planView) asks(revision int) bool {
	return p.Status == planDraftStatus && len(p.Questions) > 0 && (revision == 0 || p.Revision == revision)
}

// fetchPlan reads the member's plan of identifier. A plan the member does
// not have is a nil error and an empty view; err is errNoAnswer (wrapped)
// when the member could not be asked.
func fetchPlan(ctx context.Context, members hub.MemberActions, ref hub.MemberRef, identifier string) (planView, int, error) {
	status, body, err := members.Call(ctx, ref, http.MethodGet, "/api/v1/issues/"+url.PathEscape(identifier)+"/plan", nil)
	var p planView
	switch {
	case err != nil:
		return planView{}, 0, fmt.Errorf("%w: %w", errNoAnswer, err)
	case status == http.StatusNotFound:
		return planView{}, status, nil
	case status != http.StatusOK:
		return planView{}, status, errNoAnswer
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return planView{}, status, fmt.Errorf("%w: unreadable plan: %w", errNoAnswer, err)
	}
	return p, status, nil
}

// renderPlanQuestions is a plan_questions post: the title, the questions
// when the member's plan still asks them, a reply box when someone may
// answer, and the dashboard link. A plan that no longer asks (answered
// meanwhile) or a member that does not answer leaves a plain alert. A post
// with questions is remembered (message.plan), so a thread message can
// answer it and plan_answered can mark it.
func (c *Channel) renderPlanQuestions(ctx context.Context, n hub.Notification) message {
	head := "*" + escape(n.Title) + "*"
	if n.Project != "" {
		head += "\n" + escape(n.Project)
	}
	msg := message{Text: n.Title, Blocks: []block{section(head)}}
	if members := c.actions(); members != nil {
		if ref, ok := members.Member(n.Project); ok {
			p, status, err := fetchPlan(ctx, members, ref, n.Identifier)
			switch {
			case err != nil:
				c.log.Warn("hub: slack: plan questions posted without them: the plan could not be read",
					"project", n.Project, "issue", n.Identifier, "status", status, "error", err)
			case p.asks(0):
				text := planreply.Render("", p.Questions, planreply.Slack)
				msg.Blocks = append(msg.Blocks, section(escape(truncate(text, maxSectionText))))
				if box, ok := c.planReplyBox(ref, n.Identifier, p.Revision); ok {
					msg.Blocks = append(msg.Blocks, box)
				}
				msg.plan = &planRef{project: ref.Project, memberKey: ref.Key(), identifier: n.Identifier, revision: p.Revision}
			}
		}
	}
	msg.Blocks = append(msg.Blocks, c.linkBlock(n.URL))
	return msg
}

// planReplyBox is a reply box signed for revision of identifier's plan;
// ok is false when nobody may answer or the value cannot be carried.
func (c *Channel) planReplyBox(ref hub.MemberRef, identifier string, revision int) (block, bool) {
	if !c.interactive() {
		return nil, false
	}
	value, err := c.sign(action{
		Kind: kindPlan, Project: ref.Project, MemberKey: ref.Key(), Identifier: identifier,
		RunID: strconv.Itoa(revision), Expires: c.now().Add(c.cfg.ActionTTL),
	})
	if err != nil || len(value) > maxBlockID {
		return nil, false // too long to carry: answer in the dashboard
	}
	return block{
		"type": "input", "block_id": value, "dispatch_action": true, "optional": false,
		"label": plain("Answer the planner"),
		"hint":  plain(truncate(msgPlanHint, 150)),
		"element": block{
			"type": "plain_text_input", "action_id": actionPlanReply, "max_length": MaxReplyChars,
			"dispatch_action_config": block{"trigger_actions_on": []string{"on_enter_pressed"}},
			"placeholder":            plain("Q1: B; Q2: other — your own words"),
		},
	}, true
}

// planContinueBody is the member's plan/continue body: the answers, the
// message, the revision they answer and where they were written.
type planContinueBody struct {
	Answers  map[string]string `json:"answers,omitempty"`
	Message  string            `json:"message,omitempty"`
	Revision int               `json:"revision"`
	Via      string            `json:"via"`
}

// planSend is how sending answers to a plan ended (sendPlanAnswers).
type planSend int

const (
	planSent      planSend = iota // the member took them
	planMovedOn                   // the plan no longer asks that revision's questions
	planUnreached                 // the member could not be asked
	planRefused                   // the member refused them (the status says why)
)

// sendPlanAnswers reads the member's plan of identifier and, while it
// still asks revision's questions, sends text (read by planreply) to its
// plan/continue with that revision and via "slack". It never approves.
func sendPlanAnswers(ctx context.Context, members hub.MemberActions, ref hub.MemberRef, identifier string, revision int, text string) (planSend, int, error) {
	plan, _, err := fetchPlan(ctx, members, ref, identifier)
	if err != nil {
		return planUnreached, 0, err
	}
	if !plan.asks(revision) {
		return planMovedOn, 0, nil
	}
	answers, message := planreply.Parse(plan.Questions, text)
	status, _, err := members.Call(ctx, ref, http.MethodPost,
		"/api/v1/issues/"+url.PathEscape(identifier)+"/plan/continue",
		planContinueBody{Answers: answers, Message: message, Revision: revision, Via: "slack"})
	switch {
	case err != nil:
		return planUnreached, 0, err
	case status == http.StatusAccepted:
		return planSent, status, nil
	case status == http.StatusConflict || status == http.StatusNotFound:
		return planMovedOn, status, nil // answered, approved or discarded meanwhile
	}
	return planRefused, status, nil
}

// planRefusedText answers a plan reply the member refused.
func planRefusedText(status int) string {
	return "The project refused the answer (HTTP " + http.StatusText(status) + "); open the dashboard."
}

// planReply sends one reply to a plan's questions.
func (c *Channel) planReply(ctx context.Context, p interactivePayload, value, text string) {
	const name = "plan_reply"
	user := p.User.ID
	a, members, ref, ok := c.admit(ctx, p, name, value, kindPlan)
	if !ok {
		return
	}
	revision, err := strconv.Atoi(a.RunID)
	if err != nil || revision < 1 {
		c.audit(user, a.Project, a.Identifier, name, outcomeBadValue)
		c.respond(ctx, p.ResponseURL, msgBadValue)
		return
	}
	if text == "" || utf8.RuneCountInString(text) > maxReplyChars {
		c.audit(user, a.Project, a.Identifier, name, outcomeInvalid)
		c.respond(ctx, p.ResponseURL, fmt.Sprintf("The reply must be between 1 and %d characters.", maxReplyChars))
		return
	}
	if !c.claim(value, a.Expires) {
		c.audit(user, a.Project, a.Identifier, name, outcomeHandled)
		c.respond(ctx, p.ResponseURL, msgPlanMovedOn)
		return
	}
	res, status, err := sendPlanAnswers(ctx, members, ref, a.Identifier, revision, text)
	switch res {
	case planSent:
		c.audit(user, a.Project, a.Identifier, name, outcomeOK)
		c.markDone(ctx, p, a, name, user)
		c.forgetPlanPostAt(cmp.Or(p.Container.ChannelID, p.Channel.ID), p.Container.MessageTS)
	case planMovedOn:
		c.audit(user, a.Project, a.Identifier, name, outcomeHandled)
		c.respond(ctx, p.ResponseURL, msgPlanMovedOn) // the claim stays: those questions are gone for good
	case planUnreached:
		c.release(value) // a daemon that did not answer may answer the next try
		c.log.Warn("hub: slack: the project did not take the plan answer", "project", a.Project, "issue", a.Identifier, "error", err)
		c.audit(user, a.Project, a.Identifier, name, outcomeFailed)
		c.respond(ctx, p.ResponseURL, refusedText(0))
	case planRefused:
		c.release(value)
		c.log.Warn("hub: slack: the project refused the plan answer", "project", a.Project, "issue", a.Identifier, "status", status)
		c.audit(user, a.Project, a.Identifier, name, outcomeRefused)
		c.respond(ctx, p.ResponseURL, planRefusedText(status))
	}
}

// planRef is where a plan's questions were posted: the post a reply box is
// on. It binds the post's thread to the plan for a thread answer
// (drafts: personal, planFromThread) and lets plan_answered mark the post
// when the questions close elsewhere (closePlanPosts). channelID is the
// channel Slack posted in, thread the thread the post is in (its own ts,
// or with thread_per_issue the issue's thread). It expires with the action
// TTL, like the reply box.
type planRef struct {
	project, memberKey, identifier string
	revision                       int
	channel, channelID             string
	post, thread                   string
	expires                        time.Time
}

// key names a plan post: the plan revision it asks and where it is.
func (r planRef) key() string {
	return strings.Join([]string{r.project, r.memberKey, r.identifier, strconv.Itoa(r.revision), r.channelID, r.post}, "\x00")
}

// sameIssue reports whether o is a post of r's issue on the same member.
func (r planRef) sameIssue(o planRef) bool {
	return r.project == o.project && r.memberKey == o.memberKey && r.identifier == o.identifier
}

// rememberPlan records where m's plan questions were posted to channel. A
// plan asks one set of questions at a time, so a newer post replaces the
// issue's earlier ones in the same thread, and a thread message never
// answers an older set. Bounded like the request refs.
func (c *Channel) rememberPlan(channel string, m message, posted postedMessage) {
	if posted.TS == "" {
		return
	}
	r := *m.plan
	r.channel, r.channelID = channel, cmp.Or(posted.Channel, channel)
	r.post, r.thread = posted.TS, cmp.Or(m.ThreadTS, posted.TS)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	r.expires = now.Add(c.cfg.ActionTTL)
	oldest := ""
	var at time.Time
	for k, o := range c.plans {
		switch {
		case now.After(o.expires), o.sameIssue(r) && o.channelID == r.channelID && o.thread == r.thread:
			delete(c.plans, k)
		case oldest == "" || o.expires.Before(at):
			oldest, at = k, o.expires
		}
	}
	if len(c.plans) >= maxRequestRefs {
		delete(c.plans, oldest)
	}
	c.plans[r.key()] = r
}

// planByThread finds the plan post in thread threadTS of channelID: posted
// as its parent, or (thread_per_issue) as a reply in the issue's thread. n
// is how many there are.
func (c *Channel) planByThread(channelID, threadTS string) (ref planRef, n int) {
	if channelID == "" || threadTS == "" {
		return planRef{}, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	best := ""
	for k, r := range c.plans {
		if (r.post == threadTS || r.thread == threadTS) && r.channelID == channelID && !now.After(r.expires) {
			n++
			if best == "" || k < best { // any one, stable
				best, ref = k, r
			}
		}
	}
	return ref, n
}

// planPostsOf returns the remembered posts of identifier's plan on the
// member memberKey of project.
func (c *Channel) planPostsOf(project, memberKey, identifier string) []planRef {
	want := planRef{project: project, memberKey: memberKey, identifier: identifier}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []planRef
	for _, r := range c.plans {
		if r.sameIssue(want) {
			out = append(out, r)
		}
	}
	return out
}

// forgetPlanPost drops a plan post once it is marked or gone.
func (c *Channel) forgetPlanPost(r planRef) {
	c.mu.Lock()
	delete(c.plans, r.key())
	c.mu.Unlock()
}

// forgetPlanPostAt drops the plan post at channelID/ts: the one whose box
// answered.
func (c *Channel) forgetPlanPostAt(channelID, ts string) {
	if channelID == "" || ts == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, r := range c.plans {
		if r.post == ts && (r.channelID == channelID || r.channel == channelID) {
			delete(c.plans, k)
		}
	}
}

// planFromThread carries out a thread message that answers a plan's
// questions (drafts: personal): the first message from an allowed person
// in the plan post's thread, bound by the post where the reply box uses a
// signed value, sent as the box's answer would be. A thread that also
// holds a waiting question never gets here (threadAnswer refuses it).
func (c *Channel) planFromThread(ctx context.Context, ev eventMessage, pr planRef) {
	const name = "plan_thread_reply"
	user := ev.User
	if !c.allowed(user) {
		c.audit(user, pr.project, pr.identifier, name, outcomeNotAllowed)
		return
	}
	if tsBefore(ev.TS, pr.post) {
		c.audit(user, pr.project, pr.identifier, name, outcomeHandled) // written before the questions were asked
		return
	}
	text := strings.TrimSpace(plainFromSlack(ev.Text))
	if text == "" {
		return // files only: not an answer
	}
	if utf8.RuneCountInString(text) > maxReplyChars {
		c.audit(user, pr.project, pr.identifier, name, outcomeInvalid)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS,
			fmt.Sprintf("Itervox did not take that message: an answer must be at most %d characters.", maxReplyChars))
		return
	}
	claim := "planthread\x00" + pr.channelID + "\x00" + pr.post // one answer per plan post
	if !c.claim(claim, pr.expires) {
		c.audit(user, pr.project, pr.identifier, name, outcomeHandled) // a second message
		return
	}
	members := c.actions()
	if members == nil {
		c.release(claim)
		return
	}
	ref, ok := members.Member(pr.project)
	if !ok || ref.Key() != pr.memberKey {
		c.forgetPlanPost(pr)
		c.audit(user, pr.project, pr.identifier, name, outcomeGone)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, msgGone)
		return
	}
	res, status, err := sendPlanAnswers(ctx, members, ref, pr.identifier, pr.revision, text)
	switch res {
	case planSent:
		c.audit(user, pr.project, pr.identifier, name, outcomeOK)
		if err := c.updateMessage(ctx, pr.channelID, pr.post, c.answeredMessage(pr.project, pr.identifier, "Answered", user)); err != nil {
			c.log.Debug("hub: slack: could not update the answered plan post", "error", err)
		}
		c.forgetPlanPost(pr)
	case planMovedOn:
		c.forgetPlanPost(pr)
		c.audit(user, pr.project, pr.identifier, name, outcomeHandled)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, msgPlanMovedOn)
	case planUnreached:
		c.release(claim) // a daemon that did not answer may take the next message
		c.log.Warn("hub: slack: the project did not take the plan answer", "project", pr.project, "issue", pr.identifier, "error", err)
		c.audit(user, pr.project, pr.identifier, name, outcomeFailed)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, refusedText(0))
	case planRefused:
		c.release(claim)
		c.log.Warn("hub: slack: the project refused the plan answer", "project", pr.project, "issue", pr.identifier, "status", status)
		c.audit(user, pr.project, pr.identifier, name, outcomeRefused)
		c.ephemeral(ctx, ev.Channel, user, ev.ThreadTS, planRefusedText(status))
	}
}

// closePlanPosts marks the posts of a plan whose questions closed
// (plan_answered): each post whose revision the member's plan no longer
// asks becomes what happened ("ENG-1 plan answered on the dashboard") and
// the dashboard link, and is forgotten. Nothing new is posted. A member
// that could not be asked is an error the hub retries, when a retry can
// help.
func (c *Channel) closePlanPosts(ctx context.Context, n hub.Notification) error {
	members := c.actions()
	if members == nil {
		return nil
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return nil
	}
	posts := c.planPostsOf(n.Project, ref.Key(), n.Identifier)
	if len(posts) == 0 {
		return nil
	}
	plan, status, err := fetchPlan(ctx, members, ref, n.Identifier)
	if err != nil {
		if retryable(status, err) {
			return err
		}
		c.log.Warn("hub: slack: plan posts left open: the plan could not be read",
			"project", n.Project, "issue", n.Identifier, "status", status, "error", err)
		return nil
	}
	text := escape(n.Title) + " (" + escape(n.Project) + "). These questions no longer take answers."
	msg := message{Text: text, Blocks: []block{section(text), c.linkBlock(n.URL)}}
	for _, r := range posts {
		if plan.asks(r.revision) {
			continue // a later revision's questions, still open
		}
		if err := c.updateMessage(ctx, r.channelID, r.post, msg); err != nil && !permanent(err) {
			c.log.Warn("hub: slack: could not mark a plan's questions closed", "project", n.Project, "issue", n.Identifier, "error", err)
			continue
		}
		c.forgetPlanPost(r)
	}
	return nil
}
