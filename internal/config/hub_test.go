package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestHubConfigRoundTrip (#228): hub.enabled (default true), hub.port
// (default 8089) and hub.bind (default 127.0.0.1) parse, and invalid values
// are refused at load.
func TestHubConfigRoundTrip(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("")))
	require.NoError(t, err)
	assert.Equal(t, config.HubConfig{Enabled: true, Port: 8089, Bind: "127.0.0.1", Slack: config.HubSlackConfig{Drafts: config.HubSlackDraftsThread, ReplyBroadcast: config.DefaultHubSlackReplyBroadcast}}, cfg.Hub)

	cfg, err = config.Load(workflowWithContent(t, minimal("hub:\n  enabled: false\n  port: 9100\n  bind: 0.0.0.0\n")))
	require.NoError(t, err)
	assert.Equal(t, config.HubConfig{Enabled: false, Port: 9100, Bind: "0.0.0.0", Slack: config.HubSlackConfig{Drafts: config.HubSlackDraftsThread, ReplyBroadcast: config.DefaultHubSlackReplyBroadcast}}, cfg.Hub)

	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  port: 70000\n")))
	assert.ErrorContains(t, err, "hub.port")
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  bind: my.host.example\n")))
	assert.ErrorContains(t, err, "hub.bind")
}

// TestHubSlackConfigRoundTrip (#230): hub.slack.enabled (default false),
// allowed_users (default none: nobody may act), channels,
// default_channel and drafts (default thread) parse; an ID that is not a
// Slack ID, or a drafts value other than thread or personal, is refused
// at load.
func TestHubSlackConfigRoundTrip(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("")))
	require.NoError(t, err)
	assert.Equal(t, config.HubSlackConfig{Drafts: config.HubSlackDraftsThread, ReplyBroadcast: config.DefaultHubSlackReplyBroadcast}, cfg.Hub.Slack)

	cfg, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    enabled: true\n    allowed_users: [U012ABCDEF]\n"+
		"    channels:\n      alpha: C0ALPHA1\n    default_channel: U0DMME\n    drafts: personal\n")))
	require.NoError(t, err)
	assert.Equal(t, config.HubSlackConfig{Enabled: true, AllowedUsers: []string{"U012ABCDEF"},
		Channels: map[string]string{"alpha": "C0ALPHA1"}, DefaultChannel: "U0DMME", Drafts: config.HubSlackDraftsPersonal,
		ReplyBroadcast: config.DefaultHubSlackReplyBroadcast}, cfg.Hub.Slack)

	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    drafts: mine\n")))
	assert.ErrorContains(t, err, "hub.slack.drafts")

	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    allowed_users: [\"@vlad\"]\n")))
	assert.ErrorContains(t, err, "hub.slack.allowed_users")
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    allowed_users: [C0CHANNEL]\n")))
	assert.ErrorContains(t, err, "hub.slack.allowed_users")
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    channels:\n      alpha: \"#general\"\n")))
	assert.ErrorContains(t, err, "hub.slack.channels")
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    default_channel: general\n")))
	assert.ErrorContains(t, err, "hub.slack.default_channel")
}

// TestHubSlackThreadAndMentionConfig (#376): thread_per_issue (default
// off), reply_broadcast (default input_required and guardrail_approval;
// [] for none), mentions and topic_mentions parse; a mention that is not
// a Slack user or user group ID, a name that is not a kind or topic, or a
// value that is not a list is refused at load and on a settings save.
func TestHubSlackThreadAndMentionConfig(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    thread_per_issue: true\n    reply_broadcast: [run_failed]\n"+
		"    mentions:\n      input_required: [U0PRODUCT, S0ARCHTEAM]\n      run_failed: [W0ONCALL]\n"+
		"    topic_mentions:\n      architecture: [U0ARCHITECT]\n")))
	require.NoError(t, err)
	s := cfg.Hub.Slack
	assert.True(t, s.ThreadPerIssue)
	assert.Equal(t, []string{"run_failed"}, s.ReplyBroadcast)
	assert.Equal(t, map[string][]string{"input_required": {"U0PRODUCT", "S0ARCHTEAM"}, "run_failed": {"W0ONCALL"}}, s.Mentions)
	assert.Equal(t, map[string][]string{"architecture": {"U0ARCHITECT"}}, s.TopicMentions)

	cfg, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    reply_broadcast: []\n")))
	require.NoError(t, err)
	assert.Empty(t, cfg.Hub.Slack.ReplyBroadcast, "[] broadcasts nothing")
	assert.False(t, cfg.Hub.Slack.ThreadPerIssue)

	for _, bad := range []string{
		"    mentions:\n      input_required: [\"@ann\"]\n",
		"    mentions:\n      input_required: [C0CHANNEL]\n",
		"    mentions:\n      input_required: [\"<!channel>\"]\n",
		"    mentions:\n      input_required: U0PRODUCT\n",
		"    mentions:\n      Input Required: [U0PRODUCT]\n",
		"    topic_mentions:\n      product: [u0lower]\n",
		"    mentions:\n      input_requried: [U0PRODUCT]\n",
	} {
		_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n"+bad)))
		assert.ErrorContains(t, err, "hub.slack.", bad)
	}
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    reply_broadcast: [\"Not A Kind\"]\n")))
	assert.ErrorContains(t, err, "hub.slack.reply_broadcast")
	_, err = config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    reply_broadcast: [input_requried]\n")))
	assert.ErrorContains(t, err, "hub.slack.reply_broadcast")

	require.NoError(t, config.ValidateSettingValue("hub.slack.mentions", map[string]any{"input_required": []any{"U0PRODUCT"}}))
	assert.ErrorContains(t, config.ValidateSettingValue("hub.slack.mentions", map[string]any{"input_required": []any{"<!here>"}}), "hub.slack.mentions")
	assert.ErrorContains(t, config.ValidateSettingValue("hub.slack.topic_mentions", map[string]any{"product": "U0PRODUCT"}), "hub.slack.topic_mentions")
	assert.ErrorContains(t, config.ValidateSettingValue("hub.slack.reply_broadcast", []any{"input_requried"}), "hub.slack.reply_broadcast")
	require.NoError(t, config.ValidateSettingValue("hub.slack.reply_broadcast", []any{}))
}

// TestHubSlackReplyBroadcastShapes (#376): reply_broadcast must be a list;
// a scalar is refused (never read as the defaults), and config explain
// reports the value in effect: [] as none, unset as the defaults.
func TestHubSlackReplyBroadcastShapes(t *testing.T) {
	_, err := config.Load(workflowWithContent(t, minimal("hub:\n  slack:\n    reply_broadcast: run_failed\n")))
	assert.ErrorContains(t, err, "hub.slack.reply_broadcast must be a list")

	explained := func(body string) any {
		settings, err := config.Explain(workflowWithContent(t, minimal(body)))
		require.NoError(t, err)
		for _, s := range settings {
			if s.Key == "hub.slack.reply_broadcast" {
				return s.Value
			}
		}
		t.Fatalf("hub.slack.reply_broadcast not explained")
		return nil
	}
	assert.Equal(t, []string{}, explained("hub:\n  slack:\n    reply_broadcast: []\n"), "[] is none, as loaded")
	assert.Equal(t, []string{"run_failed"}, explained("hub:\n  slack:\n    reply_broadcast: [run_failed]\n"))
	assert.Equal(t, config.DefaultHubSlackReplyBroadcast, explained(""))
}
