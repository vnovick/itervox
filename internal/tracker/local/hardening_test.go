package local

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
)

// countIssueWrites counts the issue-file writes from now to the end of t:
// with no updated: stamp a rewrite can leave the bytes as they were, so a
// byte comparison cannot tell whether Itervox wrote.
func countIssueWrites(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	saved := writeIssueFile
	t.Cleanup(func() { writeIssueFile = saved })
	writeIssueFile = func(path string, data []byte, perm fs.FileMode) error {
		n.Add(1)
		return saved(path, data, perm)
	}
	return &n
}

// TestCommentFilesAreFoundByTheRescanWhereFoldersAreNotWatched: where
// comment folders get no watch of their own (macOS, the BSDs and Windows:
// a descriptor per file, or a deadlock), no watch reports a comment file
// added from outside (a folder watch would, within its 100 ms debounce); the
// safety-net rescan finds it and reports it.
func TestCommentFilesAreFoundByTheRescanWhereFoldersAreNotWatched(t *testing.T) {
	saved := watchCommentFolders
	watchCommentFolders = false
	t.Cleanup(func() { watchCommentFolders = saved })
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120000.000Z-alex-aaaaaa.md"), "A.\n")
	_, err := tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	const rescan = 2 * time.Second
	changes := startWatch(t, func(ctx context.Context, changed func()) { tr.Watch(ctx, rescan, changed) })
	time.Sleep(100 * time.Millisecond)

	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120100.000Z-bo-bbbbbb.md"), "B.\n")
	noChange(t, changes, time.Second, "no watch on the comment folder")
	waitChange(t, changes, 2*rescan, "the safety-net rescan finds the comment file")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	assert.Len(t, is.Comments, 2)
}

// TestReadsAreNotHeldForAWholeBatchOfComments: the sync's batch of pulled
// comments costs a sync to disk per file, so the tracker's lock is released
// between two files: a read (the event loop's, say) is answered meanwhile.
func TestReadsAreNotHeldForAWholeBatchOfComments(t *testing.T) {
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	read := make(chan error, 1)
	saved := betweenCommentWrites
	t.Cleanup(func() { betweenCommentWrites = saved })
	betweenCommentWrites = func() {
		betweenCommentWrites = func() {}
		done := make(chan error, 1)
		go func() {
			_, err := tr.FetchIssueDetail(t.Context(), "ITX-1")
			done <- err
		}()
		select {
		case err := <-done:
			read <- err
		case <-time.After(2 * time.Second):
			read <- errors.New("the read waited for the whole batch")
		}
	}
	_, err := tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{
		{At: at, Author: "remote", Body: "One."}, {At: at.Add(time.Minute), Author: "remote", Body: "Two."},
	}})
	require.NoError(t, err)
	select {
	case err := <-read:
		require.NoError(t, err)
	default:
		t.Fatal("no read ran between the two comment writes")
	}
}

// TestWritesReReadTheIssueFileFirst: a comment write reads the issue file
// itself, as a field write does, so a conflict git left inside the scan's
// racy window (same size and modification time) still stops it.
func TestWritesReReadTheIssueFileFirst(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	good := "---\ntitle: One\nstate: Todo\n---\n\nAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"
	writeRaw(t, path, good)
	_, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	conflict := "---\ntitle: One\nstate: Todo\n---\n\n<<<<<<< a\nX\n=======\nY\n>>>>>>> b\n"
	conflict += strings.Repeat("Z", len(good)-len(conflict)-1) + "\n"
	require.Len(t, conflict, len(good))
	require.NoError(t, os.WriteFile(path, []byte(conflict), 0o644))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime())) // the scan sees no change
	tr.entries["ITX-1"].readAt = time.Now().Add(time.Hour)               // and it was read since

	_, err = tr.CreateComment(ctx, "ITX-1", "Hello.")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git merge conflict markers")
}

// TestCommentWritesRefuseAnIssueFileThatDoesNotParse: like a field write, a
// comment (CreateComment, or a sync edit with only comments) is refused
// while the issue file does not parse.
func TestCommentWritesRefuseAnIssueFileThatDoesNotParse(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: One\nstate: Todo\n---\n")
	_, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	writeRaw(t, path, "---\ntitle: [broken\nstate: Todo\n---\n")

	_, err = tr.CreateComment(ctx, "ITX-1", "Hello.")
	require.ErrorContains(t, err, "does not parse")
	_, err = tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{{At: time.Now(), Author: "r", Body: "Pulled."}}})
	require.ErrorContains(t, err, "does not parse")
	_, statErr := os.Stat(filepath.Join(dir, "ITX-1.comments"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "no comment file was written")
}

// TestWriteIssueRefusesALeftoverCommentFolder: seeding an identifier whose
// comment folder an earlier issue left would hand the new issue its
// comments.
func TestWriteIssueRefusesALeftoverCommentFolder(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ITX-1.comments"), 0o755))
	err := WriteIssue(dir, "ITX-1", IssueSpec{Title: "Seed", State: "Todo"})
	require.ErrorContains(t, err, "already exists")
	require.NoError(t, WriteIssue(dir, "ITX-2", IssueSpec{Title: "Seed", State: "Todo"}))
}

// TestAHugeIssueNumberCountsAsNone: an identifier past maxIssueNumber (a file
// made by hand, or one git keeps in its history) does not overflow the next
// number.
func TestAHugeIssueNumberCountsAsNone(t *testing.T) {
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: Two\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-99999999999999999999.md"), "---\ntitle: Typo\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-9223372036854775807.md"), "---\ntitle: Max\nstate: Todo\n---\n")
	is, err := tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "New", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-3", is.Identifier)
	assert.Equal(t, 0, identifierNumberInPath(".itervox/issues/ITX-99999999999999999999.md", "ITX"))
}

// TestAFailedGitReadKeepsTheLastGoodFloor: git failing (a timeout, say)
// after it answered keeps the floor it gave, instead of numbering from the
// folder alone.
func TestAFailedGitReadKeepsTheLastGoodFloor(t *testing.T) {
	tr, _ := newTestTracker(t)
	tr.gitTTL = 0 // ask every time
	saved := listGitMax
	t.Cleanup(func() { listGitMax = saved })
	answer, fail := 7, false
	listGitMax = func(context.Context, string, string) (int, error) {
		if fail {
			return 0, context.DeadlineExceeded
		}
		return answer, nil
	}
	assert.Equal(t, 7, tr.gitFloor(t.Context()))
	fail = true
	assert.Equal(t, 7, tr.gitFloor(t.Context()), "a failure does not lower the floor")
	is, err := tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "New", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-8", is.Identifier)
}

// TestCommentFileWithAnEmptyFrontMatterBlock: an empty block (--- then
// ---) is front matter with nothing in it, not an unclosed one.
func TestCommentFileWithAnEmptyFrontMatterBlock(t *testing.T) {
	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	c, err := parseCommentFile([]byte("---\n---\n\nBody.\n"), "20261009T120000.000Z-alex-aaaaaa.md", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, "Body.", c.Body)
	assert.Equal(t, at, c.At, "timed by its name")
	_, err = parseCommentFile([]byte("---\nauthor: alex\n"), "x.md", at)
	require.ErrorContains(t, err, "not closed")
}

// TestFreeCommentNameReportsTheRealError: a name that cannot be checked (the
// folder is not one) is that error, not "no free name".
func TestFreeCommentNameReportsTheRealError(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "ITX-1.comments")
	require.NoError(t, os.WriteFile(notDir, []byte("x"), 0o644))
	_, err := freeCommentName(notDir, &entry{}, fileComment{At: time.Now(), Author: "a"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a directory")
	assert.NotContains(t, err.Error(), "no free comment file name")
}

// TestACommentFileThatCannotBeLookedAtKeepsItsLastGoodVersion: an entry the
// scan cannot stat is kept as it was read last, like a folder that cannot be
// listed, and is not counted as removed.
func TestACommentFileThatCannotBeLookedAtKeepsItsLastGoodVersion(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	name := "20261009T120000.000Z-alex-aaaaaa.md"
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", name), "Kept.\n")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.Len(t, is.Comments, 1)

	saved := commentFileInfo
	t.Cleanup(func() { commentFileInfo = saved })
	commentFileInfo = func(de fs.DirEntry) (fs.FileInfo, error) {
		if de.Name() == name {
			return nil, errors.New("input/output error")
		}
		return de.Info()
	}
	before := tr.changes
	is, err = tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.Len(t, is.Comments, 1)
	assert.Equal(t, "Kept.", is.Comments[0].Body)
	assert.Equal(t, before, tr.changes, "not counted as removed")
}

// TestAnEditWhileTheFolderWatchesAreAddedIsReported: at startup the folder
// watches are added with the lock released; an edit made then is a change
// (the first check reports it), not part of the baseline.
func TestAnEditWhileTheFolderWatchesAreAddedIsReported(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: One\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120000.000Z-alex-aaaaaa.md"), "A.\n")
	edited := false
	subs := &subWatches{
		sync: func([]string) (bool, bool) {
			if !edited {
				edited = true
				writeRaw(t, path, "---\ntitle: One, edited while the watches were added\nstate: Todo\n---\n")
			}
			return true, true
		},
		forget: func(string) {},
	}
	changes := make(chan struct{}, 4)
	go tr.watch(ctx, nil, nil, time.Hour, 200*time.Millisecond, func() { changes <- struct{}{} }, func() bool { return true }, subs)
	waitChange(t, changes, 3*time.Second, "the edit made while the folder watches were added")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	assert.Equal(t, "One, edited while the watches were added", is.Title)
}

// TestAPulledIssueIsWrittenAfterItsComments: a pulled issue's comments are
// written before its file, so between two of them no read serves the issue
// (a poll cannot dispatch it half made) and nobody can comment on it; when
// a comment fails, only the comment files this call wrote are removed, the
// folder goes, and the number is given out again.
func TestAPulledIssueIsWrittenAfterItsComments(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	savedBetween, savedWrite := betweenCommentWrites, writeCommentFile
	t.Cleanup(func() { betweenCommentWrites, writeCommentFile = savedBetween, savedWrite })
	seen := -1
	var commentErr error
	betweenCommentWrites = func() {
		betweenCommentWrites = func() {}
		got, err := tr.FetchCandidateIssues(ctx)
		require.NoError(t, err)
		seen = len(got)
		_, commentErr = tr.CreateComment(ctx, "ITX-1", "Started work.")
	}
	writes := 0
	writeCommentFile = func(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
		if writes++; writes == 2 {
			return errors.New("disk full")
		}
		return savedWrite(root, rel, data, perm)
	}
	pulled := SyncIssue{Title: "Pulled", State: "Todo", Comments: []SyncComment{
		{At: at, Author: "r", Body: "One."}, {At: at.Add(time.Minute), Author: "r", Body: "Two."}}}
	_, err := tr.CreateSyncIssue(pulled)
	require.ErrorContains(t, err, "disk full")
	assert.Zero(t, seen, "no read served the issue before its file was written")
	require.Error(t, commentErr, "nobody can comment on an issue not written yet")
	for _, p := range []string{"ITX-1.md", "ITX-1.comments"} {
		_, statErr := os.Stat(filepath.Join(dir, p))
		assert.ErrorIs(t, statErr, fs.ErrNotExist, p)
	}

	writeCommentFile = savedWrite
	si, err := tr.CreateSyncIssue(pulled)
	require.NoError(t, err)
	assert.Equal(t, "ITX-1", si.Identifier, "the number was not burned")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.Len(t, is.Comments, 2)
}

// TestAPulledIssueWhoseFirstCommentFailsLeavesNothing: a first comment that
// cannot be written leaves neither the issue nor its (empty) comment folder,
// which would hold the number for good.
func TestAPulledIssueWhoseFirstCommentFailsLeavesNothing(t *testing.T) {
	tr, dir := newTestTracker(t)
	saved := writeCommentFile
	t.Cleanup(func() { writeCommentFile = saved })
	writeCommentFile = func(*os.Root, string, []byte, fs.FileMode) error { return errors.New("disk full") }
	_, err := tr.CreateSyncIssue(SyncIssue{Title: "Pulled", State: "Todo", Comments: []SyncComment{
		{At: time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC), Author: "r", Body: "One."}}})
	require.ErrorContains(t, err, "disk full")
	for _, p := range []string{"ITX-1.md", "ITX-1.comments"} {
		_, statErr := os.Stat(filepath.Join(dir, p))
		assert.ErrorIs(t, statErr, fs.ErrNotExist, p)
	}
	writeCommentFile = saved
	si, err := tr.CreateSyncIssue(SyncIssue{Title: "Pulled", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-1", si.Identifier)
}

// TestApplySyncTakesBackItsCommentsWhenTheFileIsGone: comments written,
// then the issue file is removed before the field write: the apply fails
// and its comment files go too (by name: the issue has no entry any more).
func TestApplySyncTakesBackItsCommentsWhenTheFileIsGone(t *testing.T) {
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\n---\n")
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	saved := betweenCommentWrites
	t.Cleanup(func() { betweenCommentWrites = saved })
	betweenCommentWrites = func() {
		betweenCommentWrites = func() {}
		require.NoError(t, os.Remove(path)) // a person (or git) removes the issue file meanwhile
	}
	title := "Renamed"
	_, err := tr.ApplySync("ITX-1", SyncEdit{Title: &title, Comments: []SyncComment{
		{At: at, Author: "r", Body: "One."}, {At: at.Add(time.Minute), Author: "r", Body: "Two."}}})
	require.Error(t, err)
	des, _ := os.ReadDir(filepath.Join(dir, "ITX-1.comments"))
	assert.Empty(t, des, "a failed apply leaves no comment file")
}

// TestCommentWritesStopWhenTheFileStopsParsing: a batch of comments stops
// once the issue file no longer parses (a person's edit, a merge), as a
// single comment is refused then, and takes back what it wrote.
func TestCommentWritesStopWhenTheFileStopsParsing(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\n---\n")
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	saved := betweenCommentWrites
	t.Cleanup(func() { betweenCommentWrites = saved })
	betweenCommentWrites = func() {
		betweenCommentWrites = func() {}
		writeRaw(t, path, "---\ntitle: [broken\n---\n")
		_, _ = tr.FetchCandidateIssues(ctx) // a reader rescans and sees it
	}
	_, err := tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{
		{At: at, Author: "r", Body: "One."}, {At: at.Add(time.Minute), Author: "r", Body: "Two."}}})
	require.ErrorContains(t, err, "changed while its comments were written")
	des, _ := os.ReadDir(filepath.Join(dir, "ITX-1.comments"))
	assert.Empty(t, des)
}

// TestItervoxNeverWritesAConflictStart: a description that shows a merge
// conflict (a pulled bug report, an agent's issue) is written with its
// `<<<<<<<` line escaped, so the file does not read as conflicted: it is
// served after a restart (no last good version to fall back on), written
// again, and reads back as it was given.
func TestItervoxNeverWritesAConflictStart(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	body := "Rebase stops with:\n\n<<<<<<< HEAD\nfoo()\n=======\nbar()\n>>>>>>> topic\n\nPlease fix."
	si, err := tr.CreateSyncIssue(SyncIssue{Title: "Pulled bug", State: "Todo", Description: body})
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, si.Identifier+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "\n\\<<<<<<< HEAD\n")
	assert.False(t, hasConflictMarkers(raw))

	restarted := New(Config{Dir: dir, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
	is, err := restarted.FetchIssueDetail(ctx, si.Identifier)
	require.NoError(t, err, "served after a restart")
	require.NotNil(t, is.Description)
	assert.Equal(t, body, *is.Description)
	require.NoError(t, restarted.UpdateIssueState(ctx, si.Identifier, "Done"), "and written again")
	is, err = restarted.FetchIssueDetail(ctx, si.Identifier)
	require.NoError(t, err)
	assert.Equal(t, body, *is.Description)
}

// TestAReplyBelowAQuestionComesAfterIt: a reply added to the issue file
// below an agent's question (a comment file) comes after the question
// whatever time its header gives (a header copied from the comment above,
// a local time written as UTC), as when questions were in the file, so the
// daemon's reply check finds it: the question records how many comments
// the file had (follows). The sync sees the same order.
func TestAReplyBelowAQuestionComesAfterIt(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t) // the clock: 2026-10-09T12:00:00Z
	path := filepath.Join(dir, "ITX-1.md")
	note := "---\ntitle: T\nstate: Todo\n---\n\nD.\n\n## Comments\n\n### 2026-10-02T09:00:00Z — alex\n\nEarlier note.\n"
	writeRaw(t, path, note)
	_, err := tr.CreateComment(ctx, "ITX-1", "Which database should I use?")
	require.NoError(t, err)
	writeRaw(t, path, note+"\n### 2026-10-02T09:00:00Z — alex\n\nPostgres.\n") // the header copied from above

	want := []string{"Earlier note.", "Which database should I use?", "Postgres."}
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	var got []string
	for _, c := range is.Comments {
		got = append(got, c.Body)
	}
	assert.Equal(t, want, got)
	sis, err := tr.SyncIssues()
	require.NoError(t, err)
	require.Len(t, sis, 1)
	got = nil
	for _, c := range sis[0].Comments {
		got = append(got, c.Body)
	}
	assert.Equal(t, want, got, "the sync's order is the issue's")
}

// TestAHandWrittenCommentFileWithNoTimeKeepsItsTime: a comment file that
// names no time is timed by its modification time when first read; a touch
// (an editor's save, a checkout) does not move it, and the sync is told it
// is untimed (it identifies it without the time).
func TestAHandWrittenCommentFileWithNoTimeKeepsItsTime(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n")
	note := filepath.Join(dir, "ITX-1.comments", "note.md")
	writeRaw(t, note, "Please also cover CSV.\n")
	first := time.Date(2026, 10, 5, 8, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(note, first, first))
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.Len(t, is.Comments, 1)
	require.True(t, is.Comments[0].CreatedAt.Equal(first), "%s", is.Comments[0].CreatedAt)

	later := first.Add(48 * time.Hour)
	require.NoError(t, os.Chtimes(note, later, later))
	is, err = tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	assert.True(t, is.Comments[0].CreatedAt.Equal(first), "a touch does not move it: %s", is.Comments[0].CreatedAt)
	sis, err := tr.SyncIssues()
	require.NoError(t, err)
	require.Len(t, sis[0].Comments, 1)
	assert.True(t, sis[0].Comments[0].Untimed)
}

// TestCommentFilesAreReadOnlyAsSmallRegularFiles: a comment file larger
// than 1 MiB is reported and not served; the read guards for FIFOs and
// symlinks are pinned in comment_read_unix_test.go.
func TestCommentFilesAreReadOnlyAsSmallRegularFiles(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120000.000Z-alex-aaaaaa.md"), "Small.\n")
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120100.000Z-bo-bbbbbb.md"), strings.Repeat("x", maxCommentFile+1))
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.Len(t, is.Comments, 1, "the oversized file is not served")
	assert.Equal(t, "Small.", is.Comments[0].Body)
	var problems []string
	for _, p := range tr.Problems() {
		problems = append(problems, p.Path+": "+p.Err)
	}
	assert.Contains(t, strings.Join(problems, "\n"), "20261009T120100.000Z-bo-bbbbbb.md: larger than 1024 KiB")
}

// TestSyncModTimeIsTheIssueFilesOwn: the edit time the sync compares field
// edits by is the issue file's modification time; a comment written later
// is not a field edit (a remote title edit between the two still wins).
func TestSyncModTimeIsTheIssueFilesOwn(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\n---\n")
	edited := time.Date(2026, 10, 1, 10, 1, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(path, edited, edited))
	_, err := tr.CreateComment(ctx, "ITX-1", "A session summary.") // at the clock: 2026-10-09
	require.NoError(t, err)
	sis, err := tr.SyncIssues()
	require.NoError(t, err)
	require.Len(t, sis, 1)
	assert.True(t, sis[0].ModTime.Equal(edited), "%s", sis[0].ModTime)
}

// TestCRLFTextIsWrittenWithLFAndEscapedAsRead: text Itervox writes with
// CRLF line endings (a GitHub body the sync pulls) is written with LF, as
// it is read back, so a `<<<<<<<` line before a CR is escaped like any
// other (the file does not read as conflicted) and an escaped one keeps
// its backslash.
func TestCRLFTextIsWrittenWithLFAndEscapedAsRead(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	body := "Rebase stops with:\r\n<<<<<<<\r\nfoo()\r\n=======\r\nbar()\r\n>>>>>>>\r\n\\<<<<<<<\r\nkept"
	si, err := tr.CreateSyncIssue(SyncIssue{Title: "Pulled", State: "Todo", Description: body})
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, si.Identifier+".md"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "\r")
	assert.False(t, hasConflictMarkers(raw))

	restarted := New(Config{Dir: dir, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
	is, err := restarted.FetchIssueDetail(ctx, si.Identifier)
	require.NoError(t, err, "served after a restart")
	require.NotNil(t, is.Description)
	assert.Equal(t, strings.ReplaceAll(body, "\r\n", "\n"), *is.Description)
	require.NoError(t, restarted.UpdateIssueState(ctx, si.Identifier, "Done"))
}
