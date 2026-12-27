package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// A local issue's parent (a sub-issue link, never a blocker) and assignee
// (who it belongs to), and tracker.assignee narrowing a daemon to one
// person's issues.

// TestParentAndAssigneeAreWrittenAndReadBack: a new issue's ParentID and
// Assignees go to its parent and assignee front matter (one name as a
// string, several as a list) and read back after a restart.
func TestParentAndAssigneeAreWrittenAndReadBack(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	parent, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "Parent", State: "Todo"})
	require.NoError(t, err)
	one, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "Child", State: "Todo", ParentID: parent.ID, Assignees: []string{" alex ", "Alex", ""}})
	require.NoError(t, err)
	two, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "Shared", State: "Todo", Assignees: []string{"alex", "bo"}})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, one.Identifier+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "\nparent: ITX-1\nassignee: alex\n", "one assignee is written as a name; repeats and blanks are dropped")
	data, err = os.ReadFile(filepath.Join(dir, two.Identifier+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "\nassignee: [\"alex\", \"bo\"]\n")

	again := New(Config{Dir: dir})
	got, err := again.FetchIssueDetail(ctx, one.Identifier)
	require.NoError(t, err)
	assert.Equal(t, []string{"alex"}, got.Assignees)
	assert.Empty(t, got.BlockedBy, "a parent link is not a blocker (one has a parent)")
	got, err = again.FetchIssueDetail(ctx, two.Identifier)
	require.NoError(t, err)
	assert.Equal(t, []string{"alex", "bo"}, got.Assignees)
}

// TestParentLinkKeepsAHandWrittenLayout: LinkIssue's parent write (a plan
// split's Continue split) adds the key and leaves the rest of the front
// matter as it was; writing the same parent again changes nothing.
func TestParentLinkKeepsAHandWrittenLayout(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Parent\nstate: Todo\n---\n")
	path := filepath.Join(dir, "ITX-2.md")
	writeRaw(t, path, "---\nstate: Todo   # waiting\ntitle: Child\nassignee: Alex # owner\n---\n\nBody.\n")

	require.NoError(t, tr.LinkIssue(ctx, "ITX-2", "", tracker.NewIssue{ParentID: "ITX-1"}, []string{tracker.FollowUpParent}))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "---\nstate: Todo # waiting\ntitle: Child\nassignee: Alex # owner\nparent: ITX-1\n---\n\nBody.\n", string(data))

	writes := countIssueWrites(t)
	require.NoError(t, tr.LinkIssue(ctx, "ITX-2", "", tracker.NewIssue{ParentID: "ITX-1"}, []string{tracker.FollowUpParent}))
	assert.Zero(t, writes.Load(), "the same parent again is no write")
}

// TestReferencesInAnotherCaseNameTheSameIssue: a parent and a blocker written
// as itx-1 both resolve to ITX-1.md, and the blocker carries the file's
// spelling of the identifier.
func TestReferencesInAnotherCaseNameTheSameIssue(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Blocker\nstate: Done\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: Child\nstate: Todo\nparent: itx-1\nblocked_by: [itx-1]\n---\n")
	is, err := tr.FetchIssueDetail(ctx, "ITX-2")
	require.NoError(t, err)
	require.Len(t, is.BlockedBy, 1)
	require.NotNil(t, is.BlockedBy[0].State, "the blocker resolves")
	assert.Equal(t, "Done", *is.BlockedBy[0].State)
	assert.Equal(t, "ITX-1", *is.BlockedBy[0].Identifier)
	fam, err := tr.FetchIssueFamily(ctx, "ITX-2")
	require.NoError(t, err)
	require.NotNil(t, fam.Parent)
	assert.Equal(t, "ITX-1", fam.Parent.Identifier)
}

// TestAParentThatIsNotOneIdentifierDoesNotParse: parent: [ITX-1] is refused
// like an assignee that is not a name, never dropped without a word.
func TestAParentThatIsNotOneIdentifierDoesNotParse(t *testing.T) {
	_, err := parseIssueFile([]byte("---\ntitle: T\nstate: Todo\nparent: [ITX-1]\n---\n"))
	require.ErrorContains(t, err, "parent must be one identifier")
	f, err := parseIssueFile([]byte("---\ntitle: T\nstate: Todo\nparent: ITX-1\n---\n"))
	require.NoError(t, err)
	assert.Equal(t, "ITX-1", f.Parent)
}

// TestFetchIssueFamilyReadsTheFiles: the parent and every issue whose parent
// it is, with their branches, for merge_pr's same_parent.
func TestFetchIssueFamilyReadsTheFiles(t *testing.T) {
	ctx := context.Background()
	tr, dir := newTestTracker(t)
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Parent\nstate: In Progress\nbranch: itervox/itx-1\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: A\nstate: Todo\nparent: ITX-1\nbranch: itervox/itx-2\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-3.md"), "---\ntitle: B\nstate: Todo\nparent: itx-1\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-4.md"), "---\ntitle: Elsewhere\nstate: Todo\n---\n")

	fam, err := tr.FetchIssueFamily(ctx, "ITX-3")
	require.NoError(t, err)
	require.NotNil(t, fam.Parent)
	assert.Equal(t, "ITX-1", fam.Parent.Identifier)
	require.NotNil(t, fam.Parent.BranchName)
	assert.Equal(t, "itervox/itx-1", *fam.Parent.BranchName)
	require.Len(t, fam.Children, 2, "every sub-issue, the asking one among them; a parent named in another case counts")
	assert.Equal(t, "ITX-2", fam.Children[0].Identifier)
	require.NotNil(t, fam.Children[0].BranchName)
	assert.Equal(t, "itervox/itx-2", *fam.Children[0].BranchName)
	assert.Equal(t, "ITX-3", fam.Children[1].Identifier)
	assert.Nil(t, fam.Children[1].BranchName)

	none, err := tr.FetchIssueFamily(ctx, "ITX-4")
	require.NoError(t, err)
	assert.Nil(t, none.Parent)
	assert.Empty(t, none.Children)

	var nf *tracker.NotFoundError
	_, err = tr.FetchIssueFamily(ctx, "ITX-9")
	require.ErrorAs(t, err, &nf)
}

// TestFetchIssueFamilyFailsClosed: a family is never handed out in part.
func TestFetchIssueFamilyFailsClosed(t *testing.T) {
	ctx := context.Background()
	t.Run("missing parent", func(t *testing.T) {
		tr, dir := newTestTracker(t)
		writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: A\nstate: Todo\nparent: ITX-1\n---\n")
		_, err := tr.FetchIssueFamily(ctx, "ITX-2")
		require.ErrorContains(t, err, "parent ITX-1 has no issue file")
	})
	t.Run("a file that does not parse", func(t *testing.T) {
		tr, dir := newTestTracker(t)
		writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Parent\nstate: Todo\n---\n")
		writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: A\nstate: Todo\nparent: ITX-1\n---\n")
		writeRaw(t, filepath.Join(dir, "ITX-3.md"), "---\ntitle: B\nstate: [broken\n---\n")
		_, err := tr.FetchIssueFamily(ctx, "ITX-2")
		require.ErrorContains(t, err, "cannot all be read", "ITX-3 might be another sub-issue")
	})
	t.Run("its own parent", func(t *testing.T) {
		tr, dir := newTestTracker(t)
		writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Loop\nstate: Todo\nparent: ITX-1\n---\n")
		_, err := tr.FetchIssueFamily(ctx, "ITX-1")
		require.ErrorContains(t, err, "is its own parent")
	})
}

// TestAssigneeNarrowsTheListsNotReadsByID: with tracker.assignee, the
// candidates and the board list only that person's issues (ignoring case);
// a read by ID (a running issue's state, a detail) is not narrowed, so a
// reassigned issue's run is still followed.
func TestAssigneeNarrowsTheListsNotReadsByID(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "issues")
	writeRaw(t, filepath.Join(dir, "ITX-1.md"), "---\ntitle: Mine\nstate: Todo\nassignee: Alex\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-2.md"), "---\ntitle: Shared\nstate: Todo\nassignee: [bo, alex]\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-3.md"), "---\ntitle: Theirs\nstate: Todo\nassignee: bo\n---\n")
	writeRaw(t, filepath.Join(dir, "ITX-4.md"), "---\ntitle: Nobody's\nstate: Backlog\n---\n")
	tr := New(Config{Dir: dir, ActiveStates: []string{"Todo"}, Assignee: " alex "})

	idsOf := func(is []domain.Issue, err error) []string {
		require.NoError(t, err)
		var out []string
		for _, i := range is {
			out = append(out, i.Identifier)
		}
		return out
	}
	assert.Equal(t, []string{"ITX-1", "ITX-2"}, idsOf(tr.FetchCandidateIssues(ctx)))
	assert.Equal(t, []string{"ITX-1", "ITX-2"}, idsOf(tr.FetchIssuesByStates(ctx, []string{"Todo", "Backlog"})))

	byID, err := tr.FetchIssueStatesByIDs(ctx, []string{"ITX-3", "ITX-4"})
	require.NoError(t, err)
	assert.Len(t, byID, 2)
	_, err = tr.FetchIssueDetail(ctx, "ITX-3")
	require.NoError(t, err)

	everyone := New(Config{Dir: dir, ActiveStates: []string{"Todo"}})
	all, err := everyone.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	assert.Len(t, all, 3, "without tracker.assignee every issue is listed")
}

// TestAScopedTrackerOwnsTheIssuesItWrites: with tracker.assignee, a task
// created with New task and an issue the sync pulls are the scope's, so the
// daemon lists and starts them; an issue created with no assignee (an
// agent's, a split under plan_split.assignee none) stays unassigned, as on
// Linear (#182), and one given an assignee keeps it.
func TestAScopedTrackerOwnsTheIssuesItWrites(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "issues")
	tr := New(Config{Dir: dir, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}, Assignee: "alex"})
	task, err := tr.CreateLocalTask(ctx, "Colour the diff output", "", "Todo")
	require.NoError(t, err)
	assert.Equal(t, []string{"alex"}, task.Assignees)
	bos, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "Bo's", State: "Todo", Assignees: []string{"bo"}})
	require.NoError(t, err)
	agents, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "An agent's follow-up", State: "Todo"})
	require.NoError(t, err)
	assert.Empty(t, agents.Assignees)
	onTracker, err := tr.CreateIssue(ctx, "", tracker.NewIssue{Title: "New task, as a tracker issue", State: "Todo", OperatorTask: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"alex"}, onTracker.Assignees)
	pulled, err := tr.CreateSyncIssue(SyncIssue{Title: "Pulled", State: "Todo", Remote: "ENG-5"})
	require.NoError(t, err)

	cands, err := tr.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	var ids []string
	for _, c := range cands {
		ids = append(ids, c.Identifier)
	}
	assert.ElementsMatch(t, []string{task.Identifier, onTracker.Identifier, pulled.Identifier}, ids, "%s is bo's, %s nobody's", bos.Identifier, agents.Identifier)
}
