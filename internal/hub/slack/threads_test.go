package slack

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/hub"
)

// Tests of one thread per issue and mentions (#376).

func alertNotification(kind, project, identifier string) hub.Notification {
	n := inputNotification(project, identifier)
	n.Kind, n.Urgent, n.Title = kind, false, identifier+" "+kind
	return n
}

// size is how many threads s stores.
func (s *threadStore) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// threadRig is a rig with hub.slack.thread_per_issue on, its threads in
// path.
func threadRig(t *testing.T, path string, tweak func(*Config), projects ...string) *rig {
	t.Helper()
	return newRig(t, func(c *Config) {
		c.Channels = map[string]string{"alpha": "C0ALPHA", "beta": "C0ALPHA"}
		c.ThreadPerIssue, c.ThreadsPath = true, path
		c.ReplyBroadcast = []string{hub.KindInputRequired, hub.KindGuardrailApproval}
		if tweak != nil {
			tweak(c)
		}
	}, projects...)
}

// bodyKeys are the top-level keys of a posted request body.
func bodyKeys(t *testing.T, m postedMsg) []string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(m.Raw), &body))
	var keys []string
	for k := range body {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// TestSlackThreadPerIssueOffIsUnchanged: with thread_per_issue off (the
// default) every notification is its own top-level message, byte for byte
// what it was: no thread_ts, no reply_broadcast, and the same bytes whether
// or not the other thread settings are set. No thread file is written.
func TestSlackThreadPerIssueOffIsUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	plain := newRig(t, func(c *Config) { c.DefaultChannel = "C0OPS" }, "alpha")
	tuned := newRig(t, func(c *Config) {
		c.DefaultChannel, c.ThreadsPath = "C0OPS", path
		c.ReplyBroadcast = []string{hub.KindRunFailed}
	}, "alpha")
	sends := []hub.Notification{
		alertNotification(hub.KindRunFailed, "alpha", "ENG-1"),
		alertNotification(hub.KindPRMerged, "alpha", "ENG-1"),
		alertNotification(hub.KindRunFailed, "alpha", "ENG-1"),
		{Channel: hub.ChannelSlack, Kind: hub.NotificationDigest, Project: "alpha", Title: "2 updates", Items: []hub.Notification{
			alertNotification(hub.KindReviewVerdict, "alpha", "ENG-1"), alertNotification(hub.KindRunFailed, "alpha", "ENG-2")}},
	}
	for _, n := range sends {
		plain.send(n)
		tuned.send(n)
	}
	a, _, _, _ := plain.slack.snapshot()
	b, _, _, _ := tuned.slack.snapshot()
	require.Len(t, a, len(sends))
	require.Len(t, b, len(sends))
	for i := range a {
		assert.Equal(t, a[i].Raw, b[i].Raw, "post %d", i)
		assert.Equal(t, []string{"blocks", "channel", "text", "unfurl_links", "unfurl_media"}, bodyKeys(t, a[i]))
	}

	// An input request too: top-level, no thread keys.
	plain.members.project("alpha").set(func() { plain.members.project("alpha").pending["ENG-3"] = "Which port?" })
	plain.send(inputNotification("alpha", "ENG-3"))
	plain.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-3"))
	posts, _, _, _ := plain.slack.snapshot()
	for _, p := range posts {
		assert.Empty(t, p.ThreadTS)
		assert.NotContains(t, p.Raw, "reply_broadcast")
	}
	_, err := os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist, "no thread file while threads are off")
}

// TestSlackThreadPerIssueRepliesInTheIssuesThread: the first notification
// for an issue starts a thread; the second and third are replies with the
// first one's ts (an approval and a later input request also sent to the
// channel, a failed run not); another issue starts its own thread; a
// digest stays top-level.
func TestSlackThreadPerIssueRepliesInTheIssuesThread(t *testing.T) {
	r := threadRig(t, filepath.Join(t.TempDir(), ThreadsFile), nil, "alpha", "beta")
	alpha := r.members.project("alpha")
	alpha.set(func() { alpha.pending["ENG-1"] = "Which database?" })

	r.send(inputNotification("alpha", "ENG-1"))
	first := r.lastPost()
	assert.Empty(t, first.ThreadTS, "the first notification is the thread's parent")
	assert.False(t, first.ReplyBroadcast)

	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	second := r.lastPost()
	assert.Equal(t, first.TS, second.ThreadTS)
	assert.False(t, second.ReplyBroadcast, "a failed run stays in the thread")
	assert.NotContains(t, second.Raw, "reply_broadcast")

	alpha.set(func() { alpha.pending["ENG-1"], alpha.approve["ENG-1"] = "Agent wants to run: `vercel --prod`", true })
	r.send(approvalNotification("alpha", "ENG-1"))
	third := r.lastPost()
	assert.Equal(t, first.TS, third.ThreadTS)
	assert.True(t, third.ReplyBroadcast, "an approval is also sent to the channel")

	alpha.set(func() { alpha.pending["ENG-1"], alpha.approve["ENG-1"] = "Which region?", false })
	r.send(inputNotification("alpha", "ENG-1"))
	fourth := r.lastPost()
	assert.Equal(t, first.TS, fourth.ThreadTS)
	assert.True(t, fourth.ReplyBroadcast, "an input request in the thread is also sent to the channel")
	assert.Contains(t, fourth.Raw, `"reply_broadcast":true`)

	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-2"))
	other := r.lastPost()
	assert.Empty(t, other.ThreadTS, "another issue starts its own thread")
	r.send(alertNotification(hub.KindPRMerged, "alpha", "ENG-2"))
	assert.Equal(t, other.TS, r.lastPost().ThreadTS)

	// The same identifier in another project sharing the channel is
	// another issue.
	r.send(alertNotification(hub.KindRunFailed, "beta", "ENG-1"))
	assert.Empty(t, r.lastPost().ThreadTS)

	r.send(hub.Notification{Channel: hub.ChannelSlack, Kind: hub.NotificationDigest, Project: "alpha", Title: "2 updates",
		Items: []hub.Notification{alertNotification(hub.KindReviewVerdict, "alpha", "ENG-1"), alertNotification(hub.KindReviewVerdict, "alpha", "ENG-2")}})
	digest := r.lastPost()
	assert.Empty(t, digest.ThreadTS, "a digest stays top-level")
	assert.NotContains(t, digest.Raw, "reply_broadcast")
}

// TestSlackThreadPerIssueSurvivesARestart: the threads are kept in the
// hub's state dir, so a restarted hub replies in the same thread, and a
// member finds its issue's thread there (ThreadOf, the hooks' source).
func TestSlackThreadPerIssueSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	r := threadRig(t, path, nil, "alpha")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()
	r.stop()

	info, err := os.Stat(path)
	require.NoError(t, err)
	if os.PathSeparator == '/' {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	channel, ts, ok, err := ThreadOf(path, "/work/alpha/WORKFLOW.md", "ENG-1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "C0ALPHA", channel)
	assert.Equal(t, parent.TS, ts)
	_, _, ok, _ = ThreadOf(path, "/work/other/WORKFLOW.md", "ENG-1")
	assert.False(t, ok, "another member's issue of the same name has no thread")
	_, _, ok, _ = ThreadOf(path, "/work/alpha/WORKFLOW.md", "ENG-9")
	assert.False(t, ok)

	again := threadRig(t, path, nil, "alpha")
	again.send(alertNotification(hub.KindPRMerged, "alpha", "ENG-1"))
	assert.Equal(t, parent.TS, again.lastPost().ThreadTS, "the restarted hub replies in the stored thread")
}

// TestSlackThreadNotFoundStartsANewThread: a reply Slack refuses because
// the thread's parent is gone (thread_not_found) is posted as a new
// thread's parent instead, the stored ts is replaced, and later posts reply
// in the new thread. The post is never lost.
func TestSlackThreadNotFoundStartsANewThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	r := threadRig(t, path, nil, "alpha")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	old := r.lastPost()
	r.slack.mu.Lock()
	r.slack.gone = map[string]bool{old.TS: true}
	r.slack.mu.Unlock()

	r.send(alertNotification(hub.KindPRMerged, "alpha", "ENG-1"))
	replaced := r.lastPost()
	assert.Empty(t, replaced.ThreadTS, "the post starts a new thread")
	assert.NotEqual(t, old.TS, replaced.TS)
	assert.Contains(t, replaced.Text, "pr_merged", "the post itself, not lost")
	_, ts, ok, _ := ThreadOf(path, "/work/alpha/WORKFLOW.md", "ENG-1")
	require.True(t, ok)
	assert.Equal(t, replaced.TS, ts, "the stored ts is replaced")

	r.send(alertNotification(hub.KindReviewVerdict, "alpha", "ENG-1"))
	assert.Equal(t, replaced.TS, r.lastPost().ThreadTS)
	posts, _, _, _ := r.slack.snapshot()
	assert.Len(t, posts, 3, "the refused reply is not a post")
	assert.Contains(t, r.logs.String(), "the issue's thread is gone")
}

// TestSlackThreadOtherErrorsAreNotANewThread: a reply that fails for any
// other reason is retried by the hub (or dropped when permanent), never
// turned into a second thread.
func TestSlackThreadOtherErrorsAreNotANewThread(t *testing.T) {
	r := threadRig(t, filepath.Join(t.TempDir(), ThreadsFile), nil, "alpha")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()
	r.slack.failPosts.Store(1)
	err := r.ch.Send(t.Context(), alertNotification(hub.KindPRMerged, "alpha", "ENG-1"))
	require.Error(t, err, "a server error is returned for the hub to retry")
	r.send(alertNotification(hub.KindPRMerged, "alpha", "ENG-1"))
	assert.Equal(t, parent.TS, r.lastPost().ThreadTS)
	posts, _, _, _ := r.slack.snapshot()
	assert.Len(t, posts, 2)
}

// TestSlackThreadRequestsKeepTheirChecks: a reply box and Approve/Reject
// buttons posted inside an issue's thread still reach provide-input with
// the same signed values and checks: a forged value and a replayed one are
// refused.
func TestSlackThreadRequestsKeepTheirChecks(t *testing.T) {
	r := threadRig(t, filepath.Join(t.TempDir(), ThreadsFile), nil, "alpha", "beta")
	alpha, beta := r.members.project("alpha"), r.members.project("beta")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()

	alpha.set(func() { alpha.pending["ENG-1"] = "Which colour?" })
	r.send(inputNotification("alpha", "ENG-1"))
	question := r.lastPost()
	require.Equal(t, parent.TS, question.ThreadTS, "the question is in the issue's thread")
	box := control(t, question, actionReply)
	r.click("e1", "U0ALLOWED", actionReply, box, "Blue", question)
	writes := r.waitWrites(alpha, 1)
	assert.Equal(t, "/api/v1/issues/ENG-1/provide-input", writes[0].Path)
	assert.JSONEq(t, `{"message":"Blue","via":"slack"}`, writes[0].Body)
	r.click("e2", "U0ALLOWED", actionReply, box, "Red", question)
	assert.Equal(t, msgHandled, r.waitResponses(1)[0], "a replayed value acts on nothing")

	alpha.set(func() {
		alpha.pending["ENG-1"], alpha.approve["ENG-1"] = "Agent wants to run: `git push --force`", true
	})
	beta.set(func() { beta.pending["ENG-1"], beta.approve["ENG-1"] = "Agent wants to run: `git push --force`", true })
	r.send(approvalNotification("alpha", "ENG-1"))
	approval := r.lastPost()
	require.Equal(t, parent.TS, approval.ThreadTS)
	value := control(t, approval, actionApprove)
	forged, err := r.ch.sign(action{Kind: kindApproval, Project: "beta", MemberKey: beta.ref.Key(), Identifier: "ENG-1",
		RunID: "run-ENG-1", Expires: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	_, sig := splitSigned(value)
	payload, _ := splitSigned(forged)
	r.click("e3", "U0ALLOWED", actionApprove, "", valuePrefix+payload+"."+sig, approval)
	assert.Equal(t, msgBadValue, r.waitResponses(2)[1], "a forged value is refused")

	r.click("e4", "U0ALLOWED", actionApprove, "", value, approval)
	writes = r.waitWrites(alpha, 2)
	assert.JSONEq(t, `{"message":"approve","via":"slack"}`, writes[1].Body)
	r.click("e5", "U0ALLOWED", actionApprove, "", value, approval)
	assert.Equal(t, msgHandled, r.waitResponses(3)[2])
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, alpha.writes(), 2)
	assert.Empty(t, beta.writes())
}

// splitSigned is a signed value's payload and signature.
func splitSigned(value string) (payload, sig string) {
	payload, sig, _ = strings.Cut(strings.TrimPrefix(value, valuePrefix), ".")
	return payload, sig
}

// TestSlackThreadAnswerInTheIssuesThread (drafts: personal): with the
// question a reply in its issue's thread, a message in that thread is its
// answer, as when the question is the thread's parent.
func TestSlackThreadAnswerInTheIssuesThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	r, _, _ := newPersonalRig(t, func(c *Config) { c.ThreadPerIssue, c.ThreadsPath = true, path }, "alpha")
	alpha := r.members.project("alpha")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()
	question := askQuestion(t, r, "ENG-1", "Which database?")
	require.Equal(t, parent.TS, question.ThreadTS)

	r.event("e1", threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "Postgres"))
	writes := r.waitWrites(alpha, 1)
	assert.JSONEq(t, `{"message":"Postgres","via":"slack"}`, writes[0].Body)
}

// TestSlackPersonalDraftGoesInTheIssuesThread (drafts: personal): with the
// question a reply in its issue's thread, each person's draft is placed in
// that thread, not under the reply.
func TestSlackPersonalDraftGoesInTheIssuesThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	r, mcp, book := newPersonalRig(t, func(c *Config) { c.ThreadPerIssue, c.ThreadsPath = true, path }, "alpha")
	book.set("U0ALLOWED", testUserToken)
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()
	question := askThenDraft(t, r)
	require.Equal(t, parent.TS, question.ThreadTS)
	drafts, _, _, _ := mcp.snapshot()
	require.Len(t, drafts, 1)
	assert.Equal(t, parent.TS, drafts[0].ThreadTS)
}

// TestSlackThreadConcurrentPostsStartOneThread: posts about one issue at
// once start exactly one thread; every other post is a reply in it.
func TestSlackThreadConcurrentPostsStartOneThread(t *testing.T) {
	r := threadRig(t, filepath.Join(t.TempDir(), ThreadsFile), nil, "alpha")
	r.slack.mu.Lock()
	r.slack.postDelay = 30 * time.Millisecond
	r.slack.mu.Unlock()
	const n = 8
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			kind := hub.KindRunFailed
			if i%2 == 1 {
				kind = hub.KindReviewVerdict
			}
			assert.NoError(t, r.ch.Send(t.Context(), alertNotification(kind, "alpha", "ENG-1")))
		})
	}
	wg.Wait()
	posts, _, _, _ := r.slack.snapshot()
	require.Len(t, posts, n)
	var parents []string
	for _, p := range posts {
		if p.ThreadTS == "" {
			parents = append(parents, p.TS)
		}
	}
	require.Len(t, parents, 1, "exactly one thread parent")
	for _, p := range posts {
		if p.TS != parents[0] {
			assert.Equal(t, parents[0], p.ThreadTS)
		}
	}
	assert.Equal(t, 1, r.ch.threads.size())
	r.ch.threads.mu.Lock()
	assert.Empty(t, r.ch.threads.locks, "no lock is left behind")
	r.ch.threads.mu.Unlock()
}

// TestSlackThreadStoreIsBoundedAndPruned: a thread unused for longer than
// the store keeps is pruned (on load too), and past the bound the least
// recently used goes; the file never holds more.
func TestSlackThreadStoreIsBoundedAndPruned(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := loadThreadStore(path, clock, log)
	assert.Equal(t, maxThreads, s.limit, "bounded by default")
	const limit = 50
	s.limit = limit
	entry := func(i int) threadEntry {
		return threadEntry{Channel: "C0ALPHA", Project: "alpha", Member: "m", Issue: fmt.Sprintf("ENG-%d", i), TS: fmt.Sprintf("1700000000.%06d", i)}
	}
	s.put(entry(0))
	now = now.Add(time.Minute)
	for i := 1; i <= limit; i++ {
		s.put(entry(i))
	}
	assert.Equal(t, limit, s.size(), "bounded")
	assert.Empty(t, s.get(entry(0).key()), "the least recently used went first")
	assert.NotEmpty(t, s.get(entry(1).key()))
	list, err := readThreads(path)
	require.NoError(t, err)
	assert.Len(t, list, limit, "the file is bounded too")

	now = now.Add(threadMaxAge + time.Hour)
	assert.Empty(t, s.get(entry(5).key()), "too old to reply in")
	reloaded := loadThreadStore(path, clock, log)
	assert.Equal(t, 0, reloaded.size(), "pruned on load")
	reloaded.put(entry(7))
	list, err = readThreads(path)
	require.NoError(t, err)
	assert.Len(t, list, 1)

	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	assert.Equal(t, 0, loadThreadStore(path, clock, log).size(), "an unreadable file starts over")
}

// TestThreadOfReportsAnUnreadableStore: ThreadOf finds a stored thread,
// and says why when the file is there but cannot be read; no file is no
// thread and no error.
func TestThreadOfReportsAnUnreadableStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	_, _, ok, err := ThreadOf(path, "/w/WORKFLOW.md", "ENG-1")
	assert.False(t, ok)
	require.NoError(t, err, "no file yet")

	s := loadThreadStore(path, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.put(threadEntry{Channel: "C0ALPHA", Project: "alpha", Member: hub.MemberRef{Workflow: "/w/WORKFLOW.md"}.Key(), Issue: "ENG-1", TS: "1700000000.000001"})
	channel, ts, ok, err := ThreadOf(path, "/w/WORKFLOW.md", "ENG-1")
	require.NoError(t, err)
	require.True(t, ok, "stored, so found")
	assert.Equal(t, "C0ALPHA", channel)
	assert.Equal(t, "1700000000.000001", ts)

	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, _, ok, err = ThreadOf(path, "/w/WORKFLOW.md", "ENG-1")
	assert.False(t, ok, "the same thread is not found in an unreadable file")
	assert.ErrorContains(t, err, "does not parse")
}

// TestSlackMentionsOnlyValidIDs: hub.slack.mentions mentions a kind's
// Slack user (U…, W…) and user group (S…) IDs; anything else is never
// rendered, so a malformed ID mentions nobody. A question's topic picks
// topic_mentions' IDs (an unknown topic falls back to the kind's), and a
// question's own text never becomes a mention.
func TestSlackMentionsOnlyValidIDs(t *testing.T) {
	r := newRig(t, func(c *Config) {
		c.DefaultChannel = "C0OPS"
		c.Mentions = map[string][]string{
			hub.KindInputRequired: {"U0PRODUCT", "S0ARCHTEAM", "U0PRODUCT"},
			hub.KindRunFailed:     {"@ann", "<!channel>", "u0lower", "U0", "C0CHANNEL", "U0BAD ID"},
			hub.KindPRMerged:      {"W0ONCALL", "<!here>"},
		}
		c.TopicMentions = map[string][]string{"architecture": {"U0ARCHITECT"}, "empty": {"bad"}}
	}, "alpha")
	alpha := r.members.project("alpha")

	alpha.set(func() { alpha.pending["ENG-1"] = "Which database? cc <@U0EVIL> <!channel>" })
	r.send(inputNotification("alpha", "ENG-1"))
	msg := r.lastPost()
	text := fmt.Sprint(msg.Blocks)
	assert.Equal(t, "For <@U0PRODUCT> <!subteam^S0ARCHTEAM>", mentionLine(msg), "each valid ID once")
	assert.NotContains(t, text, "<@U0EVIL>", "a question's text never mentions")
	assert.NotContains(t, text, "<!channel>")
	assert.Equal(t, "section", msg.Blocks[1]["type"], "under the title")

	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	failed := fmt.Sprint(r.lastPost().Blocks)
	assert.NotContains(t, failed, "For ", "a malformed ID mentions nobody")
	assert.NotContains(t, failed, "<@")
	assert.NotContains(t, failed, "<!")

	r.send(alertNotification(hub.KindPRMerged, "alpha", "ENG-1"))
	merged := fmt.Sprint(r.lastPost().Blocks)
	assert.Equal(t, "For <@W0ONCALL>", mentionLine(r.lastPost()))
	assert.NotContains(t, merged, "<!here>")

	r.send(alertNotification(hub.KindReviewVerdict, "alpha", "ENG-1"))
	assert.NotContains(t, fmt.Sprint(r.lastPost().Blocks), "For ", "a kind without mentions mentions nobody")

	alpha.set(func() { alpha.pending["ENG-2"] = "Monolith or services?\nneeds: Architecture" })
	r.send(inputNotification("alpha", "ENG-2"))
	topic := fmt.Sprint(r.lastPost().Blocks)
	assert.Equal(t, "For <@U0ARCHITECT>", mentionLine(r.lastPost()), "the topic's people")
	assert.NotContains(t, topic, "U0PRODUCT")

	for _, q := range []string{"Which colour?\nneeds: marketing", "Which colour?\nneeds: empty", "needs: architecture\nWhich colour?"} {
		alpha.set(func() { alpha.pending["ENG-3"] = q })
		r.send(inputNotification("alpha", "ENG-3"))
		assert.Equal(t, "For <@U0PRODUCT> <!subteam^S0ARCHTEAM>", mentionLine(r.lastPost()), "falls back to the kind's: %q", q)
	}
}

// mentionLine is the text of a post's second block, where a mention goes
// ("" when it is not a "For …" line).
func mentionLine(m postedMsg) string {
	if len(m.Blocks) < 2 {
		return ""
	}
	text, _ := m.Blocks[1]["text"].(map[string]any)
	s, _ := text["text"].(string)
	if !strings.HasPrefix(s, "For ") {
		return ""
	}
	return s
}

// TestQuestionTopic: only a last line "needs: <topic>" names a topic.
func TestQuestionTopic(t *testing.T) {
	for q, want := range map[string]string{
		"Which DB?\nneeds: product":       "product",
		"Which DB?\nNeeds:Architecture  ": "architecture",
		"Which DB?\nneeds: product\n\n":   "product",
		"needs: product\nWhich DB?":       "",
		"Which DB? needs: product":        "",
		"Which DB?\nneeds: <@U0EVIL>":     "",
		"Which DB?\nneeds: two words":     "",
		"":                                "",
	} {
		assert.Equal(t, want, questionTopic(q), "%q", q)
	}
}

// TestThreadedPostsAndKeys: only a post about one issue is threaded (a
// digest or a test never is, even one naming an issue), and an issue's
// thread is its channel's, project's, member's and identifier's.
func TestThreadedPostsAndKeys(t *testing.T) {
	assert.True(t, threaded(alertNotification(hub.KindRunFailed, "alpha", "ENG-1")))
	for _, n := range []hub.Notification{
		{Kind: hub.NotificationDigest, Project: "alpha", Identifier: "ENG-1"},
		{Kind: hub.NotificationTest, Project: "alpha", Identifier: "ENG-1"},
		{Kind: hub.KindHalted, Project: "alpha"},
		{Kind: hub.KindRunFailed, Identifier: "ENG-1"},
	} {
		assert.False(t, threaded(n), "%+v", n)
	}
	base := threadEntry{Channel: "C0ALPHA", Project: "alpha", Member: "m", Issue: "ENG-1"}
	for _, other := range []threadEntry{
		{Channel: "C0BETA", Project: "alpha", Member: "m", Issue: "ENG-1"},
		{Channel: "C0ALPHA", Project: "beta", Member: "m", Issue: "ENG-1"},
		{Channel: "C0ALPHA", Project: "alpha", Member: "n", Issue: "ENG-1"},
		{Channel: "C0ALPHA", Project: "alpha", Member: "m", Issue: "ENG-2"},
	} {
		assert.NotEqual(t, base.key(), other.key(), "%+v", other)
	}
}

// TestSlackSharedThreadAnswersOnlyOneQuestion (drafts: personal, #376): a
// message in a shared thread answers only when the thread holds exactly
// one waiting question. With two, it is refused with a notice pointing to
// the question's own reply box and nothing is sent; a message older than
// the question answers nothing; a run that asks again in the same thread
// replaces its earlier question, so the thread still answers the new one.
func TestSlackSharedThreadAnswersOnlyOneQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	r, _, _ := newPersonalRig(t, func(c *Config) { c.ThreadPerIssue, c.ThreadsPath = true, path }, "alpha")
	alpha := r.members.project("alpha")
	r.send(alertNotification(hub.KindRunFailed, "alpha", "ENG-1"))
	parent := r.lastPost()
	question := askQuestion(t, r, "ENG-1", "Which database?")
	require.Equal(t, parent.TS, question.ThreadTS)

	// Older than the question: not an answer.
	old := threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "MySQL")
	old["ts"] = "1600000000.000001"
	r.event("e1", old)
	r.waitAcks(1)
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, alpha.writes(), "a message older than the question answers nothing")
	r.event("e0", threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "Postgres"))
	writes := r.waitWrites(alpha, 1)
	require.Len(t, writes, 1)
	assert.JSONEq(t, `{"message":"Postgres","via":"slack"}`, writes[0].Body)

	// The run asks again in the same thread: the new question replaces the
	// old one there, and a message answers it.
	askQuestion(t, r, "ENG-1", "Which version?") // never answered in Slack
	alpha.set(func() {
		alpha.pending["ENG-1"], alpha.runIDs["ENG-1"], alpha.asked["ENG-1"] = "Which version, really?", "run-2", "run-2"
	})
	n2 := inputNotification("alpha", "ENG-1")
	n2.RunID = "run-2"
	r.send(n2)
	second := r.lastPost()
	require.Equal(t, parent.TS, second.ThreadTS)
	_, ok := replyBoxOf(second)
	require.True(t, ok)
	_, _, n := r.ch.requestByThread("C0ALPHA", parent.TS)
	assert.Equal(t, 1, n, "the earlier question is replaced")
	r.event("e2", threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "16"))
	writes = r.waitWrites(alpha, 2)
	assert.JSONEq(t, `{"message":"16","via":"slack"}`, writes[1].Body)

	// Two waiting questions in one thread (another issue's question posted
	// in it): a message answers neither.
	alpha.set(func() { alpha.pending["ENG-1"] = "Which region?" })
	r.send(n2)
	third := r.lastPost()
	r.ch.remember("C0ALPHA", message{request: requestKey("alpha", alpha.ref.Key(), "ENG-7", "run-ENG-7"), ThreadTS: parent.TS, digest: "x"},
		postedMessage{Channel: "C0ALPHA", TS: "1700000000.900000"})
	_, _, n = r.ch.requestByThread("C0ALPHA", parent.TS)
	require.Equal(t, 2, n)
	r.event("e3", threadEvent("C0ALPHA", "U0ALLOWED", parent.TS, "eu-west-1"))
	require.Eventually(t, func() bool { return len(r.slack.ephemeralsSnapshot()) == 1 }, 5*time.Second, 10*time.Millisecond)
	notice := r.slack.ephemeralsSnapshot()[0]
	assert.Equal(t, msgAmbiguous, notice.Text)
	assert.Equal(t, "U0ALLOWED", notice.User)
	assert.Equal(t, parent.TS, notice.ThreadTS)
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, alpha.writes(), 2, "nothing sent")
	_, ok = replyBoxOf(third)
	assert.True(t, ok, "the question keeps its signed reply box to answer with")
}

// TestThreadStoreKeepsAnActiveThreadsLastUseOnDisk: replies less than
// threadTouchEvery apart still move the thread's last use in the file
// forward at least that often, so an active thread is never pruned as
// unused after a restart.
func TestThreadStoreKeepsAnActiveThreadsLastUseOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), ThreadsFile)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	s := loadThreadStore(path, func() time.Time { return now }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e := threadEntry{Channel: "C0ALPHA", Project: "alpha", Member: "m", Issue: "ENG-1", TS: "1700000000.000001"}
	onDisk := func() time.Time {
		list, err := readThreads(path)
		require.NoError(t, err)
		require.Len(t, list, 1)
		return list[0].Used
	}
	s.put(e)
	for range 6 { // a reply every 40 minutes for 4 hours
		now = now.Add(40 * time.Minute)
		s.put(e)
	}
	assert.WithinDuration(t, now, onDisk(), threadTouchEvery, "the file's last use keeps up")
	assert.True(t, onDisk().After(start.Add(3*time.Hour)))
}
