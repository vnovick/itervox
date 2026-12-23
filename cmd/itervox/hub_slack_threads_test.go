package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/hub"
	"github.com/vnovick/itervox/internal/hub/slack"
)

// TestHubSlackThreadHookEnv (#376): with hub.slack.thread_per_issue a
// daemon's hooks read their issue's thread from the hub's thread store
// (~/.itervox/hub/slack_threads.json) as ITERVOX_SLACK_CHANNEL and
// ITERVOX_SLACK_THREAD_TS, matched by this daemon's workflow file; another
// member's issue of the same name, or threads off, gives nothing.
func TestHubSlackThreadHookEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := t.TempDir()
	workflow := filepath.Join(project, "WORKFLOW.md")
	other := filepath.Join(t.TempDir(), "WORKFLOW.md")
	now := time.Now().UTC()
	entries := []map[string]any{ // the older thread first, so a first match would pick it
		{"channel": "C0OLD", "project": "proj", "member": hub.MemberRef{Workflow: workflow}.Key(), "issue": "ENG-1", "ts": "1700000000.000001", "used": now.Add(-time.Hour)},
		{"channel": "U0DMME", "channelId": "D0DMME", "project": "proj", "member": hub.MemberRef{Workflow: workflow}.Key(), "issue": "ENG-1", "ts": "1700000000.000002", "used": now},
		{"channel": "C0OTHER", "project": "proj", "member": hub.MemberRef{Workflow: other}.Key(), "issue": "ENG-2", "ts": "1700000000.000003", "used": now},
	}
	data, err := json.Marshal(map[string]any{"threads": entries})
	require.NoError(t, err)
	dir := filepath.Join(home, ".itervox", "hub")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, slack.ThreadsFile), data, 0o600))

	cfg := &config.Config{}
	assert.Nil(t, hubSlackThreadHookEnv(cfg, workflow), "threads off: no hook source")

	cfg.Hub.Slack.ThreadPerIssue = true
	fn := hubSlackThreadHookEnv(cfg, workflow)
	require.NotNil(t, fn)
	assert.Equal(t, []string{"ITERVOX_SLACK_CHANNEL=D0DMME", "ITERVOX_SLACK_THREAD_TS=1700000000.000002"}, fn("ENG-1"),
		"the most recently used thread, in the conversation Slack posted in")
	assert.Nil(t, fn("ENG-2"), "another member's issue")
	assert.Nil(t, fn("ENG-9"))

	t.Chdir(project)
	assert.Equal(t, fn("ENG-1"), hubSlackThreadHookEnv(cfg, "WORKFLOW.md")("ENG-1"), "a relative workflow path is the same daemon")
}

// TestHubSlackKindsMatchTheHub (#376): the kinds hub.slack.mentions and
// reply_broadcast may name (config.HubNotificationKinds) are the hub's.
func TestHubSlackKindsMatchTheHub(t *testing.T) {
	assert.Equal(t, hub.NotificationKinds, config.HubNotificationKinds)
}

// TestHubSlackChannelGetsTheThreadSettings (#376): the daemon hands
// hub.slack's thread and mention settings to the Slack channel, its
// threads kept in the hub's state dir.
func TestHubSlackChannelGetsTheThreadSettings(t *testing.T) {
	sc := config.HubSlackConfig{ThreadPerIssue: true, ReplyBroadcast: []string{"run_failed"},
		Mentions: map[string][]string{"run_failed": {"U0ONCALL"}}, TopicMentions: map[string][]string{"product": {"U0PM"}}}
	got := hubSlackChannelConfig(sc, "xapp-x", "xoxb-x", "/state")
	assert.True(t, got.ThreadPerIssue)
	assert.Equal(t, filepath.Join("/state", slack.ThreadsFile), got.ThreadsPath)
	assert.Equal(t, sc.ReplyBroadcast, got.ReplyBroadcast)
	assert.Equal(t, sc.Mentions, got.Mentions)
	assert.Equal(t, sc.TopicMentions, got.TopicMentions)
}

// TestHubSlackThreadHookEnvLogsAnUnreadableStore (#376): a thread store
// that cannot be read leaves hooks without the thread and is logged, once
// per interval rather than once per hook.
func TestHubSlackThreadHookEnvLogsAnUnreadableStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".itervox", "hub")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, slack.ThreadsFile), []byte("{not json"), 0o600))
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg := &config.Config{}
	cfg.Hub.Slack.ThreadPerIssue = true
	fn := hubSlackThreadHookEnv(cfg, filepath.Join(t.TempDir(), "WORKFLOW.md"))
	assert.Nil(t, fn("ENG-1"))
	assert.Nil(t, fn("ENG-2"))
	assert.Equal(t, 1, strings.Count(logs.String(), "the hub's thread store could not be read"), logs.String())
	assert.Contains(t, logs.String(), "does not parse")
}
