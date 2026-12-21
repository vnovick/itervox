// Package answers keeps the log of answered agent questions: the question
// (its first lines), the answer, how it arrived, and whether a drafted
// answer was sent as it was, edited, or replaced. It feeds the research
// action, related work and learning from repeated answers.
//
// The log is one JSON object per line in answers.jsonl in the project's log
// directory (next to feed.jsonl, outside the repository). It is not
// orchestrator State: the event loop hands each entry to a goroutine that
// calls Append, and readers call Read. Every write goes through the Log's
// own lock. Text is redacted and bounded before it is written.
package answers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
)

// FileName is the log's file name in the project's log directory.
const FileName = "answers.jsonl"

// Bounds of the log and of each entry. A draft's sources keep the bounds
// a drafted answer has (8 sources of at most 300 characters).
const (
	MaxEntries       = 1000
	MaxAge           = 180 * 24 * time.Hour
	MaxQuestionBytes = 500
	MaxAnswerBytes   = 3000
	MaxSources       = 8
	MaxSourceBytes   = 1200
	MaxProjectBytes  = 128
)

// Draft outcomes: what the person did with a drafted answer.
const (
	DraftAsIs   = "as_is"
	DraftEdited = "edited"
	DraftOwn    = "own"
)

// editedSimilarity is how alike an answer must stay to its draft to count
// as an edit of it rather than an answer of the person's own. It compares
// word sets with negation kept (memory.Similarity), so turning the draft
// into its opposite counts as the person's own answer.
const editedSimilarity = 0.5

// Entry is one answered question.
type Entry struct {
	At         time.Time `json:"at"`
	Identifier string    `json:"identifier"`
	// Question is the first lines of what the agent asked, redacted.
	Question string `json:"question"`
	// Answer is what was sent, redacted.
	Answer string `json:"answer"`
	// Via is how the answer arrived: dashboard, slack, tracker or agent.
	Via string `json:"via"`
	// Draft is what happened to a drafted answer (as_is, edited, own);
	// empty when the question had no draft.
	Draft string `json:"draft,omitempty"`
	// DraftedBy is the profile that drafted it.
	DraftedBy string `json:"draftedBy,omitempty"`
	// Sources are the items the draft relied on, as the drafting agent named
	// them (an issue, a link, a research work id such as answer:<id>);
	// empty when the question had no draft. Redacted, at most MaxSources.
	Sources []string `json:"sources,omitempty"`
	// Project is the tracker project the issue belongs to (a Linear
	// project's slug), when the daemon knew it.
	Project string `json:"project,omitempty"`
}

// SourcePrefix starts a draft source that cites an answer in the log:
// "answer:<EntryID>", the research action's work id for it.
const SourcePrefix = "answer:"

// EntryID names an answer: the first 12 hex digits of the SHA-256 of its
// time, issue and answer. It is stable while the entry is in the log, since
// entries are only appended or pruned. The research action offers it
// (answer:<id>), and drafts cite it by it.
func EntryID(e Entry) string {
	sum := sha256.Sum256([]byte(e.At.UTC().Format(time.RFC3339Nano) + "\x00" + e.Identifier + "\x00" + e.Answer))
	return hex.EncodeToString(sum[:6])
}

// CitedAnswer is the id of the answer a draft source cites ("answer:<id>"),
// lower-cased; ok is false for any other source.
func CitedAnswer(source string) (id string, ok bool) {
	id, ok = strings.CutPrefix(strings.TrimSpace(source), SourcePrefix)
	id = strings.ToLower(strings.TrimSpace(id))
	return id, ok && id != ""
}

// DraftOutcome classifies an answer against the draft it may have started
// from: the same text is as_is, a close variant edited, anything else own.
// Whitespace does not count: Slack's reply box opens with the draft on one
// line, so a draft sent from it unchanged is the same text. Empty when
// there was no draft.
func DraftOutcome(draft, answer string) string {
	d, a := collapseSpace(draft), collapseSpace(answer)
	switch {
	case d == "":
		return ""
	case d == a:
		return DraftAsIs
	case memory.Similarity(d, a) >= editedSimilarity:
		return DraftEdited
	}
	return DraftOwn
}

// collapseSpace is s with every run of whitespace one space, trimmed.
func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Log is the answers log of one project.
type Log struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	// loaded, count and oldest describe the file after this Log first
	// read it, so an append re-reads and rewrites the file only when a
	// bound is reached (one daemon writes a project's log).
	loaded bool
	count  int
	oldest time.Time
	// overlong is how many over-long lines the last read skipped; a change
	// is logged once, not on every read.
	overlong int
	// recent is the entries as last read or written, oldest first: what
	// Recent returns without touching the file. Replaced, never changed in
	// place.
	recent atomic.Pointer[[]Entry]
}

// New returns the log at path (FileName in the project's log directory).
// An empty path gives a log that keeps nothing.
func New(path string) *Log {
	return &Log{path: path, now: time.Now}
}

// Path is the log's file.
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Append redacts and bounds e and adds it, dropping entries past MaxAge
// and the oldest past MaxEntries. It returns the entry as stored.
func (l *Log) Append(e Entry) (Entry, error) {
	e = clean(e)
	if l == nil || l.path == "" {
		return e, nil
	}
	now := l.now()
	if e.At.IsZero() {
		e.At = now
	}
	line, err := json.Marshal(e)
	if err != nil {
		return e, fmt.Errorf("answers: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loaded || l.count >= MaxEntries || (!l.oldest.IsZero() && now.Sub(l.oldest) > MaxAge) {
		if err := l.compactLocked(now); err != nil {
			return e, err
		}
	}
	if err := appendLine(l.path, line); err != nil {
		return e, err
	}
	l.count++
	if l.oldest.IsZero() || e.At.Before(l.oldest) {
		l.oldest = e.At
	}
	var next []Entry
	if cur := l.recent.Load(); cur != nil {
		next = append(next, (*cur)[max(0, len(*cur)-MaxEntries+1):]...)
	}
	next = append(next, e)
	l.recent.Store(&next)
	return e, nil
}

// Recent returns the entries as the log last read or wrote them, oldest
// first, from memory: it never touches the file or waits on a write, so it
// is safe on the orchestrator's event loop. It is empty until the log was
// first read (Read, or the first Append). The slice is shared: callers
// must not change it.
func (l *Log) Recent() []Entry {
	if l == nil {
		return nil
	}
	if cur := l.recent.Load(); cur != nil {
		return *cur
	}
	return nil
}

// compactLocked reads the file, drops what is past the bounds (leaving room
// for one more entry), rewrites it when anything was dropped, and records
// its size and oldest entry.
func (l *Log) compactLocked(now time.Time) error {
	entries, err := l.readLocked()
	if err != nil {
		return err
	}
	kept := prune(entries, now)
	if len(kept) >= MaxEntries {
		kept = kept[len(kept)-MaxEntries+1:]
	}
	if len(kept) != len(entries) {
		if err := writeAll(l.path, kept); err != nil {
			return err
		}
	}
	l.loaded, l.count, l.oldest = true, len(kept), time.Time{}
	for _, e := range kept {
		if l.oldest.IsZero() || e.At.Before(l.oldest) {
			l.oldest = e.At
		}
	}
	l.recent.Store(&kept)
	return nil
}

// Read returns the entries, oldest first, without those past MaxAge. A
// missing file is empty; a line that does not parse, or is longer than any
// entry can be, is skipped.
func (l *Log) Read() ([]Entry, error) {
	if l == nil || l.path == "" {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	entries, err := l.readLocked()
	if err != nil {
		return nil, err
	}
	kept := prune(entries, l.now())
	snap := slices.Clone(kept)
	l.recent.Store(&snap)
	return kept, nil
}

// maxLineBytes bounds one line of the file. An entry is a few KB at most,
// so a longer line is corrupt or a foreign write: it is skipped like a line
// that does not parse, and the lines after it are still read.
const maxLineBytes = 1 << 20

func (l *Log) readLocked() ([]Entry, error) {
	raw, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("answers: read %s: %w", l.path, err)
	}
	var out []Entry
	overlong := 0
	for line := range bytes.Lines(raw) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		if len(line) > maxLineBytes {
			overlong++
			continue
		}
		var e Entry
		if json.Unmarshal(line, &e) == nil && e.Identifier != "" {
			out = append(out, e)
		}
	}
	if overlong != l.overlong {
		l.overlong = overlong
		if overlong > 0 {
			slog.Warn("answers: over-long lines in the answers log skipped", "path", l.path, "lines", overlong)
		}
	}
	return out, nil
}

func prune(entries []Entry, now time.Time) []Entry {
	out := entries[:0:0]
	for _, e := range entries {
		if now.Sub(e.At) <= MaxAge {
			out = append(out, e)
		}
	}
	return out
}

func clean(e Entry) Entry {
	e.Question = bound(logging.RedactString(firstLines(e.Question, 3)), MaxQuestionBytes)
	e.Answer = bound(logging.RedactString(strings.TrimSpace(e.Answer)), MaxAnswerBytes)
	e.Sources = cleanSources(e.Sources)
	e.Project = bound(strings.Join(strings.Fields(logging.RedactString(e.Project)), " "), MaxProjectBytes)
	return e
}

// cleanSources redacts, trims and bounds a draft's sources, keeping each
// once and at most MaxSources; nil when none is left.
func cleanSources(in []string) []string {
	var out []string
	for _, s := range in {
		s = bound(logging.RedactString(strings.TrimSpace(s)), MaxSourceBytes)
		if s == "" || slices.Contains(out, s) {
			continue
		}
		if out = append(out, s); len(out) == MaxSources {
			break
		}
	}
	return out
}

// firstLines keeps the first n non-empty lines of s.
func firstLines(s string, n int) string {
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			keep = append(keep, line)
			if len(keep) == n {
				break
			}
		}
	}
	return strings.Join(keep, "\n")
}

// bound cuts s to at most n bytes on a rune boundary.
func bound(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func appendLine(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("answers: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("answers: %w", err)
	}
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("answers: write %s: %w", path, werr)
	}
	if cerr != nil {
		return fmt.Errorf("answers: close %s: %w", path, cerr)
	}
	return nil
}

func writeAll(path string, entries []Entry) error {
	var b bytes.Buffer
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("answers: %w", err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("answers: %w", err)
	}
	if err := atomicfs.WriteFile(path, b.Bytes(), 0o600); err != nil {
		return fmt.Errorf("answers: write %s: %w", path, err)
	}
	return nil
}
