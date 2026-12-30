package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/hub"
)

// Interactions: button clicks and reply boxes (block_actions) and the
// /itervox slash command. Every path checks, in order: the Slack user is
// allow-listed; the signed value verifies (or, for a slash command, the
// target resolves to a current member); the member is still the one it
// was signed for; the request is still pending; the value was not acted on
// already. Each refusal answers the user ephemerally and is logged.

// maxReplyChars bounds a reply relayed to a member (a reply box's or a
// thread message's) in characters, as Slack counts its reply box
// (MaxReplyChars) and suggest_input counts a draft, never in bytes: the
// daemon's longest draft in four-byte characters is 12000 bytes. It keeps
// the size of the old 10 KiB cap, so no reply taken before is refused.
const maxReplyChars = 10 * 1024

// maxSteerBytes bounds /itervox steer's text in bytes, as the member's
// session-message route counts it (orchestrator.MaxSessionMessageBytes):
// a longer text would only be refused there.
const maxSteerBytes = 10 * 1024

// Audit outcomes.
const (
	outcomeOK         = "ok"
	outcomeNotAllowed = "not_allowed"
	outcomeBadValue   = "bad_value"
	outcomeGone       = "member_gone"
	outcomeHandled    = "already_handled"
	outcomeRefused    = "member_refused"
	outcomeFailed     = "failed"
	outcomeInvalid    = "invalid"
)

// Ephemeral answers.
const (
	msgNotAllowed = "You are not allowed to act on Itervox from Slack. Ask the hub's owner to add your Slack user ID to hub.slack.allowed_users."
	msgBadValue   = "This action is not valid: it expired or was not issued by this Itervox hub. Open the dashboard instead."
	msgGone       = "That project is no longer on this Itervox hub."
	msgHandled    = "Already handled: this request is no longer waiting for an answer."
	msgNotReady   = "The Itervox hub is not ready yet; try again in a moment."
)

// audit logs one Slack action: who, where, what and how it ended. Never
// the message text.
func (c *Channel) audit(user, project, identifier, act, outcome string) {
	c.log.Info("hub: slack action", "slack_user", user, "project", project, "issue", identifier,
		"action", act, "outcome", outcome, "via", "slack")
}

// interactivePayload is the part of an interactive envelope's payload the
// channel reads.
type interactivePayload struct {
	Type string `json:"type"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	Container struct {
		ChannelID string `json:"channel_id"`
		MessageTS string `json:"message_ts"`
	} `json:"container"`
	ResponseURL string `json:"response_url"`
	Actions     []struct {
		ActionID string `json:"action_id"`
		BlockID  string `json:"block_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

// handleInteractive handles a block_actions payload.
func (c *Channel) handleInteractive(ctx context.Context, raw json.RawMessage) {
	var p interactivePayload
	if json.Unmarshal(raw, &p) != nil || p.Type != "block_actions" {
		return
	}
	for _, a := range p.Actions {
		var name, value, text string
		switch a.ActionID {
		case actionApprove:
			name, value, text = "approve", a.Value, "approve"
		case actionReject:
			name, value, text = "reject", a.Value, "reject (rejected in Slack)"
		case actionReply:
			name, value, text = "reply", a.BlockID, strings.TrimSpace(a.Value)
		case actionStop:
			c.stopButton(ctx, p, a.Value)
			return
		case actionPlanReply:
			c.planReply(ctx, p, a.BlockID, strings.TrimSpace(a.Value))
			return
		default:
			continue // the dashboard link, or something not ours
		}
		c.act(ctx, p, name, value, text)
		return
	}
}

// admit makes the checks every click makes before it acts (name is the
// action it audits): an allow-listed user, a value this hub signed as
// wantKind, and the member it was signed for still on the hub. A click
// that fails one is audited and answered, and ok is false.
func (c *Channel) admit(ctx context.Context, p interactivePayload, name, value, wantKind string) (a action, members hub.MemberActions, ref hub.MemberRef, ok bool) {
	user := p.User.ID
	if !c.allowed(user) {
		c.audit(user, "", "", name, outcomeNotAllowed)
		c.respond(ctx, p.ResponseURL, msgNotAllowed)
		return a, nil, ref, false
	}
	a, err := c.verify(value)
	if err != nil || a.Kind != wantKind {
		c.audit(user, "", "", name, outcomeBadValue)
		c.respond(ctx, p.ResponseURL, msgBadValue)
		return a, nil, ref, false
	}
	if members = c.actions(); members == nil {
		c.respond(ctx, p.ResponseURL, msgNotReady)
		return a, nil, ref, false
	}
	if ref, ok = members.Member(a.Project); !ok || ref.Key() != a.MemberKey {
		c.audit(user, a.Project, a.Identifier, name, outcomeGone)
		c.respond(ctx, p.ResponseURL, msgGone)
		return a, nil, ref, false
	}
	return a, members, ref, true
}

// act carries out one reply or decision.
func (c *Channel) act(ctx context.Context, p interactivePayload, name, value, text string) {
	user := p.User.ID
	wantKind := kindApproval
	if name == "reply" {
		wantKind = kindReply
	}
	a, members, ref, ok := c.admit(ctx, p, name, value, wantKind)
	if !ok {
		return
	}
	if name == "reply" && (text == "" || utf8.RuneCountInString(text) > maxReplyChars) {
		c.audit(user, a.Project, a.Identifier, name, outcomeInvalid)
		c.respond(ctx, p.ResponseURL, fmt.Sprintf("The reply must be between 1 and %d characters.", maxReplyChars))
		return
	}
	if !c.claim(value, a.Expires) {
		c.audit(user, a.Project, a.Identifier, name, outcomeHandled)
		c.respond(ctx, p.ResponseURL, msgHandled)
		return
	}
	rc, _, err := fetchContextStatus(ctx, members, ref, a.Identifier)
	if err != nil {
		c.release(value) // a daemon that did not answer may answer the next click
		c.audit(user, a.Project, a.Identifier, name, outcomeFailed)
		c.respond(ctx, p.ResponseURL, refusedText(0))
		return
	}
	if !rc.pending(a.Kind, a.RunID) {
		c.audit(user, a.Project, a.Identifier, name, outcomeHandled)
		c.respond(ctx, p.ResponseURL, msgHandled)
		return // the claim stays: the request is gone for good
	}
	// A human reply: via "slack", never fromAgent.
	status, _, err := members.Call(ctx, ref, http.MethodPost,
		"/api/v1/issues/"+url.PathEscape(a.Identifier)+"/provide-input",
		provideInputBody{Message: text, Via: "slack"})
	if err != nil || status != http.StatusAccepted {
		c.release(value)
		outcome := outcomeFailed
		if err == nil {
			outcome = outcomeRefused
		}
		c.log.Warn("hub: slack: the project did not take the answer", "project", a.Project, "issue", a.Identifier, "status", status, "error", err)
		c.audit(user, a.Project, a.Identifier, name, outcome)
		c.respond(ctx, p.ResponseURL, refusedText(status))
		return
	}
	c.audit(user, a.Project, a.Identifier, name, outcomeOK)
	c.markDone(ctx, p, a, name, user)
}

// provideInputBody is the member's provide-input body. It has no
// fromAgent field at all: a Slack answer is a person's.
type provideInputBody struct {
	Message string `json:"message"`
	Via     string `json:"via"`
}

// refusedText explains a member's refusal.
func refusedText(status int) string {
	switch status {
	case http.StatusConflict:
		return "The project answers questions in its tracker only (agent.inline_input); reply there."
	case http.StatusNotFound:
		return msgHandled
	case 0:
		return "The project's daemon did not answer; try again or open the dashboard."
	}
	return "The project refused the answer (HTTP " + http.StatusText(status) + "); open the dashboard."
}

// markDone replaces the original message's controls with who answered.
func (c *Channel) markDone(ctx context.Context, p interactivePayload, a action, name, user string) {
	channel := p.Container.ChannelID
	if channel == "" {
		channel = p.Channel.ID
	}
	if channel == "" || p.Container.MessageTS == "" {
		return
	}
	verb := map[string]string{"approve": "Approved", "reject": "Rejected", "reply": "Answered", "stop": "Stopped", "plan_reply": "Answered"}[name]
	msg := c.answeredMessage(a.Project, a.Identifier, verb, user)
	if err := c.updateMessage(ctx, channel, p.Container.MessageTS, msg); err != nil {
		c.log.Debug("hub: slack: could not update the answered message", "error", err)
	}
	if name == "reply" {
		c.markOthersDone(ctx, requestKey(a.Project, a.MemberKey, a.Identifier, a.RunID), p.Container.MessageTS, msg)
	}
}

// answeredMessage replaces an answered request's message: who answered,
// and the dashboard link.
func (c *Channel) answeredMessage(project, identifier, verb, user string) message {
	text := escape(identifier) + " (" + escape(project) + "): " + verb + " by <@" + user + "> in Slack"
	link := "/hub/p/" + url.PathEscape(project) + "/?issue=" + url.QueryEscape(identifier)
	return message{Text: text, Blocks: []block{section(text), c.linkBlock(link)}}
}

// slashPayload is a slash_commands envelope's payload.
type slashPayload struct {
	Command     string `json:"command"`
	Text        string `json:"text"`
	UserID      string `json:"user_id"`
	ChannelID   string `json:"channel_id"`
	ResponseURL string `json:"response_url"`
}

// The slash command's usage lines.
const (
	steerUsage = "Usage: /itervox steer [project/]ISSUE text — sends text to the issue's running agent."
	stopUsage  = "Usage: /itervox stop [project/]ISSUE [reason] — stops the issue's agent; the issue stays paused until resumed."
	haltUsage  = "Usage: /itervox halt [project] [reason] — stops every running agent in the project now; nothing starts until itervox resume."
	slashUsage = steerUsage + "\n" + stopUsage + "\n" + haltUsage
)

// maxStopReasonBytes bounds a stop's or a halt's reason as the member's
// routes do (a pause reason): a longer one would only be refused there.
const maxStopReasonBytes = 500

// slackStopReason is a Slack stop's reason when the person gave none: a
// stop from Slack is always recorded on the issue, with who asked.
const slackStopReason = "Stopped from Slack"

// handleSlashCommand handles `/itervox steer [project/]ISSUE text`,
// `/itervox stop [project/]ISSUE [reason]` and `/itervox halt [project]
// [reason]` (#375). A stop or a halt names the Slack user to the member
// (hub.WithCaller), which records it as who asked.
func (c *Channel) handleSlashCommand(ctx context.Context, raw json.RawMessage) {
	var p slashPayload
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	verb, rest := cutWord(p.Text)
	if !c.allowed(p.UserID) {
		act := verb
		if act != "steer" && act != "stop" && act != "halt" {
			act = "command"
		}
		c.audit(p.UserID, "", "", act, outcomeNotAllowed)
		c.respond(ctx, p.ResponseURL, msgNotAllowed)
		return
	}
	switch verb {
	case "steer":
		c.slashSteer(ctx, p, rest)
	case "stop":
		c.slashStop(ctx, p, rest)
	case "halt":
		c.slashHalt(ctx, p, rest)
	default:
		c.respond(ctx, p.ResponseURL, slashUsage)
	}
}

// cutWord splits s, trimmed, at its first run of spaces: the first word
// and the rest, trimmed.
func cutWord(s string) (word, rest string) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

// slashSteer handles `/itervox steer [project/]ISSUE text`.
func (c *Channel) slashSteer(ctx context.Context, p slashPayload, rest string) {
	target, text := cutWord(rest)
	if target == "" || text == "" || len(text) > maxSteerBytes {
		c.respond(ctx, p.ResponseURL, steerUsage)
		return
	}
	members := c.actions()
	if members == nil {
		c.respond(ctx, p.ResponseURL, msgNotReady)
		return
	}
	ref, identifier, runID, problem := c.resolveLiveRun(ctx, members, target, p.ChannelID, "steer", " text")
	if problem != "" {
		c.audit(p.UserID, ref.Project, identifier, "steer", outcomeInvalid)
		c.respond(ctx, p.ResponseURL, problem)
		return
	}
	status, _, err := members.Call(ctx, ref, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(runID)+"/message",
		map[string]string{"message": text})
	switch {
	case err == nil && status == http.StatusAccepted:
		c.audit(p.UserID, ref.Project, identifier, "steer", outcomeOK)
		c.respond(ctx, p.ResponseURL, "Sent to "+identifier+" ("+ref.Project+"): it reaches the agent at its next turn.")
	case err == nil && status == http.StatusConflict:
		c.audit(p.UserID, ref.Project, identifier, "steer", outcomeRefused)
		c.respond(ctx, p.ResponseURL, identifier+" is waiting for an answer: reply to its question instead.")
	default:
		c.audit(p.UserID, ref.Project, identifier, "steer", failedOutcome(err))
		c.respond(ctx, p.ResponseURL, "The project did not take the steer; is "+identifier+" still running?")
	}
}

// slashStop handles `/itervox stop [project/]ISSUE [reason]` (#375): the
// member's cancel route with the reason, so the issue's agent stops, the
// issue stays paused until resumed, and the reason and who asked are
// recorded on it and posted to the hub.
func (c *Channel) slashStop(ctx context.Context, p slashPayload, rest string) {
	target, reason := cutWord(rest)
	if target == "" || len(reason) > maxStopReasonBytes {
		c.respond(ctx, p.ResponseURL, stopUsage)
		return
	}
	if reason == "" {
		reason = slackStopReason
	}
	members := c.actions()
	if members == nil {
		c.respond(ctx, p.ResponseURL, msgNotReady)
		return
	}
	ref, identifier, problem := c.resolveStop(ctx, members, target, p.ChannelID)
	if problem != "" {
		c.audit(p.UserID, ref.Project, identifier, "stop", outcomeInvalid)
		c.respond(ctx, p.ResponseURL, problem)
		return
	}
	text, _, _ := c.stopIssue(ctx, members, p.UserID, ref, identifier, reason)
	c.respond(ctx, p.ResponseURL, text)
}

// stopIssue is the one stop path of /itervox stop and the Stop button
// (#375): the member's cancel route with the reason, called as the Slack
// user (hub.WithCaller), so the issue's agent stops, the issue stays paused
// until resumed, and the reason and who asked are recorded on it and
// posted to the hub. It audits the outcome and returns the answer for the
// user, whether the agent was stopped, and whether the call may be tried
// again (the member was not reached or failed; not when it stopped the
// agent or had nothing to stop).
func (c *Channel) stopIssue(ctx context.Context, members hub.MemberActions, user string, ref hub.MemberRef, identifier, reason string) (text string, stopped, retry bool) {
	status, _, err := members.Call(hub.WithCaller(ctx, "slack:"+user), ref, http.MethodPost,
		"/api/v1/issues/"+url.PathEscape(identifier)+"/cancel", map[string]string{"reason": reason})
	switch {
	case err == nil && status == http.StatusOK:
		c.audit(user, ref.Project, identifier, "stop", outcomeOK)
		return "Stopped " + identifier + " (" + ref.Project + "). It stays paused until someone resumes it: itervox resume " + identifier + ".", true, false
	case err == nil && status == http.StatusNotFound:
		c.audit(user, ref.Project, identifier, "stop", outcomeRefused)
		return nothingToStop(ref.Project, identifier), false, false
	default:
		c.log.Warn("hub: slack: the project did not take the stop", "project", ref.Project, "issue", identifier, "status", status, "error", err)
		c.audit(user, ref.Project, identifier, "stop", failedOutcome(err))
		return "The project did not take the stop; try again or use the dashboard.", false, true
	}
}

// nothingToStop answers a stop of an issue with no agent running.
func nothingToStop(project, identifier string) string {
	return "Nothing to stop: " + identifier + " is not running in " + project + "."
}

// stopButton handles a click on a post's Stop button (#375): the checks
// every click makes (admit), one click acting once (claim), then the run
// it names must still be the issue's live run, so an old post never stops
// a later run; then the same stop as /itervox stop (stopIssue), with the
// default Slack reason. The post then shows who stopped it. A click whose
// value another click holds reads the run too, so it is told what is
// true now: the run is over, or a stop of it is in progress.
func (c *Channel) stopButton(ctx context.Context, p interactivePayload, value string) {
	a, members, ref, ok := c.admit(ctx, p, "stop", value, kindStop)
	if !ok {
		return
	}
	user := p.User.ID
	first := c.claim(value, a.Expires)
	rc, status, err := fetchContextStatus(ctx, members, ref, a.Identifier)
	if err != nil {
		retry := retryable(status, err)
		if first {
			c.release(value) // a failed read stopped nothing: the next click tries again
		}
		outcome := outcomeFailed
		if !retry {
			outcome = outcomeRefused
		}
		c.log.Warn("hub: slack: stop not done: the issue's run could not be read",
			"project", a.Project, "issue", a.Identifier, "status", status, "error", err)
		c.audit(user, a.Project, a.Identifier, "stop", outcome)
		c.respond(ctx, p.ResponseURL, unreadableRunText(a.Identifier, status, retry))
		return
	}
	if text := staleStopText(rc, a); text != "" {
		c.audit(user, a.Project, a.Identifier, "stop", outcomeHandled)
		c.respond(ctx, p.ResponseURL, text)
		return // the claim stays: that run is over for good
	}
	if !first {
		c.audit(user, a.Project, a.Identifier, "stop", outcomeHandled)
		c.respond(ctx, p.ResponseURL, "A stop of "+a.Identifier+" ("+a.Project+") from this post is already in progress; if it keeps running, use /itervox stop "+a.Project+"/"+a.Identifier+".")
		return
	}
	text, stopped, retry := c.stopIssue(ctx, members, user, ref, a.Identifier, slackStopReason)
	c.respond(ctx, p.ResponseURL, text)
	if retry {
		c.release(value)
	}
	if stopped {
		c.markDone(ctx, p, a, "stop", user)
	}
}

// staleStopText answers a Stop signed for a run that is no longer the
// issue's live run: none is live, or a later run is ("" when a's run is
// still live, and may be stopped).
func staleStopText(rc runContext, a action) string {
	switch live := rc.liveRun(); {
	case live == "":
		return nothingToStop(a.Project, a.Identifier)
	case live != a.RunID:
		return "The run this post was about has ended, so nothing was stopped. " + a.Identifier + " is running again in " + a.Project +
			"; to stop that run: /itervox stop " + a.Project + "/" + a.Identifier + "."
	}
	return ""
}

// unreadableRunText explains a Stop click whose run context could not be
// read (status and retry as fetchContextStatus and retryable give them).
func unreadableRunText(identifier string, status int, retry bool) string {
	switch {
	case retry:
		return refusedText(0)
	case status == 0:
		return "The hub cannot ask this project, so nothing was stopped; open the dashboard."
	case status == http.StatusOK:
		return "The project's answer about " + identifier + " could not be read, so nothing was stopped; open the dashboard."
	}
	return "The project would not say whether " + identifier + " is running (HTTP " + http.StatusText(status) + "), so nothing was stopped; open the dashboard."
}

// slashHalt handles `/itervox halt [project] [reason]` (#375): the
// member's halt route, which stops every running agent now and keeps
// dispatch paused until itervox resume.
func (c *Channel) slashHalt(ctx context.Context, p slashPayload, rest string) {
	members := c.actions()
	if members == nil {
		c.respond(ctx, p.ResponseURL, msgNotReady)
		return
	}
	ref, reason, problem := c.resolveHalt(members, rest, p.ChannelID)
	if problem != "" {
		c.audit(p.UserID, "", "", "halt", outcomeInvalid)
		c.respond(ctx, p.ResponseURL, problem)
		return
	}
	if len(reason) > maxStopReasonBytes {
		c.respond(ctx, p.ResponseURL, haltUsage)
		return
	}
	status, reply, err := members.Call(hub.WithCaller(ctx, "slack:"+p.UserID), ref, http.MethodPost, "/api/v1/halt",
		map[string]string{"reason": reason})
	if err != nil || status != http.StatusOK {
		c.audit(p.UserID, ref.Project, "", "halt", failedOutcome(err))
		c.respond(ctx, p.ResponseURL, "The project did not take the halt; try again, or run itervox halt on its machine.")
		return
	}
	var res struct {
		DispatchPaused *struct {
			Stopped []string `json:"stopped"`
		} `json:"dispatchPaused"`
	}
	_ = json.Unmarshal(reply, &res)
	stopped := "no agent was running"
	if d := res.DispatchPaused; d != nil && len(d.Stopped) > 0 {
		stopped = "stopped " + strings.Join(d.Stopped, ", ")
	}
	c.audit(p.UserID, ref.Project, "", "halt", outcomeOK)
	c.respond(ctx, p.ResponseURL, "Halted "+ref.Project+": "+stopped+". Nothing starts until itervox resume; workspaces and branches are kept.")
}

// failedOutcome is the audit outcome of a member call that did not take:
// refused when the member answered, failed when it was not reached.
func failedOutcome(err error) string {
	if err == nil {
		return outcomeRefused
	}
	return outcomeFailed
}

// targetMembers splits target ("ISSUE" or "project/ISSUE") and lists the
// members it may name: the named project; else the one whose channel the
// command came from; else every member. problem names a project that is
// not on the hub.
func (c *Channel) targetMembers(members hub.MemberActions, target, channelID string) (refs []hub.MemberRef, identifier string, named bool, problem string) {
	if project, id, ok := strings.Cut(target, "/"); ok {
		ref, ok := members.Member(project)
		if !ok {
			return nil, id, false, "No project " + project + " on this hub."
		}
		return []hub.MemberRef{ref}, id, true, ""
	}
	if ref, ok := c.channelMember(members, channelID); ok {
		return []hub.MemberRef{ref}, target, false, ""
	}
	return members.Projects(), target, false, ""
}

// channelMember is the one member whose channel is channelID.
func (c *Channel) channelMember(members hub.MemberActions, channelID string) (hub.MemberRef, bool) {
	var found []hub.MemberRef
	for _, ref := range members.Projects() {
		if channelID != "" && c.cfg.Channels[ref.Project] == channelID {
			found = append(found, ref)
		}
	}
	if len(found) != 1 {
		return hub.MemberRef{}, false
	}
	return found[0], true
}

// liveRuns returns the candidates with a live run of identifier, and the
// last one's run ID.
func liveRuns(ctx context.Context, members hub.MemberActions, candidates []hub.MemberRef, identifier string) ([]hub.MemberRef, string) {
	var found []hub.MemberRef
	var runID string
	for _, ref := range candidates {
		rc, _ := fetchContext(ctx, members, ref, identifier)
		if id := rc.liveRun(); id != "" {
			found, runID = append(found, ref), id
		}
	}
	return found, runID
}

// resolveLiveRun finds the member and live run of target ("ISSUE" or
// "project/ISSUE") for verb (its arguments after the target in args, for
// the "name one" hint). Without a project it uses the project whose
// channel the command came from, else the one member with a live run of
// ISSUE.
func (c *Channel) resolveLiveRun(ctx context.Context, members hub.MemberActions, target, channelID, verb, args string) (hub.MemberRef, string, string, string) {
	candidates, identifier, _, problem := c.targetMembers(members, target, channelID)
	if problem != "" {
		return hub.MemberRef{}, identifier, "", problem
	}
	found, runID := liveRuns(ctx, members, candidates, identifier)
	switch len(found) {
	case 0:
		return hub.MemberRef{}, identifier, "", "No running agent for " + identifier + " on this hub."
	case 1:
		return found[0], identifier, runID, ""
	}
	return hub.MemberRef{}, identifier, "", identifier + " runs in several projects; name one: /itervox " + verb + " PROJECT/" + identifier + args
}

// resolveStop finds the member to stop target on: a named project, or the
// only candidate, without asking it first (its cancel route says when
// nothing runs or waits to retry); among several, the one with a live run.
func (c *Channel) resolveStop(ctx context.Context, members hub.MemberActions, target, channelID string) (hub.MemberRef, string, string) {
	candidates, identifier, named, problem := c.targetMembers(members, target, channelID)
	switch {
	case problem != "":
		return hub.MemberRef{}, identifier, problem
	case identifier == "":
		return hub.MemberRef{}, "", stopUsage
	}
	if named || len(candidates) == 1 {
		return candidates[0], identifier, ""
	}
	if len(candidates) == 0 {
		return hub.MemberRef{}, identifier, "No project is on this hub."
	}
	found, _ := liveRuns(ctx, members, candidates, identifier)
	switch len(found) {
	case 0:
		return hub.MemberRef{}, identifier, "No running agent for " + identifier + " on this hub; to stop one waiting to retry, name its project: /itervox stop PROJECT/" + identifier + " [reason]"
	case 1:
		return found[0], identifier, ""
	}
	return hub.MemberRef{}, identifier, identifier + " runs in several projects; name one: /itervox stop PROJECT/" + identifier + " [reason]"
}

// resolveHalt finds the member to halt and the reason: a first word that
// names a project; else the project whose channel the command came from,
// or the hub's only project, with all of rest as the reason. With several
// projects it asks for one, never halting them all.
func (c *Channel) resolveHalt(members hub.MemberActions, rest, channelID string) (hub.MemberRef, string, string) {
	if first, after := cutWord(rest); first != "" {
		if ref, ok := members.Member(first); ok {
			return ref, after, ""
		}
	}
	if ref, ok := c.channelMember(members, channelID); ok {
		return ref, rest, ""
	}
	all := members.Projects()
	switch len(all) {
	case 0:
		return hub.MemberRef{}, "", "No project is on this hub."
	case 1:
		return all[0], rest, ""
	}
	names := make([]string, 0, len(all))
	for _, ref := range all {
		names = append(names, ref.Project)
	}
	slices.Sort(names)
	return hub.MemberRef{}, "", "Several projects are on this hub; name one: /itervox halt PROJECT [reason] (" + strings.Join(names, ", ") + ")."
}
