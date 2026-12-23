package slack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/hub"
)

// One thread per issue (#376, hub.slack.thread_per_issue). The first
// notification about an issue in a channel is posted as a thread's parent;
// the hub keeps (channel, project, member, issue) → that message's ts, and
// every later notification about the issue is a reply in that thread
// (input_required and guardrail_approval replies are also sent to the
// channel, hub.slack.reply_broadcast). Digests stay top-level. A thread
// Slack no longer has (its parent was deleted: thread_not_found) is
// replaced: the post starts a new thread and its ts replaces the stored
// one, so no post is lost. Posts about one issue are serialized, so two at
// once still start one thread.
//
// The threads live in StateDir/slack_threads.json (0600; written on each
// new or replaced thread, atomically), so a restarted hub keeps posting in
// the same threads. The file is bounded: a thread unused for threadMaxAge
// is pruned, and past maxThreads the least recently used goes. A member
// daemon reads the same file (ThreadOf) to give its hooks the issue's
// thread as ITERVOX_SLACK_CHANNEL and ITERVOX_SLACK_THREAD_TS.

// ThreadsFile is the thread store's file name in the hub's state dir.
const ThreadsFile = "slack_threads.json"

// Thread store bounds.
const (
	maxThreads      = 2000
	threadMaxAge    = 30 * 24 * time.Hour
	maxThreadsBytes = 4 << 20
	// threadTouchEvery is how stale a thread's last use may get on disk
	// before a reply in it rewrites the file (pruning reads it).
	threadTouchEvery = time.Hour
)

// threadGoneCodes are chat.postMessage errors that mean the thread's parent
// is gone or cannot take replies: the post starts a new thread instead.
var threadGoneCodes = []string{"thread_not_found", "message_not_found", "cannot_reply_to_message"}

// threadGone reports whether err says the thread to reply in is gone.
func threadGone(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && slices.Contains(threadGoneCodes, ae.code)
}

// threadEntry is one issue's thread in one channel.
type threadEntry struct {
	Channel string `json:"channel"`
	Project string `json:"project"`
	// Member is the member's key (hub.MemberRef.Key, a digest of its
	// workflow path; "" when unknown), so a member finds its own threads.
	Member string `json:"member,omitempty"`
	Issue  string `json:"issue"`
	// ChannelID is the conversation Slack posted in (a DM's D… when
	// Channel is a user ID).
	ChannelID string    `json:"channelId,omitempty"`
	TS        string    `json:"ts"`
	Used      time.Time `json:"used"`
}

func (e threadEntry) key() string {
	return e.Channel + "\x00" + e.Project + "\x00" + e.Member + "\x00" + e.Issue
}

// threadsFile is the file's shape.
type threadsFile struct {
	Threads []threadEntry `json:"threads"`
}

// threadStore holds the threads in memory, backed by its file.
type threadStore struct {
	path string
	now  func() time.Time
	log  *slog.Logger
	// limit bounds the threads kept (maxThreads; tests lower it).
	limit int

	mu      sync.Mutex
	entries map[string]threadEntry
	// locks serialize the posts about one issue (a refcounted lock per
	// thread key, dropped when nobody holds or waits for it).
	locks map[string]*threadLock
}

type threadLock struct {
	mu      sync.Mutex
	waiters int
}

// readThreads reads a thread file: nil when it is missing, too large or
// does not parse.
func readThreads(path string) ([]threadEntry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxThreadsBytes {
		return nil, fmt.Errorf("slack: %s is larger than %d bytes", ThreadsFile, maxThreadsBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f threadsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("slack: %s does not parse: %w", ThreadsFile, err)
	}
	return f.Threads, nil
}

// loadThreadStore reads path ("" keeps the threads in memory only). A file
// that cannot be read is logged and replaced at the next new thread.
func loadThreadStore(path string, now func() time.Time, log *slog.Logger) *threadStore {
	s := &threadStore{path: path, now: now, log: log, limit: maxThreads, entries: map[string]threadEntry{}, locks: map[string]*threadLock{}}
	if path == "" {
		return s
	}
	list, err := readThreads(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("hub: slack: the issue threads could not be read; new threads start", "path", path, "error", err)
	}
	for _, e := range list {
		if e.Channel == "" || e.Issue == "" || e.TS == "" {
			continue
		}
		s.entries[e.key()] = e
	}
	s.mu.Lock()
	s.pruneLocked()
	s.mu.Unlock()
	return s
}

// lock serializes the posts about one thread key; call the result to
// unlock.
func (s *threadStore) lock(key string) func() {
	s.mu.Lock()
	l := s.locks[key]
	if l == nil {
		l = &threadLock{}
		s.locks[key] = l
	}
	l.waiters++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		if l.waiters--; l.waiters == 0 {
			delete(s.locks, key)
		}
		s.mu.Unlock()
	}
}

// get is the stored thread ts of key ("" when none or too old).
func (s *threadStore) get(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if !ok || s.now().Sub(e.Used) > threadMaxAge {
		return ""
	}
	return e.TS
}

// put stores e as used now. A new or replaced thread is written at once;
// a reply in a known thread only when its recorded last use is at least
// threadTouchEvery old, so the file's last use (what pruning reads after a
// restart) is never more than that behind, without a write per reply.
func (s *threadStore) put(e threadEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if old, had := s.entries[e.key()]; had && old.TS == e.TS && now.Sub(old.Used) < threadTouchEvery {
		return // its last use, in memory and on disk, is recent enough
	}
	e.Used = now
	s.entries[e.key()] = e
	s.pruneLocked()
	s.saveLocked()
}

// pruneLocked drops threads unused for threadMaxAge, then the least
// recently used past the limit. s.mu is held.
func (s *threadStore) pruneLocked() {
	now := s.now()
	for k, e := range s.entries {
		if now.Sub(e.Used) > threadMaxAge {
			delete(s.entries, k)
		}
	}
	if extra := len(s.entries) - s.limit; extra > 0 {
		list := s.sortedLocked()
		for _, e := range list[:extra] {
			delete(s.entries, e.key())
		}
	}
}

// sortedLocked lists the threads oldest use first (ties by key, so the
// file is stable). s.mu is held.
func (s *threadStore) sortedLocked() []threadEntry {
	list := make([]threadEntry, 0, len(s.entries))
	for _, e := range s.entries {
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b threadEntry) int {
		if c := a.Used.Compare(b.Used); c != 0 {
			return c
		}
		return strings.Compare(a.key(), b.key())
	})
	return list
}

// saveLocked writes the file; a failure is logged (the threads stay in
// memory). s.mu is held.
func (s *threadStore) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(threadsFile{Threads: s.sortedLocked()}, "", "  ")
	if err == nil {
		err = atomicfs.WriteFile(s.path, append(data, '\n'), 0o600)
	}
	if err != nil {
		s.log.Warn("hub: slack: the issue threads could not be saved", "path", s.path, "error", err)
	}
}

// ThreadOf is the Slack thread of issue identifier of the member whose
// workflow file is workflow, as the hub stored it in path (ThreadsFile in
// the hub's state dir): the channel and the parent message's ts. ok is
// false when there is none or it is older than the store keeps; err is set
// when the file exists but cannot be read or parsed (no file is no error).
// With threads in several channels the most recently used is returned.
func ThreadOf(path, workflow, identifier string) (channel, ts string, ok bool, err error) {
	if path == "" || workflow == "" || identifier == "" {
		return "", "", false, nil
	}
	list, err := readThreads(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	member := hub.MemberRef{Workflow: workflow}.Key()
	var best threadEntry
	for _, e := range list {
		if e.ChannelID == "" {
			e.ChannelID = e.Channel
		}
		if e.Member != member || e.Issue != identifier || !tsRe.MatchString(e.TS) || !ValidID(e.ChannelID) || time.Since(e.Used) > threadMaxAge {
			continue
		}
		if !ok || e.Used.After(best.Used) {
			best, ok = e, true
		}
	}
	return best.ChannelID, best.TS, ok, nil
}

// tsRe is a Slack message ts.
var tsRe = regexp.MustCompile(`^[0-9]{1,12}\.[0-9]{1,9}$`)
