package config

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
)

// Hub defaults (#228).
const (
	// DefaultHubPort is hub.port when unset; when it is busy the hub takes
	// the next free port and records it in the hub lock.
	DefaultHubPort = 8089
	// DefaultHubBind is hub.bind when unset: loopback only.
	DefaultHubBind = "127.0.0.1"
)

// HubConfig is the `hub` section (#228): whether this daemon takes part in
// the machine's itervox hub, and where the hub listens when this daemon is
// the one serving it. Machine-wide in practice, so it belongs in the user
// settings layer (~/.itervox/settings.jsonc); the daemon that wins the hub
// election uses its own values. Read at startup only (a reload does not
// move the hub).
type HubConfig struct {
	// Enabled (hub.enabled, default true) lets this daemon become the hub
	// or join it as a member. False is the same as --no-hub.
	Enabled bool
	// Port (hub.port, default 8089) is the hub's port; 0 lets the OS pick.
	Port int
	// Bind (hub.bind, default 127.0.0.1) is the hub's listen address.
	// Every hub route except the health probe needs a hub token, so
	// exposing it (0.0.0.0, a Tailscale address) is safe with tokens only.
	Bind string
	// Slack is hub.slack (#230): the hub's Slack channel through the
	// user's own Slack app over Socket Mode.
	Slack HubSlackConfig
}

// HubSlackConfig is hub.slack (#230). The tokens are not settings: they
// live in ~/.itervox/hub/.env (`itervox hub slack setup`). Read at startup.
type HubSlackConfig struct {
	// Enabled (hub.slack.enabled, default false) registers the Slack
	// channel when this daemon serves the hub (it also needs both tokens).
	Enabled bool
	// AllowedUsers (hub.slack.allowed_users) are the Slack user IDs that
	// may reply, approve, reject and steer from Slack. Empty: nobody (fail
	// closed); messages are alerts only.
	AllowedUsers []string
	// Channels (hub.slack.channels) maps a hub project name to the Slack
	// channel ID (or user ID, for a DM from the app) its messages go to.
	Channels map[string]string
	// DefaultChannel (hub.slack.default_channel) serves every project
	// without its own channel. Empty: such projects are not posted.
	DefaultChannel string
	// Drafts (hub.slack.drafts, default "thread") is where a drafted
	// answer goes: "thread", a ready-to-send reply in the question's
	// thread; or "personal", an unsent draft in the own message box of
	// each allowed person who signed in (`itervox hub slack connect`),
	// with the first thread message from an allowed person taken as the
	// answer. Load-time, not in the cfgMu allowlist.
	Drafts string
	// ThreadPerIssue (hub.slack.thread_per_issue, default false, #376)
	// posts an issue's first notification in a channel as a thread's
	// parent and every later one for that issue as a reply in it. Off,
	// every notification is its own top-level message. Load-time.
	ThreadPerIssue bool
	// ReplyBroadcast (hub.slack.reply_broadcast, #376) are the
	// notification kinds whose thread replies are also sent to the
	// channel; default input_required and guardrail_approval. Only read
	// with ThreadPerIssue.
	ReplyBroadcast []string
	// Mentions (hub.slack.mentions, #376) maps a notification kind to the
	// Slack user (U…, W…) or user group (S…) IDs its posts mention.
	Mentions map[string][]string
	// TopicMentions (hub.slack.topic_mentions, #376) maps a question's
	// topic (its last line "needs: <topic>") to the IDs an input request
	// on that topic mentions instead of its kind's.
	TopicMentions map[string][]string
}

// DefaultHubSlackReplyBroadcast is hub.slack.reply_broadcast when unset:
// the requests that wait on a person are never hidden in a thread.
var DefaultHubSlackReplyBroadcast = []string{"input_required", "guardrail_approval", "plan_questions"}

// slackMentionIDRe is a Slack user (U…, W…) or user group (S…) ID: the
// only values hub.slack.mentions and topic_mentions take.
var slackMentionIDRe = regexp.MustCompile(`^[UWS][A-Z0-9]{2,30}$`)

// slackKeyRe is a topic name.
var slackKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// HubNotificationKinds are the hub's notification kinds, which
// hub.slack.reply_broadcast and hub.slack.mentions name. They are
// hub.NotificationKinds, which this package cannot import (pinned by
// cmd/itervox's TestHubSlackKindsMatchTheHub).
var HubNotificationKinds = []string{
	"input_required", "guardrail_approval", "input_suggested", "plan_questions", "plan_answered", "needs_person", "run_failed", "review_verdict",
	"pr_merged", "lesson_proposed", "brief_proposed", "dispatch_paused", "halted", "issue_stopped", "systemic_fault",
}

// hub.slack.drafts values.
const (
	HubSlackDraftsThread   = "thread"
	HubSlackDraftsPersonal = "personal"
)

// slackIDRe is a Slack channel, group, DM or user ID.
var slackIDRe = regexp.MustCompile(`^[CGDUW][A-Z0-9]{2,30}$`)

// parseHubConfig reads the hub section.
func parseHubConfig(m map[string]any) (HubConfig, error) {
	h := HubConfig{
		Enabled: boolField(m, "enabled", true),
		Port:    intField(m, "port", DefaultHubPort),
		Bind:    strings.TrimSpace(strField(m, "bind", DefaultHubBind)),
	}
	if h.Port < 0 || h.Port > 65535 {
		return h, fmt.Errorf("config: hub.port must be between 0 and 65535 (got %d)", h.Port)
	}
	if h.Bind != "localhost" && net.ParseIP(h.Bind) == nil {
		return h, fmt.Errorf("config: hub.bind must be an IP address or localhost (got %q)", h.Bind)
	}
	var err error
	h.Slack, err = parseHubSlackConfig(nestedMap(m, "slack"))
	return h, err
}

// parseHubSlackConfig reads hub.slack; every ID must look like a Slack ID.
func parseHubSlackConfig(m map[string]any) (HubSlackConfig, error) {
	s := HubSlackConfig{
		Enabled:        boolField(m, "enabled", false),
		AllowedUsers:   strSliceField(m, "allowed_users", nil),
		Channels:       stringMapField(m, "channels", nil),
		DefaultChannel: strings.TrimSpace(strField(m, "default_channel", "")),
		Drafts:         strings.TrimSpace(strField(m, "drafts", HubSlackDraftsThread)),
		ThreadPerIssue: boolField(m, "thread_per_issue", false),
	}
	var err error
	if s.ReplyBroadcast, err = parseReplyBroadcast(m); err != nil {
		return s, err
	}
	if s.Mentions, err = parseSlackMentions(m, "mentions"); err != nil {
		return s, err
	}
	if s.TopicMentions, err = parseSlackMentions(m, "topic_mentions"); err != nil {
		return s, err
	}
	if s.Drafts != HubSlackDraftsThread && s.Drafts != HubSlackDraftsPersonal {
		return s, fmt.Errorf("config: hub.slack.drafts must be %q or %q (got %q)", HubSlackDraftsThread, HubSlackDraftsPersonal, s.Drafts)
	}
	for i, u := range s.AllowedUsers {
		u = strings.TrimSpace(u)
		s.AllowedUsers[i] = u
		if !slackIDRe.MatchString(u) || (u[0] != 'U' && u[0] != 'W') {
			return s, fmt.Errorf("config: hub.slack.allowed_users: %q is not a Slack user ID (U…)", u)
		}
	}
	for project, ch := range s.Channels {
		if !slackIDRe.MatchString(ch) {
			return s, fmt.Errorf("config: hub.slack.channels.%s: %q is not a Slack channel or user ID", project, ch)
		}
	}
	if s.DefaultChannel != "" && !slackIDRe.MatchString(s.DefaultChannel) {
		return s, fmt.Errorf("config: hub.slack.default_channel: %q is not a Slack channel or user ID", s.DefaultChannel)
	}
	return s, nil
}

// parseReplyBroadcast reads hub.slack.reply_broadcast (#376): a list of
// notification kinds, the defaults when unset, none for []. Anything else
// is refused, and the value in effect is what config explain reports.
func parseReplyBroadcast(m map[string]any) ([]string, error) {
	out := slices.Clone(DefaultHubSlackReplyBroadcast)
	if v, ok := m["reply_broadcast"]; ok && v != nil {
		raw, isList := v.([]any)
		if !isList {
			return nil, fmt.Errorf("config: hub.slack.reply_broadcast must be a list of notification kinds (got %T)", v)
		}
		out = make([]string, 0, len(raw))
		for _, e := range raw {
			k, _ := e.(string)
			if k = strings.TrimSpace(k); !slices.Contains(HubNotificationKinds, k) {
				return nil, fmt.Errorf("config: hub.slack.reply_broadcast: %v is not a notification kind (%s)", e, strings.Join(HubNotificationKinds, ", "))
			}
			out = append(out, k)
		}
	}
	noteSetting(m, "reply_broadcast", out)
	return out, nil
}

// parseSlackMentions reads hub.slack.mentions or topic_mentions (#376): an
// object of kind (or topic) to a list of Slack user or user group IDs.
// Anything else is refused, so a typo never becomes a wrong mention.
func parseSlackMentions(m map[string]any, key string) (map[string][]string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		noteSetting(m, key, map[string][]string{})
		return nil, nil
	}
	raw := nestedMapValue(m, key)
	if _, isMap := v.(map[string]any); !isMap {
		if _, isAnyMap := v.(map[any]any); !isAnyMap {
			return nil, fmt.Errorf("config: hub.slack.%s must be an object of name to a list of Slack IDs (got %T)", key, v)
		}
	}
	out := make(map[string][]string, len(raw))
	for name, ids := range raw {
		switch {
		case key == "mentions" && !slices.Contains(HubNotificationKinds, name):
			return nil, fmt.Errorf("config: hub.slack.mentions: %q is not a notification kind (%s)", name, strings.Join(HubNotificationKinds, ", "))
		case !slackKeyRe.MatchString(name):
			return nil, fmt.Errorf("config: hub.slack.%s: %q is not a topic (lower case letters, digits, _ and -)", key, name)
		}
		list, isList := ids.([]any)
		if !isList {
			return nil, fmt.Errorf("config: hub.slack.%s.%s must be a list of Slack user (U…) or user group (S…) IDs", key, name)
		}
		for _, id := range list {
			s, _ := id.(string)
			if s = strings.TrimSpace(s); !slackMentionIDRe.MatchString(s) {
				return nil, fmt.Errorf("config: hub.slack.%s.%s: %v is not a Slack user (U…) or user group (S…) ID", key, name, id)
			}
			out[name] = append(out[name], s)
		}
	}
	noteSetting(m, key, out)
	return out, nil
}
