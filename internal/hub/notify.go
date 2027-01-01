package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Channel delivers notifications to one place (desktop, Slack, Web Push).
// The hub wraps every registered Channel in a channel notifier — a
// Notifier named "notify-<channel>" with its own feed cursor — which asks
// the settings' Route whether an event goes to this channel, sends urgent
// kinds at once and batches the rest into a digest. A Channel therefore
// implements delivery only, never routing.
type Channel interface {
	// Name is one of ChannelNames.
	Name() string
	// Send delivers one notification (an event, a digest or a test). An
	// error retries an urgent notification (at-least-once, see Notifier)
	// and keeps a digest pending for the next interval.
	Send(ctx context.Context, n Notification) error
}

// Notification kinds that are not event kinds.
const (
	NotificationDigest = "digest"
	NotificationTest   = "test"
)

// Notification is what a Channel delivers. It is built from the event's
// kind, identifier, project and enum payload fields only: never agent
// output, prompt text or a command line.
type Notification struct {
	// ID orders a channel's own stream (the desktop SSE stream sets it).
	ID      int64  `json:"id,omitempty"`
	Channel string `json:"channel"`
	// Kind is a notification kind, NotificationDigest or NotificationTest.
	Kind       string `json:"kind"`
	Urgent     bool   `json:"urgent,omitempty"`
	Project    string `json:"project,omitempty"`
	Identifier string `json:"identifier,omitempty"`
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	// URL is the hub-relative dashboard link (/hub/p/{project}/?issue=ID).
	URL string `json:"url,omitempty"`
	// RunID is the run the event names (the feed payload's runId; an id,
	// never text), so an interactive channel (#230) can bind an answer to
	// the run that asked.
	RunID string `json:"runId,omitempty"`
	// Seq is the event's hub seq (0 for a digest or a test).
	Seq int64 `json:"seq,omitempty"`
	// Mention is whom a needs-person item is for (#387): the member's
	// needs_person.kinds value for the item's kind — a Slack user (U…, W…)
	// or user group (S…) ID, which the Slack channel mentions, or a label.
	Mention string `json:"mention,omitempty"`
	// Items are a digest's events.
	Items []Notification `json:"items,omitempty"`
	TS    time.Time      `json:"ts"`
}

// maxDigestPending bounds a channel's pending digest; the oldest item goes
// first when it is full.
const maxDigestPending = 200

// digestTick is how often a channel notifier checks whether its digest is due.
const digestTick = 5 * time.Second

// channelNotifier is the Notifier of one Channel.
type channelNotifier struct {
	ch       Channel
	settings *notifySettingsStore
	now      func() time.Time

	mu      sync.Mutex
	pending []Notification
	// windowStart is when the first pending item arrived: the digest goes
	// out one digest interval later.
	windowStart time.Time
}

func newChannelNotifier(ch Channel, settings *notifySettingsStore) *channelNotifier {
	return &channelNotifier{ch: ch, settings: settings, now: time.Now}
}

// channelNotifierPrefix names a channel notifier ("notify-desktop").
const channelNotifierPrefix = "notify-"

// Name implements Notifier.
func (c *channelNotifier) Name() string { return channelNotifierPrefix + c.ch.Name() }

// Enabled implements Notifier: whether any notification kind the feed kind
// maps to is routed to this channel now (the payload is checked in Notify).
func (c *channelNotifier) Enabled(project, feedKind string) bool {
	now := c.now()
	for _, k := range notificationKindsOfFeedKind(feedKind) {
		if slices.Contains(c.settings.route(project, k, now), c.ch.Name()) {
			return true
		}
	}
	return false
}

// Notify implements Notifier: an urgent kind is sent at once (an error
// retries it); any other kind joins the pending digest.
func (c *channelNotifier) Notify(ctx context.Context, ev Event) error {
	kind := NotificationKindOf(ev)
	if kind == "" || !slices.Contains(c.settings.route(ev.Project, kind, c.now()), c.ch.Name()) {
		return nil
	}
	n := eventNotification(c.ch.Name(), kind, ev)
	if n.Urgent {
		return c.ch.Send(ctx, n)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		c.windowStart = c.now()
	}
	if len(c.pending) >= maxDigestPending {
		c.pending = c.pending[1:]
	}
	c.pending = append(c.pending, n)
	return nil
}

// runDigest sends the digest whenever it is due, until ctx ends.
func (c *channelNotifier) runDigest(ctx context.Context) {
	t := time.NewTicker(digestTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.flushDue(ctx)
		}
	}
}

// flushDue sends the pending digest when one digest interval has passed
// since its first item. Items of a project snoozed meanwhile are dropped.
// A digest of one item is sent as that item. A failed send keeps the items
// for the next tick.
func (c *channelNotifier) flushDue(ctx context.Context) {
	now := c.now()
	c.mu.Lock()
	if len(c.pending) == 0 || now.Sub(c.windowStart) < c.settings.digestInterval() {
		c.mu.Unlock()
		return
	}
	items := c.pending[:0:0]
	for _, n := range c.pending {
		if !c.settings.snoozed(n.Project, now) {
			items = append(items, n)
		}
	}
	c.pending = nil
	c.mu.Unlock()
	if len(items) == 0 {
		return
	}
	n := items[0]
	if len(items) > 1 {
		n = digestNotification(c.ch.Name(), items, now)
	}
	sendCtx, cancel := context.WithTimeout(ctx, notifyTimeout)
	err := c.ch.Send(sendCtx, n)
	cancel()
	if err != nil {
		slog.Warn("hub: digest delivery failed; retrying at the next tick", "channel", c.ch.Name(), "items", len(items), "error", err)
		c.mu.Lock()
		c.pending = append(items, c.pending...)
		if extra := len(c.pending) - maxDigestPending; extra > 0 {
			c.pending = c.pending[extra:]
		}
		c.windowStart = now.Add(-c.settings.digestInterval())
		c.mu.Unlock()
	}
}

// eventNotification builds the notification of one merged-feed event.
func eventNotification(channel, kind string, ev Event) Notification {
	who := ev.Identifier
	n := Notification{
		Channel: channel, Kind: kind, Urgent: IsUrgentKind(kind), Project: ev.Project,
		Identifier: ev.Identifier, Body: ev.Project, URL: projectLink(ev.Project, ev.Identifier),
		RunID: payloadWord(ev.Payload, "runId"), Seq: ev.Seq, TS: ev.TS,
	}
	switch kind {
	case KindInputRequired:
		n.Title = who + " needs input"
	case KindGuardrailApproval:
		n.Title = who + " needs approval"
	case KindInputSuggested:
		n.Title = who + " has a drafted answer"
	case KindPlanQuestions:
		n.Title = who + " plan needs answers"
	case KindPlanAnswered:
		n.Title = who + " plan " + planClosedWords(payloadWord(ev.Payload, "outcome"), payloadWord(ev.Payload, "via"))
	case KindRunFailed:
		n.Title = who + " run failed"
	case KindReviewVerdict:
		n.Title = strings.TrimSpace(who + " review " + payloadWord(ev.Payload, "outcome", "verdict"))
	case KindPRMerged:
		n.Title = who + " PR merged"
	case KindLessonProposed:
		n.Title = strings.TrimSpace("Lesson proposed " + who)
	case KindBriefProposed:
		n.Title = ev.Project + " has a brief proposal to review"
	case KindDispatchPaused:
		n.Title = "Dispatch paused"
	case KindNeedsPerson:
		n.Title = who + " needs a person"
		if kind := payloadWord(ev.Payload, "kind"); kind != "" {
			n.Title += " (" + kind + ")"
		}
		// #387: whom the kind is for (needs_person.kinds), never the
		// item's text.
		if n.Mention = mentionWords(ev.Payload); n.Mention != "" {
			n.Body = joinNonEmpty(" — ", ev.Project, "for "+n.Mention)
		}
	case KindHalted: // #375: who halted, why, and the workers it stopped
		n.Title = "Daemon halted"
		n.Body = joinNonEmpty(" — ", ev.Project, personWords(ev.Payload, "actor"), personWords(ev.Payload, "reason"),
			stoppedList(ev.Payload))
	case KindSystemicFault: // #390: the cause and how many runs it failed
		n.Title = strings.TrimSpace("Systemic fault: " + payloadWord(ev.Payload, "faultCause"))
		held := "no dispatch held"
		if payloadHas(ev.Payload, "until") {
			held = "new dispatches for it are held"
		}
		n.Body = joinNonEmpty(" — ", ev.Project, held)
	case KindIssueStopped:
		n.Title = who + " stopped"
		n.Body = joinNonEmpty(" — ", ev.Project, personWords(ev.Payload, "actor"), personWords(ev.Payload, "reason"))
	}
	n.Title = strings.TrimSpace(n.Title)
	return n
}

// planClosedWords says how a plan's questions were closed (plan_answered):
// "answered on the dashboard", "approved", ... An outcome the hub does not
// know reads "questions closed".
func planClosedWords(outcome, via string) string {
	switch outcome {
	case "answered":
		switch via {
		case "slack":
			return "answered in Slack"
		case "tracker":
			return "answered in the tracker"
		}
		return "answered on the dashboard"
	case "approved":
		return "approved"
	case "split":
		return "split into sub-issues"
	case "discarded":
		return "discarded"
	case "redrafted":
		return "redrafted"
	}
	return "questions closed"
}

// digestNotification batches items into one notification.
func digestNotification(channel string, items []Notification, now time.Time) Notification {
	projects := map[string]bool{}
	for _, it := range items {
		projects[it.Project] = true
	}
	n := Notification{Channel: channel, Kind: NotificationDigest, Items: items, TS: now,
		Title: fmt.Sprintf("%d updates", len(items))}
	if len(projects) == 1 {
		n.Project = items[0].Project
		n.Body = items[0].Project
		n.URL = projectLink(n.Project, "")
	} else {
		n.Body = fmt.Sprintf("across %d projects", len(projects))
		n.URL = "/hub/"
	}
	return n
}

// projectLink is the hub dashboard link of a project (and issue).
func projectLink(project, identifier string) string {
	if project == "" {
		return "/hub/"
	}
	link := "/hub/p/" + url.PathEscape(project) + "/"
	if identifier != "" {
		link += "?issue=" + url.QueryEscape(identifier)
	}
	return link
}

// payloadWord returns the first of keys that holds a short enum word in a
// feed payload (letters, digits, '_' and '-' only; anything else is left
// out, so free text never reaches a notification).
// maxPersonWords bounds a person's words in a notification (#375).
const maxPersonWords = 200

// personWords is a person's own words from a halt or stop payload (#375):
// the reason they gave, or who they are. Unlike payloadWord, which carries
// only single tokens, these are free text — but never agent output: the
// daemon records only what the person sent, redacted. One line, bounded.
func personWords(payload []byte, key string) string {
	var p map[string]any
	if len(payload) == 0 || json.Unmarshal(payload, &p) != nil {
		return ""
	}
	s, _ := p[key].(string)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxPersonWords {
		s = string([]rune(s)[:maxPersonWords]) + "…"
	}
	return s
}

// maxMentionRunes caps a needs-person notification's Mention.
const maxMentionRunes = 64

// mentionWords is a needs_person payload's mention (#387): whitespace
// collapsed, '<' and '>' dropped (no Slack markup), at most
// maxMentionRunes runes, else "".
func mentionWords(payload []byte) string {
	s := strings.NewReplacer("<", "", ">", "").Replace(personWords(payload, "mention"))
	s = strings.TrimSuffix(s, "…")
	if utf8.RuneCountInString(s) > maxMentionRunes {
		return ""
	}
	return s
}

// stoppedList names the issues a halt stopped (#375), from its payload's
// identifiers (single tokens only), at most ten, then a count.
func stoppedList(payload []byte) string {
	var p struct {
		Identifiers []string `json:"identifiers"`
	}
	if len(payload) == 0 || json.Unmarshal(payload, &p) != nil || len(p.Identifiers) == 0 {
		return ""
	}
	var ids []string
	for _, id := range p.Identifiers {
		if len(ids) == 10 {
			break
		}
		if isPayloadWord(id) {
			ids = append(ids, id)
		}
	}
	out := "stopped " + strings.Join(ids, ", ")
	if more := len(p.Identifiers) - len(ids); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

func payloadWord(payload []byte, keys ...string) string {
	var p map[string]any
	if len(payload) == 0 || json.Unmarshal(payload, &p) != nil {
		return ""
	}
	for _, k := range keys {
		if s, _ := p[k].(string); isPayloadWord(s) {
			return s
		}
	}
	return ""
}

// isPayloadWord reports a single short token: letters, digits, _ and -.
func isPayloadWord(s string) bool {
	return s != "" && len(s) <= 40 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

// payloadHas reports whether the event payload sets key.
func payloadHas(payload []byte, key string) bool {
	var p map[string]json.RawMessage
	if len(payload) == 0 || json.Unmarshal(payload, &p) != nil {
		return false
	}
	_, ok := p[key]
	return ok
}
