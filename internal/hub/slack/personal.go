package slack

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/vnovick/itervox/internal/hub"
)

// A drafted answer in people's own message boxes (hub.slack.drafts:
// personal, docs/design/manager.md §4.5 "a real draft in your own message
// box"). The question goes out as usual, with its reply box; when its
// drafted answer arrives (input_suggested), the hub places it as an unsent
// draft in the question's thread, in the own message box of each allowed
// person who signed in (`itervox hub slack connect`), through Slack's MCP
// server with that person's token, and posts nothing itself. The person
// edits it in Slack's composer and sends it; that thread message is the
// answer (thread.go). When nobody got the draft (nobody signed in, a token
// Slack refuses, no draft tool, the MCP server blocked, a draft already in
// that thread, any other error), the ready-to-send reply is posted
// instead, as with drafts: thread. A guardrail approval never gets a
// draft.

// maxDraftsInFlight bounds the MCP conversations one draft runs at once.
const maxDraftsInFlight = 4

// personToken is a signed-in person's user token.
type personToken struct {
	user  string
	token Secret
}

// signedIn are the allowed people who signed in, sorted by user ID. A
// token whose owner is not (or no longer) allowed is never used.
func (c *Channel) signedIn() []personToken {
	if c.cfg.UserTokens == nil {
		return nil
	}
	var out []personToken
	for user, tok := range c.cfg.UserTokens() {
		switch {
		case tok == "":
		case !c.allowed(user):
			c.log.Info("hub: slack: a signed-in Slack user is not in hub.slack.allowed_users; their sign-in is not used", "slack_user", user)
		default:
			out = append(out, personToken{user: user, token: tok})
		}
	}
	slices.SortFunc(out, func(a, b personToken) int { return strings.Compare(a.user, b.user) })
	return out
}

// personalDraftText is the draft as the text of a person's own message:
// the reply box's (one line, at most MaxReplyChars characters), escaped
// for Slack, so it cannot mention a channel or a person.
func personalDraftText(d *draftView) string { return escape(draftInitialValue(d)) }

// sendPersonalDraft delivers an input_suggested notification with drafts:
// personal: the draft into signed-in people's own boxes, else the
// ready-to-send reply. An error is a Slack post the hub should retry.
func (c *Channel) sendPersonalDraft(ctx context.Context, n hub.Notification, channel string) error {
	members := c.actions()
	if members == nil || !c.interactive() {
		return nil
	}
	ref, ok := members.Member(n.Project)
	if !ok {
		return nil
	}
	rc, status, err := fetchContextStatus(ctx, members, ref, n.Identifier)
	switch {
	case err != nil && retryable(status, err):
		return fmt.Errorf("slack: drafted answer of %s (%s) not placed: %w", n.Identifier, n.Project, err)
	case err != nil:
		c.log.Warn("hub: slack: drafted answer not placed: its question could not be read",
			"project", n.Project, "issue", n.Identifier, "status", status, "error", err)
		return nil
	case !rc.pending(kindReply, n.RunID):
		return nil
	}
	d := usableDraft(rc)
	if d == nil {
		return nil
	}
	key := requestKey(ref.Project, ref.Key(), n.Identifier, rc.requestRun())
	known, have := c.requestRefOf(key)
	if have && known.channel == channel && known.drafted {
		return nil // already shown
	}
	if !have || known.channel != channel || known.question == "" {
		// The question was not posted here (the hub restarted since, or
		// input_required is not routed to Slack): post it first, so the
		// drafts have a thread to go in.
		q := n
		q.Kind, q.Title = hub.KindInputRequired, n.Identifier+" needs input"
		msg, ok, err := c.render(ctx, q, channel)
		if err != nil {
			return err
		}
		if !ok || msg.request != key {
			return nil
		}
		if err := c.post(ctx, q, channel, msg); err != nil {
			return err
		}
		if known, have = c.requestRefOf(key); !have || known.question == "" {
			return nil
		}
	}
	people := c.signedIn()
	// The question's thread: its own, or the issue's (thread_per_issue).
	if c.placeDrafts(ctx, n, people, known.channelID, cmp.Or(known.thread, known.question), personalDraftText(d)) > 0 {
		c.markDrafted(key)
		return nil
	}
	c.log.Info("hub: slack: no personal draft placed; posting the ready-to-send reply",
		"project", n.Project, "issue", n.Identifier, "signed_in", len(people))
	msg, ok, err := c.renderDraft(ctx, n, channel)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return c.post(ctx, n, channel, msg)
}

// placeDrafts places text in each person's own box, in the thread
// threadTS of channelID, a few at a time within the draft timeout, logs
// each outcome (never the text) and returns how many were placed.
func (c *Channel) placeDrafts(ctx context.Context, n hub.Notification, people []personToken, channelID, threadTS, text string) int {
	if len(people) == 0 {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.DraftTimeout)
	defer cancel()
	outcomes := make([]string, len(people))
	sem := make(chan struct{}, maxDraftsInFlight)
	var wg sync.WaitGroup
	for i, p := range people {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer recoverHubGoroutine("hub-slack-draft")
			sem <- struct{}{}
			defer func() { <-sem }()
			outcomes[i] = placeDraft(ctx, c.http, c.cfg.MCPURL, p.token, channelID, threadTS, text)
		}()
	}
	wg.Wait()
	placed := 0
	for i, p := range people {
		outcome := outcomes[i]
		if outcome == "" {
			outcome = draftRefused // the goroutine panicked
		}
		if outcome == draftPlaced {
			placed++
		}
		c.log.Info("hub: slack: personal draft", "slack_user", p.user, "project", n.Project, "issue", n.Identifier, "outcome", outcome)
	}
	return placed
}
