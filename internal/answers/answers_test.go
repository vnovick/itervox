package answers

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLog(t *testing.T, now time.Time) *Log {
	t.Helper()
	l := New(filepath.Join(t.TempDir(), "logs", FileName))
	l.now = func() time.Time { return now }
	return l
}

// TestAppendRedactsAndBounds: an entry is stored with its secrets redacted,
// the question cut to its first lines and the answer bounded; the file is
// private to its owner.
func TestAppendRedactsAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := testLog(t, now)
	token := "ghp_abcdefghijklmnopqrstuvwxyz0123456789AB"
	require.NoError(t, appendOne(l, Entry{
		Identifier: "ENG-1", Question: "First?\n\nSecond " + token + "\nThird\nFourth",
		Answer: "use " + token + " " + strings.Repeat("x", MaxAnswerBytes), Via: "dashboard",
	}))
	got, err := l.Read()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, now, got[0].At, "a missing time is stamped")
	assert.NotContains(t, got[0].Question, token)
	assert.NotContains(t, got[0].Answer, token)
	assert.NotContains(t, got[0].Question, "Fourth", "first three lines only")
	assert.LessOrEqual(t, len(got[0].Answer), MaxAnswerBytes)
	info, err := os.Stat(l.Path())
	require.NoError(t, err)
	if info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("answers.jsonl mode %v, want owner-only", info.Mode().Perm())
	}
}

// TestAppendKeepsADraftsSourcesBounded: a draft's sources are stored
// redacted, trimmed, once each and at most MaxSources, each bounded; an
// entry without a draft has none; the issue's project is kept.
func TestAppendKeepsADraftsSourcesBounded(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := testLog(t, now)
	token := "ghp_abcdefghijklmnopqrstuvwxyz0123456789AB"
	sources := []string{" answer:3f2a9c1b7d4e ", "issue:DEMO-9", "answer:3f2a9c1b7d4e", "", "see " + token, strings.Repeat("s", MaxSourceBytes+10)}
	for i := range MaxSources {
		sources = append(sources, "issue:DEMO-1"+strings.Repeat("0", i))
	}
	stored, err := l.Append(Entry{Identifier: "DEMO-12", Question: "Round?", Answer: "Yes.", Via: "dashboard",
		Draft: DraftAsIs, DraftedBy: "manager", Sources: sources, Project: " checkout "})
	require.NoError(t, err)
	require.NoError(t, appendOne(l, Entry{Identifier: "DEMO-13", Question: "Port?", Answer: "8080", Via: "dashboard"}))
	got, err := l.Read()
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, stored.Sources, got[0].Sources)
	require.Len(t, got[0].Sources, MaxSources)
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e", "issue:DEMO-9"}, got[0].Sources[:2], "trimmed, each once, empty ones dropped")
	assert.NotContains(t, got[0].Sources[2], token)
	assert.LessOrEqual(t, len(got[0].Sources[3]), MaxSourceBytes)
	assert.Equal(t, "checkout", got[0].Project)
	assert.Nil(t, got[1].Sources, "no draft, no sources")
	assert.Empty(t, got[1].Project)
}

// TestLogIsBoundedByCountAndAge: the oldest entries go first past
// MaxEntries, and entries older than MaxAge are dropped from the file and
// from Recent by the next append, well below MaxEntries too: after a
// restart (the first append reads the file) and when an entry ages out
// while the daemon runs.
func TestLogIsBoundedByCountAndAge(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := testLog(t, now)
	require.NoError(t, appendOne(l, Entry{Identifier: "OLD-1", At: now.Add(-MaxAge - time.Hour), Answer: "old"}))
	for i := range MaxEntries + 5 {
		require.NoError(t, appendOne(l, Entry{Identifier: "ENG-1", At: now.Add(time.Duration(i) * time.Second), Answer: "a"}))
	}
	got, err := l.Read()
	require.NoError(t, err)
	assert.Len(t, got, MaxEntries)
	for _, e := range got {
		assert.NotEqual(t, "OLD-1", e.Identifier)
	}
	assert.Equal(t, now.Add(time.Duration(MaxEntries+4)*time.Second), got[len(got)-1].At, "the newest is kept")

	onDisk := func(l *Log) []string {
		t.Helper()
		raw, err := os.ReadFile(l.Path())
		require.NoError(t, err)
		var ids []string
		for line := range strings.Lines(string(raw)) {
			var e Entry
			require.NoError(t, json.Unmarshal([]byte(line), &e))
			ids = append(ids, e.Identifier)
		}
		return ids
	}

	// After a restart: the file still holds an entry past MaxAge.
	restarted := testLog(t, now)
	writeLines(t, restarted,
		entryLine(t, Entry{At: now.Add(-MaxAge - time.Hour), Identifier: "OLD-1", Answer: "old"}),
		entryLine(t, Entry{At: now.Add(-time.Hour), Identifier: "ENG-1", Answer: "a"}))
	require.NoError(t, appendOne(restarted, Entry{Identifier: "ENG-2", Answer: "b"}))
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, onDisk(restarted), "the first append drops what is past MaxAge")
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, identifiers(restarted.Recent()))

	// While running: an entry passes MaxAge between two appends.
	clock := now
	running := testLog(t, now)
	running.now = func() time.Time { return clock }
	require.NoError(t, appendOne(running, Entry{Identifier: "ENG-1", At: now.Add(-MaxAge + time.Hour), Answer: "a"}))
	require.NoError(t, appendOne(running, Entry{Identifier: "ENG-2", Answer: "b"}))
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, onDisk(running), "still within MaxAge")
	clock = now.Add(2 * time.Hour)
	require.NoError(t, appendOne(running, Entry{Identifier: "ENG-3", Answer: "c"}))
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, onDisk(running), "aged out on the next append")
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, identifiers(running.Recent()))
}

// TestReadSkipsBadLinesAndMissingFile: a missing file is empty, and a line
// that does not parse is skipped rather than failing the whole read.
func TestReadSkipsBadLinesAndMissingFile(t *testing.T) {
	now := time.Now()
	l := testLog(t, now)
	got, err := l.Read()
	require.NoError(t, err)
	assert.Empty(t, got)
	require.NoError(t, os.MkdirAll(filepath.Dir(l.Path()), 0o755))
	require.NoError(t, os.WriteFile(l.Path(), []byte("not json\n{\"identifier\":\"ENG-2\",\"at\":\""+now.Format(time.RFC3339)+"\"}\n"), 0o600))
	got, err = l.Read()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "ENG-2", got[0].Identifier)

	var nilLog *Log
	assert.NoError(t, appendOne(nilLog, Entry{Identifier: "x"}))
	assert.NoError(t, appendOne(New(""), Entry{Identifier: "x"}))
}

// writeLines writes raw lines to the log's file, an over-long one included.
func writeLines(t *testing.T, l *Log, lines ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(l.Path()), 0o755))
	require.NoError(t, os.WriteFile(l.Path(), []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

func entryLine(t *testing.T, e Entry) string {
	t.Helper()
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	return string(raw)
}

func identifiers(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Identifier)
	}
	return out
}

// TestReadSkipsAnOverlongLine: a line too long to be an entry (a corrupt
// or foreign write) is skipped like any line that does not parse; the
// entries after it are still read.
func TestReadSkipsAnOverlongLine(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := testLog(t, now)
	writeLines(t, l,
		entryLine(t, Entry{At: now.Add(-2 * time.Hour), Identifier: "ENG-1", Answer: "a"}),
		strings.Repeat("x", 2<<20),
		entryLine(t, Entry{At: now.Add(-time.Hour), Identifier: "ENG-2", Answer: "b"}),
	)
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	got, err := l.Read()
	require.NoError(t, err)
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, identifiers(got))
	_, err = l.Read()
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(logged.String(), "over-long lines in the answers log skipped"), "logged once: %s", logged.String())
	assert.Contains(t, logged.String(), "lines=1")
}

// TestCompactionKeepsEntriesAfterAnOverlongLine: an append that prunes an
// entry past MaxAge rewrites the file with every entry still in bounds,
// those after an over-long line included.
func TestCompactionKeepsEntriesAfterAnOverlongLine(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := testLog(t, now)
	writeLines(t, l,
		entryLine(t, Entry{At: now.Add(-MaxAge - time.Hour), Identifier: "OLD-1", Answer: "old"}),
		strings.Repeat("x", 2<<20),
		entryLine(t, Entry{At: now.Add(-time.Hour), Identifier: "ENG-2", Answer: "b"}),
	)
	require.NoError(t, appendOne(l, Entry{Identifier: "ENG-3", Answer: "c"}))
	got, err := l.Read()
	require.NoError(t, err)
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, identifiers(got))
	raw, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"ENG-2"`, "never dropped from the file")
	assert.NotContains(t, string(raw), `"OLD-1"`)
}

// TestDraftOutcome: the same text is as_is, a close variant edited, and a
// different or opposite answer the person's own.
func TestDraftOutcome(t *testing.T) {
	draft := "Round totals half-up to the cent, as DEMO-9 decided."
	assert.Equal(t, "", DraftOutcome("", "anything"))
	assert.Equal(t, DraftAsIs, DraftOutcome(draft, "  "+draft+"\n"))
	assert.Equal(t, DraftEdited, DraftOutcome(draft, "Round totals half-up to the cent, as DEMO-9 decided last week."))
	assert.Equal(t, DraftOwn, DraftOutcome(draft, "Ask finance first."))
	assert.Equal(t, DraftOwn, DraftOutcome("Round totals to the cent.", "Do not round totals to the cent."),
		"the opposite of the draft is not an edit of it")

	// Slack's reply box opens with the draft on one line: sent unchanged,
	// it is the draft as it was, and an edit of it is an edit.
	for _, multiLine := range []string{
		"Postgres,\nas on ENG-9.",
		"Use the staging database.\nThe prod one is read-only for agents.",
		"Don't deploy on Friday\nUse the staging DB for the migration",
	} {
		assert.Equal(t, DraftAsIs, DraftOutcome(multiLine, strings.Join(strings.Fields(multiLine), " ")), multiLine)
	}
	assert.Equal(t, DraftEdited, DraftOutcome("Don't deploy on Friday\nUse the staging DB for the migration",
		"Don't deploy on Friday Use the staging DB for the big migration"))
}

// TestEntryIDIsStableAndCitable: an answer's id depends only on its time,
// issue and answer (12 hex digits, the same after a write and a read), and
// a draft cites it as answer:<id>.
func TestEntryIDIsStableAndCitable(t *testing.T) {
	at := time.Date(2026, 12, 18, 12, 0, 0, 123456789, time.FixedZone("x", 3600))
	l := testLog(t, at)
	stored, err := l.Append(Entry{At: at, Identifier: "DEMO-9", Question: "Round totals?", Answer: "Half-up to the cent.", Via: "dashboard"})
	require.NoError(t, err)
	read, err := l.Read()
	require.NoError(t, err)
	require.Len(t, read, 1)
	id := EntryID(stored)
	assert.Len(t, id, 12)
	assert.Equal(t, id, EntryID(read[0]), "the same id after the entry was read back")
	other := stored
	other.Answer = "Half-even."
	assert.NotEqual(t, id, EntryID(other))

	got, ok := CitedAnswer(" " + SourcePrefix + strings.ToUpper(id) + " ")
	assert.True(t, ok)
	assert.Equal(t, id, got)
	for _, src := range []string{"DEMO-9", "issue:DEMO-9", "answer:", "https://example.com/answer:1"} {
		_, ok := CitedAnswer(src)
		assert.False(t, ok, src)
	}
}

// appendOne is Append without the stored entry.
func appendOne(l *Log, e Entry) error {
	_, err := l.Append(e)
	return err
}

// TestRecentIsTheLogInMemory: Recent is empty until the log is first read
// or written, then follows every append without reading the file again;
// a nil log has none.
func TestRecentIsTheLogInMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, appendOne(New(path), Entry{Identifier: "ENG-1", Answer: "a"}))

	l := New(path)
	assert.Empty(t, l.Recent(), "not read yet")
	_, err := l.Read()
	require.NoError(t, err)
	require.Len(t, l.Recent(), 1)
	require.NoError(t, appendOne(l, Entry{Identifier: "ENG-2", Answer: "b"}))
	got := l.Recent()
	require.Len(t, got, 2)
	assert.Equal(t, "ENG-2", got[1].Identifier)

	require.NoError(t, os.Remove(path))
	assert.Len(t, l.Recent(), 2, "from memory: the file is not read again")
	assert.Nil(t, (*Log)(nil).Recent())
}

// TestRecentWhileAppending: the log is used from several goroutines at
// once (the answers goroutine appends, the event loop reads Recent, research
// reads the file), so -race checks that each reader sees a whole slice.
func TestRecentWhileAppending(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), FileName))
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
		defer close(done)
		for i := range 200 {
			if err := appendOne(l, Entry{Identifier: "ENG-" + strconv.Itoa(i), Answer: "a"}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Go(func() {
		for {
			for _, e := range l.Recent() {
				if e.Identifier == "" {
					t.Error("Recent returned an empty entry")
					return
				}
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	wg.Go(func() {
		for {
			if _, err := l.Read(); err != nil {
				t.Error(err)
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	wg.Wait()
	assert.Len(t, l.Recent(), 200)
}
