package tracker_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	ghclient "github.com/vnovick/itervox/internal/tracker/github"
	"github.com/vnovick/itervox/internal/tracker/local"
)

// #388: a plan split's sub-issue carries the parent's assignee, is linked
// under the parent, and blocks it (the hold), per adapter.

// TestCreateIssueSplitFieldsLinear: the assignee (the first of
// in.Assignees) and the parent go into the one issueCreate; BlocksID adds a
// "blocks" relation from the new issue, except when it is the parent, whose
// children Linear already reads as its blockers. Nothing of it is sent
// when the fields are empty.
func TestCreateIssueSplitFieldsLinear(t *testing.T) {
	f, client := newLinearCreateFake(t)
	is, err := client.CreateIssue(t.Context(), "uuid-src", tracker.NewIssue{
		Title: "Step 1", State: "Todo", Labels: []string{"bug"},
		Assignees: []string{"user-1", "user-2"}, ParentID: "uuid-parent", BlocksID: "uuid-parent",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"user-1"}, is.Assignees)
	create := f.named("ItervoxCreateIssue")
	require.Len(t, create, 1)
	input := create[0].Variables["input"].(map[string]any)
	assert.Equal(t, "user-1", input["assigneeId"])
	assert.Equal(t, "uuid-parent", input["parentId"])
	assert.Equal(t, []any{"lbl-bug"}, input["labelIds"])
	assert.Empty(t, f.named("ItervoxSyncRelationCreate"), "a linked parent is held by its children: no extra relation")

	_, err = client.CreateIssue(t.Context(), "uuid-src", tracker.NewIssue{Title: "Step 2", State: "Todo", BlocksID: "uuid-parent"})
	require.NoError(t, err)
	rel := f.named("ItervoxSyncRelationCreate")
	require.Len(t, rel, 1)
	assert.Equal(t, map[string]any{"issueId": "uuid-new", "relatedIssueId": "uuid-parent", "type": "blocks"},
		rel[0].Variables["input"], "the new issue blocks the unlinked parent")
	create = f.named("ItervoxCreateIssue")
	require.Len(t, create, 2)
	assert.NotContains(t, create[1].Variables["input"], "parentId")
	assert.NotContains(t, create[1].Variables["input"], "assigneeId")
}

// ghSplitFake serves the create, the sub-issue link and the parent's body
// edit, recording each request.
type ghSplitFake struct {
	mu         sync.Mutex
	posts      []map[string]any
	subIssues  []map[string]any
	parentBody string
	patches    []map[string]any
	subStatus  int
}

func newGHSplitFake(t *testing.T) (*ghSplitFake, *ghclient.Client) {
	t.Helper()
	f := &ghSplitFake{parentBody: "Retry safely.\n\nBlocked by #3 " + syncBlockersMarker(), subStatus: http.StatusCreated}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		if r.Method != http.MethodGet {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues":
			f.posts = append(f.posts, body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9008, "number": 8, "title": body["title"], "state": "open",
				"body": body["body"], "labels": []any{map[string]any{"name": "todo"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/7/sub_issues":
			f.subIssues = append(f.subIssues, body)
			w.WriteHeader(f.subStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "Parent"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "Parent", "state": "open", "body": f.parentBody})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/repo/issues/7":
			f.patches = append(f.patches, body)
			f.parentBody, _ = body["body"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "Parent", "state": "open", "body": f.parentBody})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/7/comments":
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/owner/repo/issues/3" || r.URL.Path == "/repos/owner/repo/issues/8"):
			n := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/issues/")
			_ = json.NewEncoder(w).Encode(map[string]any{"number": map[string]int{"3": 3, "8": 8}[n], "title": "Blocker", "state": "open",
				"labels": []any{map[string]any{"name": "todo"}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, ghclient.NewClient(ghclient.ClientConfig{
		APIKey: "test-" + "token", ProjectSlug: "owner/repo", Endpoint: srv.URL,
		ActiveStates: []string{"todo", "in progress"}, TerminalStates: []string{"done"},
	})
}

// TestCreateIssueSplitFieldsGitHub: the assignees go in the create
// request; the parent link adds the new issue (by its REST id) as a
// sub-issue of the parent; BlocksID adds it to the parent's managed
// "Blocked by" line, keeping the parent's description and the blockers
// already on the line, so the body parser holds the parent. A failed link
// returns the created issue with the error.
func TestCreateIssueSplitFieldsGitHub(t *testing.T) {
	f, client := newGHSplitFake(t)
	is, err := client.CreateIssue(t.Context(), "7", tracker.NewIssue{
		Title: "Step 1", Body: "Do step 1", State: "todo",
		Assignees: []string{"ada", "ada", " "}, ParentID: "7", BlocksID: "7",
	})
	require.NoError(t, err)
	assert.Equal(t, "#8", is.Identifier)
	require.Len(t, f.posts, 1)
	assert.Equal(t, []any{"ada"}, f.posts[0]["assignees"])
	require.Len(t, f.subIssues, 1)
	assert.Equal(t, map[string]any{"sub_issue_id": float64(9008)}, f.subIssues[0])
	require.Len(t, f.patches, 1)
	assert.Equal(t, "Retry safely.\n\nBlocked by #3, #8 "+syncBlockersMarker(), f.parentBody)

	parent, err := client.FetchIssueDetail(t.Context(), "7")
	require.NoError(t, err)
	var blockers []string
	for _, b := range parent.BlockedBy {
		blockers = append(blockers, *b.ID)
	}
	assert.ElementsMatch(t, []string{"3", "8"}, blockers, "the parent reads the new issue as its blocker")

	_, err = client.CreateIssue(t.Context(), "7", tracker.NewIssue{Title: "Step 1 again", State: "todo", BlocksID: "7"})
	require.NoError(t, err)
	assert.Len(t, f.patches, 1, "a blocker already on the line is not written again")

	_, err = client.CreateIssue(t.Context(), "7", tracker.NewIssue{Title: "Plain", State: "todo"})
	require.NoError(t, err)
	assert.NotContains(t, f.posts[len(f.posts)-1], "assignees")
	assert.Len(t, f.subIssues, 1, "no parent, no link")

	f.subStatus = http.StatusUnprocessableEntity
	is, err = client.CreateIssue(t.Context(), "7", tracker.NewIssue{Title: "Step 2", State: "todo", ParentID: "7"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "#8 was created but adding it as a sub-issue of #7 failed")
	require.NotNil(t, is, "the created issue comes back with the error")
	assert.Equal(t, "#8", is.Identifier)
}

// TestCreateIssueSplitFieldsLocal: BlocksID adds the new issue to that
// issue's blocked_by on disk, so its next read is blocked by it; the
// assignee and the parent go to the new issue's assignee and parent (a
// link, never a blocker).
func TestCreateIssueSplitFieldsLocal(t *testing.T) {
	dir := t.TempDir()
	cfg := local.Config{Dir: dir, Prefix: "ITX", ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}}
	tr := local.New(cfg)
	parent, err := tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "Parent", State: "Todo"})
	require.NoError(t, err)
	child, err := tr.CreateIssue(t.Context(), parent.ID, tracker.NewIssue{
		Title: "Step 1", State: "Todo", Assignees: []string{"ada"}, ParentID: parent.ID, BlocksID: parent.ID,
	})
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(dir, "ITX-1.md"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `blocked_by: ["ITX-2"]`)
	childRaw, err := os.ReadFile(filepath.Join(dir, "ITX-2.md"))
	require.NoError(t, err)
	assert.Contains(t, string(childRaw), "\nparent: ITX-1\nassignee: ada\n")
	assert.NotContains(t, string(childRaw), "blocked_by", "the parent link does not block the sub-issue")

	again, err := local.New(cfg).FetchIssueDetail(t.Context(), "ITX-1")
	require.NoError(t, err)
	require.Len(t, again.BlockedBy, 1)
	assertBlocker(t, again.BlockedBy[0], child.ID, "ITX-2", "Todo")

	_, err = tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "Orphan", State: "Todo", BlocksID: "ITX-99"})
	require.Error(t, err, "a missing issue to block is an error")
	assert.True(t, strings.Contains(err.Error(), "ITX-3 was created"), err.Error())
}

// TestCreateIssueSplitFieldsMemory: the test tracker keeps the assignees
// and adds the new issue to BlocksID's blockers.
func TestCreateIssueSplitFieldsMemory(t *testing.T) {
	mem := tracker.NewMemoryTracker([]domain.Issue{{ID: "id-p", Identifier: "ENG-1", State: "Todo"}},
		[]string{"Todo"}, []string{"Done"})
	is, err := mem.CreateIssue(t.Context(), "id-p", tracker.NewIssue{Title: "Step", State: "Todo",
		Assignees: []string{"u1"}, BlocksID: "id-p"})
	require.NoError(t, err)
	assert.Equal(t, []string{"u1"}, is.Assignees)
	parent, err := mem.FetchIssueDetail(t.Context(), "id-p")
	require.NoError(t, err)
	require.Len(t, parent.BlockedBy, 1)
	assertBlocker(t, parent.BlockedBy[0], is.ID, is.Identifier, "Todo")
}
