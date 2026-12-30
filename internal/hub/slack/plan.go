package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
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
// meanwhile) or a member that does not answer leaves a plain alert.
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
	plan, _, err := fetchPlan(ctx, members, ref, a.Identifier)
	if err != nil {
		c.release(value) // a daemon that did not answer may answer the next try
		c.audit(user, a.Project, a.Identifier, name, outcomeFailed)
		c.respond(ctx, p.ResponseURL, refusedText(0))
		return
	}
	if !plan.asks(revision) {
		c.audit(user, a.Project, a.Identifier, name, outcomeHandled)
		c.respond(ctx, p.ResponseURL, msgPlanMovedOn)
		return // the claim stays: that revision's questions are gone for good
	}
	answers, message := planreply.Parse(plan.Questions, text)
	status, _, err := members.Call(ctx, ref, http.MethodPost,
		"/api/v1/issues/"+url.PathEscape(a.Identifier)+"/plan/continue",
		planContinueBody{Answers: answers, Message: message, Revision: revision, Via: "slack"})
	if err != nil || status != http.StatusAccepted {
		outcome, answer := outcomeFailed, refusedText(0)
		switch {
		case err == nil && (status == http.StatusConflict || status == http.StatusNotFound):
			outcome, answer = outcomeHandled, msgPlanMovedOn // answered or approved meanwhile: the claim stays
		case err == nil:
			c.release(value)
			outcome, answer = outcomeRefused, "The project refused the answer (HTTP "+http.StatusText(status)+"); open the dashboard."
		default:
			c.release(value) // the member was not reached: the next try may be
		}
		c.log.Warn("hub: slack: the project did not take the plan answer", "project", a.Project, "issue", a.Identifier, "status", status, "error", err)
		c.audit(user, a.Project, a.Identifier, name, outcome)
		c.respond(ctx, p.ResponseURL, answer)
		return
	}
	c.audit(user, a.Project, a.Identifier, name, outcomeOK)
	c.markDone(ctx, p, a, name, user)
}
