package local

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/tracker"
)

// Local issue files that a team commits and merges (git_friendly): new
// identifiers skip the numbers other branches use, a comment never rewrites
// the issue file, and no write stamps an updated: line.

// gitRun runs git in dir and fails the test when it fails.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)
	out, err := gitexec.Command(context.Background(), dir, full...).CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return string(out)
}

// newGitProject makes a repository whose main branch holds the issues
// directory, with the .gitignore lines `itervox init` writes.
func newGitProject(t *testing.T) (root, issues string) {
	t.Helper()
	root = t.TempDir()
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
	issues = filepath.Join(root, ".itervox", "issues")
	require.NoError(t, os.MkdirAll(issues, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".gitignore"),
		[]byte(".itervox/*\n!.itervox/issues/\n!.itervox/issues/**\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".itervox", ".gitignore"),
		[]byte(".env\nHEARTBEAT.md\ndaemon.pid\ndashboard_url\nSTARTUP_ERROR.md\nlogs/\nruntime/\n/*.json\nbin/\n*.db\n"), 0o644))
	return root, issues
}

func newProjectTracker(issues string) *Tracker {
	tr := New(Config{Dir: issues, ActiveStates: []string{"Todo", "In Progress"}, TerminalStates: []string{"Done"}})
	tr.gitTTL = 0 // every create asks git, so each step sees the branches as they are now
	return tr
}

func commitAll(t *testing.T, root, msg string) {
	t.Helper()
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "commit", "-q", "-m", msg)
}

// TestNewIssueSkipsNumbersOtherBranchesUse: the next identifier is past
// every number any branch has, and past an issue deleted since, not only
// past the files checked out.
func TestNewIssueSkipsNumbersOtherBranchesUse(t *testing.T) {
	ctx := context.Background()
	root, issues := newGitProject(t)
	tr := newProjectTracker(issues)
	first, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "On main", State: "Todo"})
	require.NoError(t, err)
	require.Equal(t, "ITX-1", first.Identifier)
	commitAll(t, root, "ITX-1")

	gitRun(t, root, "checkout", "-q", "-b", "feature")
	for range 3 {
		_, err := newProjectTracker(issues).CreateIssue(ctx, "", tracker.NewIssue{Title: "On feature", State: "Todo"})
		require.NoError(t, err)
	}
	commitAll(t, root, "ITX-2..ITX-4 on feature")
	gitRun(t, root, "checkout", "-q", "main")
	_, err = os.Stat(filepath.Join(issues, "ITX-4.md"))
	require.True(t, os.IsNotExist(err), "main does not have feature's issues checked out")

	next, err := newProjectTracker(issues).CreateIssue(ctx, "", tracker.NewIssue{Title: "On main again", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-5", next.Identifier, "ITX-2..ITX-4 exist on another branch")
	commitAll(t, root, "ITX-5")

	require.NoError(t, os.Remove(filepath.Join(issues, "ITX-5.md")))
	commitAll(t, root, "drop ITX-5")
	again, err := newProjectTracker(issues).CreateIssue(ctx, "", tracker.NewIssue{Title: "After a delete", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-6", again.Identifier, "a deleted issue's number is not given out again")
}

// TestGitFloorIsNotCachedForACallerThatGaveUp: a create whose request was
// cancelled numbers from the folder, but the next create asks git again
// instead of reusing that answer for the cache's lifetime.
func TestGitFloorIsNotCachedForACallerThatGaveUp(t *testing.T) {
	root, issues := newGitProject(t)
	writeRaw(t, filepath.Join(issues, "ITX-4.md"), "---\ntitle: Four\nstate: Todo\n---\n")
	commitAll(t, root, "ITX-4")
	require.NoError(t, os.Remove(filepath.Join(issues, "ITX-4.md")))
	commitAll(t, root, "drop ITX-4")
	tr := New(Config{Dir: issues, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
	tr.gitTTL = time.Hour

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Equal(t, 0, tr.gitFloor(cancelled), "git is not asked for a cancelled request")
	assert.Equal(t, 4, tr.gitFloor(t.Context()), "the next create asks git again")

	is, err := tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "New", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-5", is.Identifier)
}

// TestNewIssueSkipsALeftoverCommentFolder: a comment folder whose issue
// file is gone still holds its number, so a new issue never inherits
// another issue's comments.
func TestNewIssueSkipsALeftoverCommentFolder(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-3.comments", "20261009T120000.000Z-alex-aaaaaa.md"), "---\nauthor: alex\ncreated: 2026-10-09T12:00:00Z\n---\n\nOld.\n")
	is, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "New", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "ITX-4", is.Identifier)
}

// TestCommentsAreFilesAndLeaveTheIssueFileAlone: a comment Itervox writes
// is a file of its own; the issue file is not rewritten. Comments written
// in the issue file by an earlier version (or by hand) are still read, keep
// their IDs, and come first by time.
func TestCommentsAreFilesAndLeaveTheIssueFileAlone(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t) // a fixed clock: both comments get the same now
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\nupdated: 2026-10-01T00:00:00Z\n---\n\nD.\n\n## Comments\n\n"+
		"### 2026-10-02T09:00:00Z — alex\n\nFirst.\n\n### 2026-10-03T09:00:00Z — bo\n\nSecond.\n")
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	one, err := tr.CreateComment(ctx, "ITX-1", "Third, by Itervox.")
	require.NoError(t, err)
	two, err := tr.CreateComment(ctx, "ITX-1", "Fourth, same second.")
	require.NoError(t, err)

	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "a comment does not touch the issue file")
	files, err := os.ReadDir(filepath.Join(dir, "ITX-1.comments"))
	require.NoError(t, err)
	require.Len(t, files, 2)
	data, err := os.ReadFile(filepath.Join(dir, "ITX-1.comments", files[0].Name()))
	require.NoError(t, err)
	assert.Equal(t, "---\nauthor: Itervox\ncreated: 2026-10-09T12:00:00.000Z\nfollows: 2\n---\n\nThird, by Itervox.\n", string(data),
		"follows: the issue file had two comments")

	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC) // the file is older than both comments
	require.NoError(t, os.Chtimes(path, old, old))
	is, err := New(Config{Dir: dir}).FetchIssueDetail(ctx, "ITX-1") // a restart reads it all back
	require.NoError(t, err)
	var ids, bodies []string
	for _, c := range is.Comments {
		ids, bodies = append(ids, c.ID), append(bodies, c.Body)
	}
	assert.Equal(t, []string{"First.", "Second.", "Third, by Itervox.", "Fourth, same second."}, bodies,
		"time order; Itervox's own comments keep the order it wrote them in, even within one millisecond")
	assert.Equal(t, []string{"ITX-1-c1", "ITX-1-c2", one.ID, two.ID}, ids)
	require.NotNil(t, is.UpdatedAt)
	assert.True(t, is.UpdatedAt.Equal(*two.CreatedAt), "the newest comment counts as an update: %s, want %s", is.UpdatedAt, two.CreatedAt)
}

// TestWritesDropTheUpdatedStamp: no write stamps updated:, and one an
// earlier version wrote is dropped at the next write; created stays.
func TestWritesDropTheUpdatedStamp(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\ncreated: 2026-01-01T00:00:00Z\nupdated: 2026-01-02T00:00:00Z\n---\n\nD.\n")

	require.NoError(t, tr.UpdateIssueState(ctx, "ITX-1", "In Progress"))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "---\ntitle: T\nstate: In Progress\ncreated: 2026-01-01T00:00:00Z\n---\n\nD.\n", string(data))

	created, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "New", State: "Todo"})
	require.NoError(t, err)
	data, err = os.ReadFile(filepath.Join(dir, created.Identifier+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "created: 2026-10-09T12:00:00Z")
	assert.NotContains(t, string(data), "updated:")

	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.NotNil(t, is.UpdatedAt)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, is.UpdatedAt.Equal(info.ModTime().UTC()), "the issue was updated when its file last changed")
}

// TestTwoBranchesCommentAndMoveAnIssueAndMergeCleanly is the point of the
// format: one branch moves an issue and comments on it, another comments on
// it too, and git merges them without a conflict. The comment files are
// committed (the .gitignore `itervox init` writes keeps them), and the
// merged issue reads both comments and the new state.
func TestTwoBranchesCommentAndMoveAnIssueAndMergeCleanly(t *testing.T) {
	ctx := context.Background()
	root, issues := newGitProject(t)
	_, err := newProjectTracker(issues).CreateIssue(ctx, "", tracker.NewIssue{Title: "Shared", State: "Todo", Body: "Spec."})
	require.NoError(t, err)
	commitAll(t, root, "ITX-1")

	gitRun(t, root, "checkout", "-q", "-b", "a")
	a := newProjectTracker(issues)
	_, err = a.CreateComment(ctx, "ITX-1", "From branch a.")
	require.NoError(t, err)
	require.NoError(t, a.UpdateIssueState(ctx, "ITX-1", "In Progress"))
	commitAll(t, root, "a: comment and move")
	assert.Contains(t, gitRun(t, root, "ls-files", ".itervox/issues"), "ITX-1.comments/", "comment files are committed")

	gitRun(t, root, "checkout", "-q", "main")
	gitRun(t, root, "checkout", "-q", "-b", "b")
	_, err = newProjectTracker(issues).CreateComment(ctx, "ITX-1", "From branch b.")
	require.NoError(t, err)
	commitAll(t, root, "b: comment")

	gitRun(t, root, "merge", "-q", "--no-edit", "a") // fails the test on a conflict

	is, err := newProjectTracker(issues).FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	assert.Equal(t, "In Progress", is.State)
	var bodies []string
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
	}
	assert.ElementsMatch(t, []string{"From branch a.", "From branch b."}, bodies)
}

// TestConflictMarkersAreReportedPlainly: a file git left mid-merge is
// reported as a merge conflict, with what to do about a duplicate
// identifier, and its last good version keeps being served.
func TestConflictMarkersAreReportedPlainly(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: Ours\nstate: Todo\n---\n")
	_, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	writeRaw(t, path, "<<<<<<< HEAD\n---\ntitle: Ours\nstate: Todo\n---\n=======\n---\ntitle: Theirs\nstate: Todo\n---\n>>>>>>> feature\n")

	problems := tr.Problems()
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0].Err, "git merge conflict markers")
	assert.Contains(t, problems[0].Err, "under an identifier no file uses")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	assert.Equal(t, "Ours", is.Title, "the last good version is served")
}

// TestConflictInTheDescriptionIsAProblemToo: a conflict confined to the
// description still parses, but it is reported like any conflict, the last
// good version is served, and Itervox does not write the file until it is
// resolved. A conflict shown as an example in a code block is not one.
func TestConflictInTheDescriptionIsAProblemToo(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: One\nstate: Todo\n---\n\nOurs.\n")
	_, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	writeRaw(t, path, "---\ntitle: One\nstate: Todo\n---\n\n<<<<<<< HEAD\nOurs.\n=======\nTheirs.\n>>>>>>> feature\n")

	problems := tr.Problems()
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0].Err, "git merge conflict markers")
	is, err := tr.FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	require.NotNil(t, is.Description)
	assert.Equal(t, "Ours.", *is.Description, "the last good version is served")
	err = tr.UpdateIssueState(ctx, "ITX-1", "Done")
	require.Error(t, err, "no write until the conflict is resolved")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "<<<<<<< HEAD", "the file is left as git left it")

	example := "---\ntitle: Two\nstate: Todo\n---\n\nGit shows:\n\n```text\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> topic\n```\n"
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), example)
	two, err := tr.FetchIssueDetail(ctx, "ITX-2")
	require.NoError(t, err)
	require.NotNil(t, two.Description)
	assert.Contains(t, *two.Description, "<<<<<<< HEAD")
	require.NoError(t, tr.UpdateIssueState(ctx, "ITX-2", "Done"))
	assert.Len(t, tr.Problems(), 1, "only ITX-1")
}

func TestHasConflictMarkers(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"a conflict", "a\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\nb\n", true},
		{"at the start of the file", "<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n", true},
		{"diff3 style", "<<<<<<< ours\nx\n||||||| base\nw\n=======\ny\n>>>>>>> theirs\n", true},
		{"CRLF line endings", "<<<<<<< HEAD\r\nx\r\n=======\r\ny\r\n>>>>>>> topic\r\n", true},
		{"after a closed fence", "```go\ncode\n```\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n", true},
		{"in a backtick fence", "```\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n```\n", false},
		{"in a tilde fence", "~~~diff\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n~~~\n", false},
		{"a fence line with an info string does not close it", "```\n```go\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n```\n", false},
		{"only the opening marker", "<<<<<<< HEAD\nx\n", false},
		{"a heading underline", "Title\n=======\n\nText.\n", false},
		{"markers not at a line start", "say <<<<<<< HEAD\n=======\n and >>>>>>> topic\n", false},
		{"markers out of order", ">>>>>>> topic\n=======\n<<<<<<< HEAD\n", false},
		{"a conflict that opens a fence", "Run:\n\n<<<<<<< HEAD\n```sh\nmake build\n=======\n```bash\nmake all\n>>>>>>> topic\n```\n", true},
		{"a conflict that closes a fence", "```sh\nmake build\n```\n<<<<<<< HEAD\nDone.\n=======\n```\nmore\n>>>>>>> topic\n", true},
		{"an escaped start (as Itervox writes one)", "\\<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n", false},
		{"an example in a fence, then a stray start", "```\n<<<<<<< HEAD\n=======\n>>>>>>> topic\n```\n<<<<<<< HEAD\n", false},
		{"a real conflict whose sides hold an example", "Example:\n\n<<<<<<< HEAD\n```\n<<<<<<< ours\nx\n=======\ny\n>>>>>>> theirs\n```\n=======\n```\n<<<<<<< mine\na\n=======\nb\n>>>>>>> yours\n```\n>>>>>>> topic\n", true},
		{"prose that starts like a conflict reads as one (a backslash keeps it text)", "<<<<<<< HEAD marks our side, like this:\n\n```\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n```\n", true},
		{"a stray start, then a conflict", "<<<<<<< note\ntext\n<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> topic\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, hasConflictMarkers([]byte(tc.text)))
		})
	}
}

// TestCommentFilesEditedRemovedOrBrokenByHand: a comment file edited or
// removed by hand is read again at the next scan; one that does not parse is
// reported and its last good version kept.
func TestCommentFilesEditedRemovedOrBrokenByHand(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n")
	c1 := filepath.Join(dir, "ITX-1.comments", "20261009T120000.000Z-alex-aaaaaa.md")
	c2 := filepath.Join(dir, "ITX-1.comments", "20261009T120100.000Z-bo-bbbbbb.md")
	writeRaw(t, c1, "---\nauthor: alex\ncreated: 2026-10-09T12:00:00Z\n---\n\nOne.\n")
	writeRaw(t, c2, "Two, with no front matter.\n")
	early := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC) // its mtime says before One; its name says after
	require.NoError(t, os.Chtimes(c2, early, early))

	bodies := func() []string {
		is, err := tr.FetchIssueDetail(ctx, "ITX-1")
		require.NoError(t, err)
		var out []string
		for _, c := range is.Comments {
			out = append(out, c.AuthorName+": "+c.Body)
		}
		return out
	}
	assert.Equal(t, []string{"alex: One.", ": Two, with no front matter."}, bodies(), "a file without front matter is all body, timed by its name")

	writeRaw(t, c1, "---\nauthor: alex\ncreated: 2026-10-09T12:00:00Z\n---\n\nOne, edited.\n")
	assert.Equal(t, []string{"alex: One, edited.", ": Two, with no front matter."}, bodies())

	writeRaw(t, c1, "---\nauthor: alex\ncreated: [broken\n---\n\nOne?\n")
	assert.Equal(t, []string{"alex: One, edited.", ": Two, with no front matter."}, bodies(), "last good version")
	problems := tr.Problems()
	require.Len(t, problems, 1)
	assert.Equal(t, c1, problems[0].Path)

	require.NoError(t, os.Remove(c2))
	assert.Equal(t, []string{"alex: One, edited."}, bodies())
}

// TestWatchSeesCommentFilesAddedOutside: with the directory watched, a
// comment file added in a new comment folder, and another added once that
// folder is watched, are each reported at once and served.
func TestWatchSeesCommentFilesAddedOutside(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	_, err := tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	changes := startWatch(t, func(ctx context.Context, changed func()) { tr.Watch(ctx, time.Hour, changed) })
	time.Sleep(50 * time.Millisecond) // the watcher is registered

	count := func() int {
		is, err := tr.FetchIssueDetail(ctx, "ITX-1")
		require.NoError(t, err)
		return len(is.Comments)
	}
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120000.000Z-alex-aaaaaa.md"), "Pulled from git.\n")
	waitChange(t, changes, 3*time.Second, "a comment folder made with a comment in it (the rescan is an hour away)")
	assert.Equal(t, 1, count())

	time.Sleep(50 * time.Millisecond) // the comment folder's watch is registered
	writeRaw(t, filepath.Join(dir, "ITX-1.comments", "20261009T120100.000Z-bo-bbbbbb.md"), "Another.\n")
	waitChange(t, changes, 3*time.Second, "a comment added to a watched comment folder")
	assert.Equal(t, 2, count())

	_, err = tr.CreateComment(ctx, "ITX-1", "Itervox's own.")
	require.NoError(t, err)
	noChange(t, changes, 400*time.Millisecond, "Itervox's own comment is not an edit from outside")
	assert.Equal(t, 3, count())
}

// TestWatchFollowsACommentFolderMadeAgain: a git checkout between two
// branches that each hold a different comment on an issue removes its comment
// folder and makes it again within one debounce. The new folder is watched:
// a comment added to it later is reported and served.
func TestWatchFollowsACommentFolderMadeAgain(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	cdir := filepath.Join(dir, "ITX-1.comments")
	writeRaw(t, filepath.Join(cdir, "20261009T120000.000Z-alex-aaaaaa.md"), "A.\n")
	_, err := tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	changes := startWatch(t, func(ctx context.Context, changed func()) { tr.Watch(ctx, time.Hour, changed) })
	time.Sleep(100 * time.Millisecond) // the directory and the comment folder are watched

	count := func() int {
		is, err := tr.FetchIssueDetail(ctx, "ITX-1")
		require.NoError(t, err)
		return len(is.Comments)
	}
	require.Equal(t, 1, count())

	require.NoError(t, os.RemoveAll(cdir))
	writeRaw(t, filepath.Join(cdir, "20261009T120100.000Z-bo-bbbbbb.md"), "B.\n")
	waitChange(t, changes, 3*time.Second, "the comment folder swapped by a checkout")
	assert.Equal(t, 1, count())
	time.Sleep(300 * time.Millisecond) // the new folder's watch is registered

	writeRaw(t, filepath.Join(cdir, "20261009T120200.000Z-cy-cccccc.md"), "C.\n")
	waitChange(t, changes, 3*time.Second, "a comment added to the folder made again (the rescan is an hour away)")
	assert.Equal(t, 2, count())
}

// TestCommentsGoOnlyIntoARealFolder: a comment folder that is a symlink
// (git can bring one in from a branch) or a file is refused, so nothing is
// written outside the issues directory and no comment is reported written
// that the next scan would not serve.
func TestCommentsGoOnlyIntoARealFolder(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: One\nstate: Todo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: Two\nstate: Todo\n---\n")
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "ITX-1.comments")))
	writeRaw(t, filepath.Join(dir, "ITX-2.comments"), "not a folder\n")

	for _, ident := range []string{"ITX-1", "ITX-2"} {
		_, err := tr.CreateComment(ctx, ident, "Hello.")
		require.Error(t, err, ident)
		assert.Contains(t, err.Error(), "is not a folder", ident)
	}
	des, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, des, "nothing written through the symlink")

	_, err = tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{{At: time.Now(), Author: "remote", Body: "Pulled."}}})
	require.Error(t, err, "the sync's comments are refused the same way")
	des, err = os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, des)
}

// TestSyncCommentsAreFilesToo: comments the sync pulls are comment files;
// an edit with only comments leaves the issue file alone, and the sync sees
// every comment, from the file and from the folder, in time order.
func TestSyncCommentsAreFilesToo(t *testing.T) {
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\n---\n\nD.\n\n## Comments\n\n### 2026-10-02T09:00:00Z — alex\n\nIn the file.\n")
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	writes := countIssueWrites(t)
	got, err := tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{
		{At: time.Date(2026, 10, 3, 9, 0, 0, int(500*time.Millisecond), time.UTC), Author: "remote person", Body: " Pulled. "},
	}})
	require.NoError(t, err)
	assert.Zero(t, writes.Load(), "an edit with only comments does not write the issue file")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
	require.Len(t, got.Comments, 2)
	assert.Equal(t, "In the file.", got.Comments[0].Body)
	pulled := got.Comments[1]
	assert.Equal(t, "remote person", pulled.Author)
	assert.Equal(t, "Pulled.", pulled.Body)
	assert.True(t, pulled.At.Equal(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)), "kept to the second, as the sync compares it: %s", pulled.At)

	made, err := tr.CreateSyncIssue(SyncIssue{Title: "From the remote", State: "Todo", Comments: []SyncComment{
		{At: time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC), Author: "a", Body: "Later."},
		{At: time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC), Author: "b", Body: "Earlier."},
	}})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, made.Identifier+".md"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "## Comments", "a pulled issue's comments are comment files")
	all, err := tr.SyncIssues()
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{"Earlier.", "Later."}, []string{all[1].Comments[0].Body, all[1].Comments[1].Body})
}

// TestCommentsFromTheFileAndTheFolderInterleaveByTime: a comment file older
// than a comment in the issue file comes first, for the reader (dashboard,
// agents) and for the sync alike, so neither shows the two groups one after
// the other, and the sync pushes new local comments in time order.
func TestCommentsFromTheFileAndTheFolderInterleaveByTime(t *testing.T) {
	ctx := t.Context()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n\nD.\n\n## Comments\n\n"+
		"### 2026-10-02T09:00:00Z — alex\n\nFirst, in the file.\n\n### 2026-10-05T09:00:00Z — alex\n\nThird, in the file.\n")
	got, err := tr.ApplySync("ITX-1", SyncEdit{Comments: []SyncComment{
		{At: time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC), Author: "remote", Body: "Second, pulled."},
		{At: time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC), Author: "remote", Body: "Fourth, pulled."},
	}})
	require.NoError(t, err)
	want := []string{"First, in the file.", "Second, pulled.", "Third, in the file.", "Fourth, pulled."}
	var synced []string
	for _, c := range got.Comments {
		synced = append(synced, c.Body)
	}
	assert.Equal(t, want, synced, "the sync's order")

	all, err := New(Config{Dir: dir}).SyncIssues()
	require.NoError(t, err)
	require.Len(t, all, 1)
	synced = synced[:0]
	for _, c := range all[0].Comments {
		synced = append(synced, c.Body)
	}
	assert.Equal(t, want, synced, "the sync's order after a restart")

	is, err := New(Config{Dir: dir}).FetchIssueDetail(ctx, "ITX-1")
	require.NoError(t, err)
	var read []string
	for _, c := range is.Comments {
		read = append(read, c.Body)
	}
	assert.Equal(t, want, read, "the reader's order is the sync's")
}

// TestSyncApplyIsAllOrNothing: an apply that fails partway, in its comments
// or in its fields, leaves no comment file behind and the issue file as it
// was, so the sync (which records nothing for a failed apply) applies the
// edit whole on its next cycle without writing a comment twice.
func TestSyncApplyIsAllOrNothing(t *testing.T) {
	tr, dir := newTestTracker(t)
	path := filepath.Join(dir, "ITX-1.md")
	writeRaw(t, path, "---\ntitle: T\nstate: Todo\n---\n\nD.\n")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	title := "Renamed"
	edit := SyncEdit{Title: &title, Comments: []SyncComment{
		{At: at, Author: "remote", Body: "One."},
		{At: at.Add(time.Minute), Author: "remote", Body: "Two."},
	}}
	cdir := filepath.Join(dir, "ITX-1.comments")
	assertUntouched := func(t *testing.T) {
		t.Helper()
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after), "the issue file is as it was")
		des, err := os.ReadDir(cdir)
		if err == nil {
			assert.Empty(t, des, "no comment file left behind")
		} else {
			assert.ErrorIs(t, err, fs.ErrNotExist)
		}
		is, err := tr.FetchIssueDetail(t.Context(), "ITX-1")
		require.NoError(t, err)
		assert.Empty(t, is.Comments)
		assert.Equal(t, "T", is.Title)
	}

	t.Run("the second comment fails", func(t *testing.T) {
		calls := 0
		saved := writeCommentFile
		t.Cleanup(func() { writeCommentFile = saved })
		writeCommentFile = func(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
			if calls++; calls == 2 {
				return errors.New("disk full")
			}
			return saved(root, rel, data, perm)
		}
		_, err := tr.ApplySync("ITX-1", edit)
		require.ErrorContains(t, err, "disk full")
		assertUntouched(t)
	})
	t.Run("the field write fails", func(t *testing.T) {
		saved := writeIssueFile
		t.Cleanup(func() { writeIssueFile = saved })
		writeIssueFile = func(string, []byte, fs.FileMode) error { return errors.New("disk full") }
		_, err := tr.ApplySync("ITX-1", edit)
		require.ErrorContains(t, err, "disk full")
		assertUntouched(t)
	})

	got, err := tr.ApplySync("ITX-1", edit)
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Title)
	require.Len(t, got.Comments, 2, "applied whole once nothing fails")
}

// TestSyncCommentsInOneSecondKeepTheirOrder: comments pulled within one
// second (the precision the sync compares) list in the order the remote gave
// them, not by the random part of their file names.
func TestSyncCommentsInOneSecondKeepTheirOrder(t *testing.T) {
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: T\nstate: Todo\n---\n")
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	var in []SyncComment
	for _, author := range []string{"zed", "amy", "max", "bob"} {
		in = append(in, SyncComment{At: at, Author: author, Body: "by " + author})
	}
	got, err := tr.ApplySync("ITX-1", SyncEdit{Comments: in})
	require.NoError(t, err)
	var order []string
	for _, c := range got.Comments {
		order = append(order, c.Author)
		assert.True(t, c.At.Truncate(time.Second).Equal(at), "the second the sync compares is kept")
	}
	assert.Equal(t, []string{"zed", "amy", "max", "bob"}, order)
}

// TestIdentifierNumberInPath reads the issue a path in the issues directory
// belongs to, the way git log prints them.
func TestIdentifierNumberInPath(t *testing.T) {
	for path, want := range map[string]int{
		".itervox/issues/ITX-12.md":                                       12,
		".itervox/issues/ITX-7.comments/20261009T120000.000Z-x-aaaaaa.md": 7,
		"issues/itx-3.md":                3,
		".itervox/issues/ENG-9.md":       0,
		".itervox/issues/README.md":      0,
		".itervox/issues/notes/ITX-x.md": 0,
		".itervox/issues/ITX-5.md.bak":   0,
	} {
		assert.Equal(t, want, identifierNumberInPath(path, "ITX"), path)
	}
}
