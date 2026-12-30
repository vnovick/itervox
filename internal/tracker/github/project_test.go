package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/github"
)

// A fake GitHub with one Projects (v2) board: its Status field, its items
// (paged two at a time), and the repository's issues, shaped like GitHub's
// REST answers (the api.github.com description's projects-v2 examples: an
// item's fields hold Title first and other fields before Status, one of
// them a single select whose option id is also a Status option's).

type boardItem struct {
	id          int
	contentType string // Issue, PullRequest, DraftIssue
	number      int
	repo        string // owner/name
	status      string // option id, "" for none
	listBody    bool   // the listing carries the issue's body
	updated     string // the item's updated_at, "" for none
}

type fakeBoard struct {
	t         *testing.T
	ownerType string
	mu        sync.Mutex
	items     []*boardItem
	issues    map[int]map[string]any // number → full issue
	patches   []string               // "item=<id> value=<option>"
	added     []int                  // REST issue ids added to the board
	labelHits int                    // requests to any labels endpoint
	failPatch bool
	itemQuery []string // the q of every items listing
	nextItem  int
	nextIssue int
	gone      bool          // every projects endpoint answers 404 (the project was deleted)
	listDelay time.Duration // added to each items page
	listing   chan struct{} // when set, signalled (without blocking) as an items page is asked for
	itemHits  map[int]int   // requests for each items/{id}, reads and moves, found or not
	hidden    map[int]bool  // item ids left out of listings (a card moved between two pages)
}

var boardOptions = []struct{ id, name string }{
	{"o-todo", "Todo"}, {"o-prog", "In Progress"}, {"o-review", "In Review"}, {"o-done", "Done"},
}

const statusFieldID = 100

func newFakeBoard(t *testing.T, ownerType string) (*fakeBoard, *httptest.Server) {
	b := &fakeBoard{t: t, ownerType: ownerType, issues: map[int]map[string]any{}, itemHits: map[int]int{}, nextItem: 50, nextIssue: 20}
	srv := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(srv.Close)
	return b, srv
}

func (b *fakeBoard) issue(number int, body string) {
	b.issues[number] = map[string]any{
		"id": 9000 + number, "number": number, "title": fmt.Sprintf("Issue %d", number), "state": "open",
		"body": body, "labels": []any{}, "repository_url": "https://api.github.com/repos/acme/app",
		"html_url":   fmt.Sprintf("https://github.com/acme/app/issues/%d", number),
		"created_at": "2026-12-01T10:00:00Z", "updated_at": "2026-12-01T10:00:00Z",
	}
}

func (b *fakeBoard) itemJSON(it *boardItem) map[string]any {
	state, updated := "open", any(nil)
	if full, ok := b.issues[it.number]; ok && it.repo == "acme/app" {
		state, _ = full["state"].(string)
		updated = full["updated_at"] // the content is the issue, its own time included
	}
	content := map[string]any{"number": it.number, "title": fmt.Sprintf("Issue %d", it.number), "state": state,
		"labels": []any{}, "repository_url": "https://api.github.com/repos/" + it.repo,
		"html_url": fmt.Sprintf("https://github.com/%s/issues/%d", it.repo, it.number)}
	if updated != nil {
		content["updated_at"] = updated
	}
	if full, ok := b.issues[it.number]; ok && it.listBody && it.repo == "acme/app" {
		content["body"] = full["body"]
	}
	// As GitHub answers: the Title field first, other fields (here another
	// single select), then the Status field, when the item has a status.
	fields := []any{
		map[string]any{"id": 1, "name": "Title", "data_type": "title", "value": map[string]any{
			"raw": content["title"], "html": content["title"], "number": it.number, "state": state}},
		map[string]any{"id": 101, "name": "Priority", "data_type": "single_select",
			"value": map[string]any{"id": "o-done", "name": map[string]any{"raw": "Urgent", "html": "Urgent"}, "color": "RED"}},
	}
	for _, o := range boardOptions {
		if o.id == it.status {
			fields = append(fields, map[string]any{"id": statusFieldID, "name": "Status", "data_type": "single_select",
				"value": map[string]any{"id": o.id, "name": map[string]any{"raw": o.name, "html": o.name}, "color": "GREEN"}})
		}
	}
	item := map[string]any{"id": it.id, "node_id": "PVTI_x", "content_type": it.contentType, "content": content, "fields": fields}
	if it.updated != "" {
		item["updated_at"] = it.updated
	}
	return item
}

func (b *fakeBoard) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items") {
		// Outside the lock, so a test can change the board meanwhile.
		b.mu.Lock()
		delay, signal := b.listDelay, b.listing
		b.mu.Unlock()
		select {
		case signal <- struct{}{}:
		default:
		}
		time.Sleep(delay)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	path := r.URL.Path
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	prefix := "/users/acme/projectsV2/3"
	if b.ownerType == "Organization" {
		prefix = "/orgs/acme/projectsV2/3"
	}
	switch {
	case b.gone && strings.Contains(path, "/projectsV2/"):
		write(http.StatusNotFound, map[string]any{"message": "Not Found"})
	case strings.Contains(path, "/labels"):
		b.labelHits++
		write(http.StatusOK, []any{})
	case r.Method == http.MethodGet && path == "/users/acme":
		write(http.StatusOK, map[string]any{"login": "acme", "type": b.ownerType})
	case r.Method == http.MethodGet && path == prefix+"/fields":
		var opts []any
		for _, o := range boardOptions {
			opts = append(opts, map[string]any{"id": o.id, "name": map[string]any{"raw": o.name, "html": o.name}})
		}
		write(http.StatusOK, []any{
			map[string]any{"id": 1, "name": "Title", "data_type": "title"},
			map[string]any{"id": 101, "name": "Priority", "data_type": "single_select", "options": []any{
				map[string]any{"id": "o-done", "name": map[string]any{"raw": "Urgent", "html": "Urgent"}}}},
			map[string]any{"id": statusFieldID, "name": "Status", "data_type": "single_select", "options": opts},
		})
	case r.Method == http.MethodGet && path == prefix+"/items":
		assert.Equal(b.t, strconv.Itoa(statusFieldID), r.URL.Query().Get("fields"), "the status field's value is asked for")
		b.itemQuery = append(b.itemQuery, r.URL.Query().Get("q"))
		start := 0
		if after := r.URL.Query().Get("after"); after != "" {
			start, _ = strconv.Atoi(after)
		}
		var listed []*boardItem
		for _, it := range b.items {
			if !b.hidden[it.id] {
				listed = append(listed, it)
			}
		}
		if r.URL.Query().Get("q") == "is:open" { // the project filter syntax, as GitHub applies it
			all := listed
			listed = nil
			for _, it := range all {
				if full, ok := b.issues[it.number]; !ok || it.repo != "acme/app" || full["state"] != "closed" {
					listed = append(listed, it)
				}
			}
		}
		end := min(start+2, len(listed))
		var page []any
		for _, it := range listed[start:end] {
			page = append(page, b.itemJSON(it))
		}
		if end < len(listed) {
			q := r.URL.Query()
			q.Set("after", strconv.Itoa(end))
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, path, q.Encode()))
		}
		if page == nil {
			page = []any{}
		}
		write(http.StatusOK, page)
	case strings.HasPrefix(path, prefix+"/items/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, prefix+"/items/"))
		b.itemHits[id]++
		var it *boardItem
		for _, x := range b.items {
			if x.id == id {
				it = x
			}
		}
		if it == nil {
			write(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		if r.Method == http.MethodPatch {
			if b.failPatch {
				write(http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"})
				return
			}
			var body struct {
				Fields []struct {
					ID    int    `json:"id"`
					Value string `json:"value"`
				} `json:"fields"`
			}
			require.NoError(b.t, json.NewDecoder(r.Body).Decode(&body))
			require.Len(b.t, body.Fields, 1)
			assert.Equal(b.t, statusFieldID, body.Fields[0].ID)
			it.status = body.Fields[0].Value
			b.patches = append(b.patches, fmt.Sprintf("item=%d value=%s", id, it.status))
		} else {
			assert.Equal(b.t, strconv.Itoa(statusFieldID), r.URL.Query().Get("fields"))
		}
		write(http.StatusOK, b.itemJSON(it))
	case r.Method == http.MethodPost && path == prefix+"/items":
		var body struct {
			Type string `json:"type"`
			ID   int    `json:"id"`
		}
		require.NoError(b.t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(b.t, "Issue", body.Type)
		b.added = append(b.added, body.ID)
		b.nextItem++
		b.items = append(b.items, &boardItem{id: b.nextItem, contentType: "Issue", number: body.ID - 9000, repo: "acme/app"})
		write(http.StatusCreated, map[string]any{"id": b.nextItem})
	case r.Method == http.MethodPost && path == "/repos/acme/app/issues":
		var body map[string]any
		require.NoError(b.t, json.NewDecoder(r.Body).Decode(&body))
		b.nextIssue++
		b.issue(b.nextIssue, fmt.Sprint(body["body"]))
		created := b.issues[b.nextIssue]
		created["title"] = body["title"]
		var labels []any
		for _, l := range toStrings(body["labels"]) {
			labels = append(labels, map[string]any{"name": l})
		}
		created["labels"] = labels
		write(http.StatusCreated, created)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/comments"):
		write(http.StatusOK, []any{})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/app/issues/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/repos/acme/app/issues/"))
		if full, ok := b.issues[n]; ok {
			write(http.StatusOK, full)
			return
		}
		write(http.StatusNotFound, map[string]any{"message": "Not Found"})
	default:
		b.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		write(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

// newBoardClient is a project-mode client over the fake board. Its active
// states spell In Progress differently from the board, as a config may.
func newBoardClient(srv *httptest.Server, query string) *github.Client {
	return github.NewClient(github.ClientConfig{
		APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL,
		ActiveStates: []string{"Todo", "In progress"}, TerminalStates: []string{"Done"}, CompletionState: "In Review",
		Project: &github.ProjectConfig{Number: 3, Query: query},
	})
}

// seedBoard: #1 Todo (listed without its body, which names a blocker), #2 In
// Progress (listed with its body), #3 Done, #4 on the board with no status,
// #5 not on the board; plus a draft, a pull request and another
// repository's Todo issue.
func seedBoard(b *fakeBoard) {
	b.issue(1, "Do it.\n\nBlocked by #2")
	b.issue(2, "Started.\n\nBlocked by #5") // #5 is not on the board
	b.issue(3, "Finished.")
	b.issue(4, "Unsorted.")
	b.issue(5, "Not on the board.")
	b.items = []*boardItem{
		{id: 11, contentType: "Issue", number: 1, repo: "acme/app", status: "o-todo"},
		{id: 12, contentType: "Issue", number: 2, repo: "acme/app", status: "o-prog", listBody: true},
		{id: 13, contentType: "DraftIssue", status: "o-todo"},
		{id: 14, contentType: "PullRequest", number: 7, repo: "acme/app", status: "o-todo"},
		{id: 15, contentType: "Issue", number: 9, repo: "acme/other", status: "o-todo"},
		{id: 16, contentType: "Issue", number: 3, repo: "acme/app", status: "o-done"},
		{id: 17, contentType: "Issue", number: 4, repo: "acme/app"},
	}
}

// TestProjectModeCandidatesComeFromTheBoard: the candidates are this
// repository's issues whose board status is an active state (every page,
// drafts, pull requests and other repositories skipped), named as the
// config spells the state; an issue listed without its body is read in full,
// so its blockers are known; a blocker that is not on the board does not
// list the board again.
func TestProjectModeCandidatesComeFromTheBoard(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "is:open")

	got, err := c.FetchCandidateIssues(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "#1", got[0].Identifier)
	assert.Equal(t, "Todo", got[0].State)
	require.NotNil(t, got[0].Description)
	assert.Contains(t, *got[0].Description, "Do it.")
	require.Len(t, got[0].BlockedBy, 1, "the full read found the blocker line the listing left out")
	assert.Equal(t, "#2", *got[0].BlockedBy[0].Identifier)
	assert.Equal(t, "In progress", got[1].State, "the configured spelling of the board's In Progress")
	assert.Equal(t, []string{"is:open", "is:open", "is:open", "is:open"}, b.itemQuery,
		"one listing of four pages, q on each: #2's blocker #5, not on the board, does not list the board again")
	assert.Zero(t, b.labelHits, "no state labels are read in project mode")

	done, err := c.FetchIssuesByStates(context.Background(), []string{"Done"})
	require.NoError(t, err)
	require.Len(t, done, 1)
	assert.Equal(t, "#3", done[0].Identifier)
}

// TestProjectModeReadsByIDAskTheBoard: a running issue's state, and its
// detail, come from its item on the board now; an issue on the board with no
// status, or not on it, has no state.
func TestProjectModeReadsByIDAskTheBoard(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()

	got, err := c.FetchIssueStatesByIDs(ctx, []string{"3", "4", "5"})
	require.NoError(t, err)
	states := map[string]string{}
	for _, is := range got {
		states[is.Identifier] = is.State
	}
	assert.Equal(t, map[string]string{"#3": "Done", "#4": "", "#5": ""}, states)

	b.mu.Lock()
	b.items[0].status = "o-review" // moved on the board since the listing
	b.mu.Unlock()
	detail, err := c.FetchIssueDetail(ctx, "1")
	require.NoError(t, err)
	assert.Equal(t, "In Review", detail.State, "read from the item now, not from the listing")
	require.NotNil(t, detail.Description)
	assert.Contains(t, *detail.Description, "Blocked by #2")
}

// TestProjectModeMovesIssuesOnTheBoard: a state change sets the item's status
// (the option's id, never a label); an issue not on the board is added first;
// a state the board has no option for is an error naming it.
func TestProjectModeMovesIssuesOnTheBoard(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()

	require.NoError(t, c.UpdateIssueState(ctx, "1", "Done"))
	require.NoError(t, c.UpdateIssueState(ctx, "#5", "in progress"))
	b.mu.Lock()
	assert.Equal(t, []string{"item=11 value=o-done", "item=51 value=o-prog"}, b.patches)
	assert.Equal(t, []int{9005}, b.added, "#5 was added to the board by its REST id")
	assert.Zero(t, b.labelHits)
	b.mu.Unlock()

	err := c.UpdateIssueState(ctx, "1", "Shipped")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"Shipped" is not an option of the "Status" field`)
}

// TestProjectModeNewIssuesGoOnTheBoard: a new issue is created without a
// state label and put on the board in its state; when that fails it has no
// state and the failure is an owed follow-up that LinkIssue redoes.
func TestProjectModeNewIssuesGoOnTheBoard(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()

	is, err := c.CreateIssue(ctx, "1", tracker.NewIssue{Title: "Follow-up", State: "Todo", Labels: []string{"bug"}})
	require.NoError(t, err)
	assert.Equal(t, "Todo", is.State)
	b.mu.Lock()
	created := b.issues[21]
	assert.Equal(t, []any{map[string]any{"name": "bug"}}, created["labels"], "no state label")
	assert.Equal(t, []string{"item=51 value=o-todo"}, b.patches)
	b.failPatch = true
	b.mu.Unlock()

	is, err = c.CreateIssue(ctx, "1", tracker.NewIssue{Title: "Another", State: "Todo"})
	var fe *tracker.FollowUpError
	require.ErrorAs(t, err, &fe)
	assert.Equal(t, []string{tracker.FollowUpStatus}, fe.Failed)
	require.NotNil(t, is, "the issue exists")
	assert.Empty(t, is.State, "not on the board yet")

	b.mu.Lock()
	b.failPatch = false
	b.mu.Unlock()
	require.NoError(t, c.LinkIssue(ctx, is.ID, "1", tracker.NewIssue{State: "Todo"}, fe.Failed))
	b.mu.Lock()
	assert.Equal(t, "item=52 value=o-todo", b.patches[len(b.patches)-1])
	b.mu.Unlock()
}

// TestProjectModeOrganizationBoard: an organization's project is read under
// /orgs/.
func TestProjectModeOrganizationBoard(t *testing.T) {
	b, srv := newFakeBoard(t, "Organization")
	seedBoard(b)
	got, err := newBoardClient(srv, "").FetchCandidateIssues(context.Background())
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

// TestProjectModeHasNoIncrementalReads: a status change leaves the issue's
// update time alone, so the store and the sync do full reads.
func TestProjectModeHasNoIncrementalReads(t *testing.T) {
	_, srv := newFakeBoard(t, "User")
	project := newBoardClient(srv, "")
	_, ok := tracker.IncrementalOn(project)
	assert.False(t, ok)
	_, _, err := project.FetchIssuesUpdatedSince(context.Background(), time.Now())
	require.Error(t, err)

	labels := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL})
	_, ok = tracker.IncrementalOn(labels)
	assert.True(t, ok, "label mode keeps its incremental reads")
}

// TestProjectCheckNamesMissingOptions: itervox doctor's read of the board
// names the configured states its status field has no option for.
func TestProjectCheckNamesMissingOptions(t *testing.T) {
	_, srv := newFakeBoard(t, "User")
	c := github.NewClient(github.ClientConfig{
		APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL,
		ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done", "Cancelled"}, BacklogStates: []string{"Backlog"},
		Project: &github.ProjectConfig{Number: 3},
	})
	check, err := c.CheckProject(context.Background(), "In Progress", "Failed") // the working and failed states
	require.NoError(t, err)
	assert.Equal(t, "Status", check.Field)
	assert.Equal(t, []string{"Todo", "In Progress", "In Review", "Done"}, check.Options)
	assert.Equal(t, []string{"Cancelled", "Backlog", "Failed"}, check.Missing, "a working state on the board is not missing; the failed state is")
	check, err = c.CheckProject(context.Background(), "Doing")
	require.NoError(t, err)
	assert.Contains(t, check.Missing, "Doing", "a working state the board lacks is named")

	wrong := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL,
		Project: &github.ProjectConfig{Number: 3, StatusField: "Stage"}})
	_, err = wrong.CheckProject(context.Background(), "")
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), `no single-select field named "Stage"`), err.Error())
	assert.False(t, errors.Is(err, tracker.ErrNotFound))
}

// TestProjectModeClosedIssuesAreTerminal: a closed issue is terminal whatever
// its card says, as in label mode: it is no candidate, its running worker is
// stopped, and a closed blocker that is not on the board unblocks its
// dependents.
func TestProjectModeClosedIssuesAreTerminal(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	b.issues[1]["state"] = "closed" // its card is still in Todo
	b.issues[5]["state"] = "closed" // #2's blocker, not on the board
	c := newBoardClient(srv, "")
	ctx := context.Background()

	got, err := c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	require.Len(t, got, 1, "the closed #1 is no candidate")
	assert.Equal(t, "#2", got[0].Identifier)
	require.Len(t, got[0].BlockedBy, 1)
	require.NotNil(t, got[0].BlockedBy[0].State, "a closed blocker off the board has a state")
	assert.Equal(t, "Done", *got[0].BlockedBy[0].State)

	done, err := c.FetchIssuesByStates(ctx, []string{"Done"})
	require.NoError(t, err)
	var ids []string
	for _, is := range done {
		ids = append(ids, is.Identifier)
	}
	assert.ElementsMatch(t, []string{"#1", "#3"}, ids)

	byID, err := c.FetchIssueStatesByIDs(ctx, []string{"1"})
	require.NoError(t, err)
	require.Len(t, byID, 1)
	assert.Equal(t, "Done", byID[0].State, "a running worker on it is stopped")
}

// TestProjectModeAnUnreadableProjectFailsReads: when the project is deleted or
// the token loses access (GitHub answers 404), reads fail; they never report
// the issue as deleted or as off the board, which would stop its worker.
func TestProjectModeAnUnreadableProjectFailsReads(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()
	_, err := c.FetchCandidateIssues(ctx) // the owner, the field and the items are known
	require.NoError(t, err)
	b.mu.Lock()
	b.gone = true
	b.mu.Unlock()

	for _, ids := range [][]string{{"1"}, {"5"}} { // an issue on the board, then one off it
		got, err := c.FetchIssueStatesByIDs(ctx, ids)
		require.Error(t, err, "%v: %+v", ids, got)
		assert.False(t, errors.Is(err, tracker.ErrNotFound), "never read as the issue being gone")
		assert.Contains(t, err.Error(), "not found, or this token cannot read it")
	}
	err = c.UpdateIssueState(ctx, "2", "Done")
	require.Error(t, err)
	assert.False(t, errors.Is(err, tracker.ErrNotFound))
}

// TestProjectModeListsTheBoardOnceForManyReads: reads that need a listing at
// the same time share one; the list reads of one poll share a recent one; a
// new issue goes on the board without one; Itervox's own write drops it.
func TestProjectModeListsTheBoardOnceForManyReads(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()
	pages := func() int {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.itemQuery)
	}

	b.mu.Lock()
	b.listDelay = 20 * time.Millisecond
	b.mu.Unlock()
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.FetchIssueStatesByIDs(ctx, []string{"5"}) // off the board: a listing decides
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, 4, pages(), "one listing (four pages) for six reads at once")
	b.mu.Lock()
	b.listDelay = 0
	b.mu.Unlock()

	_, err := c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	_, err = c.FetchIssuesByStates(ctx, []string{"Done"})
	require.NoError(t, err)
	assert.Equal(t, 4, pages(), "a listing this recent serves the list reads")

	require.NoError(t, c.UpdateIssueState(ctx, "2", "Done")) // a known item: no listing
	assert.Equal(t, 4, pages())
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	assert.Equal(t, 8, pages(), "Itervox's own move dropped the listing")

	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops it again
	_, err = c.CreateIssue(ctx, "1", tracker.NewIssue{Title: "Follow-up", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, 8, pages(), "a new issue is added without listing the board")
	b.mu.Lock()
	assert.Equal(t, []int{9021}, b.added)
	b.mu.Unlock()
}

// TestProjectModeAddsAnIssueRemovedFromTheBoardAgain: a card a person removed
// since the board was listed is found missing when Itervox moves the issue,
// and the issue is added to the board again and moved.
func TestProjectModeAddsAnIssueRemovedFromTheBoardAgain(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := context.Background()
	_, err := c.FetchCandidateIssues(ctx) // #1's item (11) is known
	require.NoError(t, err)
	b.mu.Lock()
	b.items = b.items[1:] // a person removes #1's card
	b.mu.Unlock()

	require.NoError(t, c.UpdateIssueState(ctx, "1", "Done"))
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, []int{9001}, b.added, "added to the board again by its REST id")
	assert.Equal(t, []string{"item=51 value=o-done"}, b.patches)
}

// TestProjectModeAListingWhoseCallerGaveUp: a read waiting for a listing
// another caller started, whose request is then cancelled, lists the board
// for itself instead of failing with the other caller's cancellation.
func TestProjectModeAListingWhoseCallerGaveUp(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	_, err := c.CheckProject(context.Background(), "") // the owner and the field are known
	require.NoError(t, err)
	started := make(chan struct{}, 1)
	b.mu.Lock()
	b.listDelay, b.listing = 300*time.Millisecond, started
	b.mu.Unlock()

	first, cancel := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := c.FetchCandidateIssues(first)
		firstDone <- err
	}()
	<-started // the first caller's listing is under way
	b.mu.Lock()
	b.listing = nil
	b.listDelay = 0
	b.mu.Unlock()
	secondDone := make(chan error, 1)
	go func() {
		_, err := c.FetchIssuesByStates(context.Background(), []string{"Done"})
		secondDone <- err
	}()
	time.Sleep(50 * time.Millisecond) // the second read waits for that listing
	cancel()
	require.ErrorIs(t, <-firstDone, context.Canceled)
	require.NoError(t, <-secondDone, "the other caller's cancellation is not this read's error")
}

// TestProjectModeAClosedBlockerFilteredOutOfTheListing: with the documented
// query "is:open" the listing leaves out closed issues, a closed blocker
// included; read by ID it is still terminal, so its dependent is unblocked.
func TestProjectModeAClosedBlockerFilteredOutOfTheListing(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	b.issues[5]["state"] = "closed"
	b.items = append(b.items, &boardItem{id: 18, contentType: "Issue", number: 5, repo: "acme/app", status: "o-todo"}) // on the board, card still Todo
	got, err := newBoardClient(srv, "is:open").FetchCandidateIssues(context.Background())
	require.NoError(t, err)
	var two *domain.Issue
	for i := range got {
		if got[i].Identifier == "#2" {
			two = &got[i]
		}
	}
	require.NotNil(t, two)
	require.Len(t, two.BlockedBy, 1)
	require.NotNil(t, two.BlockedBy[0].State)
	assert.Equal(t, "Done", *two.BlockedBy[0].State)
}

// TestProjectModeAMovedCardIsAnUpdate: a card moved on the board changes
// its item, not the issue; the issue's UpdatedAt is the later of the two, in
// the listing and read by ID, so a person's move counts as an update where
// UpdatedAt decides (the outbox, the store).
func TestProjectModeAMovedCardIsAnUpdate(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	b.items[0].updated = "2026-12-20T10:00:00Z" // #1's card moved after the issue's own 2026-12-01
	b.items[1].updated = "2026-11-01T10:00:00Z" // #2's item is older than the issue: the issue's time stands
	c := newBoardClient(srv, "")
	want := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	got, err := c.FetchCandidateIssues(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.NotNil(t, got[0].UpdatedAt)
	assert.True(t, got[0].UpdatedAt.Equal(want), "listing: %s", got[0].UpdatedAt)
	require.NotNil(t, got[1].UpdatedAt)
	assert.True(t, got[1].UpdatedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)), "listing: %s", got[1].UpdatedAt)

	byID, err := c.FetchIssueStatesByIDs(context.Background(), []string{"1"})
	require.NoError(t, err)
	require.Len(t, byID, 1)
	require.NotNil(t, byID[0].UpdatedAt)
	assert.True(t, byID[0].UpdatedAt.Equal(want), "by ID: %s", byID[0].UpdatedAt)
}

// TestProjectModeTakesNoFilter: a project board's reads ignore filters, so
// the client offers no filter conditions (a saved filter is refused).
func TestProjectModeTakesNoFilter(t *testing.T) {
	_, srv := newFakeBoard(t, "User")
	assert.Empty(t, newBoardClient(srv, "").FilterConditions())
	labels := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL})
	assert.NotEmpty(t, labels.FilterConditions())
}

// TestProjectModeRefusesScopedCreates: a scoped create would put its state
// in a label the board does not read; it is refused, and nothing is created.
func TestProjectModeRefusesScopedCreates(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	_, err := newBoardClient(srv, "").CreateScopedIssue(context.Background(), tracker.IssueDraft{Title: "T", State: "Todo"})
	require.ErrorContains(t, err, "not supported with a GitHub project board")
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, 20, b.nextIssue, "no issue was created")
}

// TestLinkIssueOwedStatusWithoutABoard: a status a project-mode create still
// owes, redone once the board is no longer configured, is the state label.
func TestLinkIssueOwedStatusWithoutABoard(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	labels := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app", Endpoint: srv.URL,
		ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
	require.NoError(t, labels.LinkIssue(context.Background(), "1", "", tracker.NewIssue{State: "Todo"}, []string{tracker.FollowUpStatus}))
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Positive(t, b.labelHits, "the state went on as a label")
}

// roundTripFunc is an http.RoundTripper made of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// isItemsListing: r asks for a page of the board's items.
func isItemsListing(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items")
}

// TestProjectModeAFreshLookupTakesANewListing: a move whose item the board
// no longer has (a 404) looks the issue up in a listing started after that
// answer, never in one already under way (it may predate the card's
// removal), so the issue is added to the board again and moved.
func TestProjectModeAFreshLookupTakesANewListing(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #1's item (11) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing

	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	polled := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); polled <- err }() // a poll lists the board
	<-pages
	<-pages // page 2 asked for: page 1, with #1's card, was served
	b.mu.Lock()
	b.items = b.items[1:] // a person removes #1's card now
	b.listing = nil
	b.mu.Unlock()

	require.NoError(t, c.UpdateIssueState(ctx, "1", "Done"))
	require.NoError(t, <-polled)
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, []int{9001}, b.added, "#1 is added to the board again")
	assert.Contains(t, b.patches, fmt.Sprintf("item=%d value=o-done", b.nextItem), "and its new item moved")
}

// TestProjectModeAListingAcrossAForgottenItemIsNotKept: an item forgotten
// (404) while a listing was under way is not read back from that listing,
// which may still hold it: the next read does not ask for the item again.
// (With a filter the item map is only added to, so the stale entry would
// stay.)
func TestProjectModeAListingAcrossAForgottenItemIsNotKept(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "is:open")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #1's item (11) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing

	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	polled := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); polled <- err }()
	<-pages
	<-pages // page 1, with #1's card, was served
	b.mu.Lock()
	b.items = b.items[1:] // a person removes #1's card now
	b.listing = nil
	b.mu.Unlock()

	_, err = c.FetchIssueByIdentifier(ctx, "#1") // item 11 answers 404: #1 is looked up in a new listing
	require.NoError(t, err)
	require.NoError(t, <-polled)
	_, err = c.FetchIssueByIdentifier(ctx, "#1")
	require.NoError(t, err)
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, 1, b.itemHits[11], "the forgotten item is not asked for again")
}

// TestProjectModeAListingThatMissesACardKeepsItsItem: a listing can miss a
// card a person moved between two of its pages. The issue keeps the item it
// had, so a read by ID (reconcile's, the claim check's) still asks that
// item, and a running issue is not taken as off the board and stopped. (An
// item that is gone answers 404 and is dropped then:
// TestProjectModeAddsAnIssueRemovedFromTheBoardAgain.)
func TestProjectModeAListingThatMissesACardKeepsItsItem(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #2's item (12) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Progress")) // drops the kept listing
	b.mu.Lock()
	b.hidden = map[int]bool{12: true} // the next listing misses #2's card
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)

	is, err := c.FetchIssueByIdentifier(ctx, "#2")
	require.NoError(t, err)
	assert.Equal(t, "In progress", is.State)
}

// boardWithSix seeds the board, lists it once (the board, its field and
// the seeded items are known), then puts #6's card (item 18) on it and
// drops the kept listing: #6's item is not known yet.
func boardWithSix(t *testing.T) (*fakeBoard, *github.Client) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	_, err := c.FetchCandidateIssues(t.Context())
	require.NoError(t, err)
	b.mu.Lock()
	b.issue(6, "Six.")
	b.items = append(b.items, &boardItem{id: 18, contentType: "Issue", number: 6, repo: "acme/app", status: "o-prog"})
	b.mu.Unlock()
	require.NoError(t, c.UpdateIssueState(t.Context(), "2", "In Progress")) // drops the kept listing
	return b, c
}

// whileAMoveHappens runs read while its board listing is slowed and another
// move lands meanwhile, so that listing is returned to read but not kept
// (nor added to the item map).
func whileAMoveHappens(t *testing.T, b *fakeBoard, c *github.Client, read func() error) {
	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- read() }()
	<-pages
	require.NoError(t, c.UpdateIssueState(t.Context(), "1", "In Review"))
	b.mu.Lock()
	b.listDelay, b.listing = 0, nil
	b.mu.Unlock()
	require.NoError(t, <-done)
}

// sixReadsInProgressThoughAListingMissesIt hides #6's card from the next
// listing, lists, and reads #6 by ID: it must still ask #6's item.
func sixReadsInProgressThoughAListingMissesIt(t *testing.T, b *fakeBoard, c *github.Client, want string) {
	b.mu.Lock()
	b.hidden = map[int]bool{18: true}
	b.mu.Unlock()
	_, err := c.FetchCandidateIssues(t.Context())
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(t.Context(), "#6")
	require.NoError(t, err)
	assert.Equal(t, want, is.State)
}

// TestProjectModeAnItemFoundByALookupIsKept: an item Itervox found in a
// listing it could not keep (a move happened while it was taken) is
// remembered, so a later listing that misses the card does not make a
// read by ID take the issue as off the board (and stop its worker).
func TestProjectModeAnItemFoundByALookupIsKept(t *testing.T) {
	b, c := boardWithSix(t)
	whileAMoveHappens(t, b, c, func() error {
		_, err := c.FetchIssueByIdentifier(t.Context(), "#6") // #6's item is unknown: looked up in a listing
		return err
	})
	sixReadsInProgressThoughAListingMissesIt(t, b, c, "In progress")
}

// TestProjectModeAMovedItemIsKept: an item Itervox has just moved is
// remembered, so a later listing that misses the card does not make a
// read by ID take the issue as off the board.
func TestProjectModeAMovedItemIsKept(t *testing.T) {
	b, c := boardWithSix(t)
	whileAMoveHappens(t, b, c, func() error {
		return c.UpdateIssueState(t.Context(), "6", "Todo") // #6's item is looked up, then moved
	})
	sixReadsInProgressThoughAListingMissesIt(t, b, c, "Todo")
}

// TestProjectModeAnItemFromAListingTakenAcrossAForgetIsNotRemembered: a
// read that joins a listing taken before another read's 404 (which still
// holds the forgotten item) does not remember the item from it, so the next
// read does not ask the dead item again.
func TestProjectModeAnItemFromAListingTakenAcrossAForgetIsNotRemembered(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #1's item (11) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing
	joined := make(chan struct{}, 8)
	c.OnWaitingForListing(func() { joined <- struct{}{} })

	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 300*time.Millisecond, pages
	b.mu.Unlock()
	polled := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); polled <- err }() // a listing, slowed
	<-pages
	<-pages // page 1, with #1's card, was served
	b.mu.Lock()
	b.items = b.items[1:] // a person removes #1's card now
	b.listing = nil
	b.mu.Unlock()

	reads := make(chan error, 2)
	go func() { _, err := c.FetchIssueByIdentifier(ctx, "#1"); reads <- err }() // item 11: 404, forgotten
	<-joined                                                                    // it waits for a newer listing
	go func() { _, err := c.FetchIssueByIdentifier(ctx, "#1"); reads <- err }() // no known item: a lookup
	<-joined                                                                    // it joins the older listing
	require.NoError(t, <-polled)
	require.NoError(t, <-reads)
	require.NoError(t, <-reads)

	b.mu.Lock()
	before := b.itemHits[11]
	b.mu.Unlock()
	_, err = c.FetchIssueByIdentifier(ctx, "#1")
	require.NoError(t, err)
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, before, b.itemHits[11], "the dead item is not asked again")
}

// TestProjectModeAnUnreadableSpellForgetsNoLiveItemForGood: while the
// board is unreadable (GitHub answers 404 for the whole project), a read of
// a known item fails and the item is forgotten; once access is back, a
// listing learns it again, so a later listing that misses its card does not
// make the running issue read as off the board.
func TestProjectModeAnUnreadableSpellForgetsNoLiveItemForGood(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #2's item (12) is known
	require.NoError(t, err)
	b.mu.Lock()
	b.gone = true
	b.mu.Unlock()
	_, err = c.FetchIssueByIdentifier(ctx, "#2")
	require.Error(t, err, "the read fails while the board is unreadable")
	b.mu.Lock()
	b.gone = false
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx) // a good listing, holding item 12
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Progress")) // drops the kept listing
	b.mu.Lock()
	b.hidden = map[int]bool{12: true} // the next listing misses #2's card
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(ctx, "#2")
	require.NoError(t, err)
	assert.Equal(t, "In progress", is.State)
}

// TestProjectModeATransientPatch404KeepsTheItem: a move whose PATCH answers
// 404 once (not a removal) finds the same item again and moves it; the
// moved item is remembered even though another move kept the retry's
// listing from being merged, so a later listing that misses its card does
// not make the issue read as off the board.
func TestProjectModeATransientPatch404KeepsTheItem(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #1's (11) and #2's (12) items are known
	require.NoError(t, err)
	var once atomic.Bool
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/items/12") && once.CompareAndSwap(false, true) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	moved := make(chan error, 1)
	go func() { moved <- c.UpdateIssueState(ctx, "2", "In Progress") }()
	<-pages                                                         // the retry's listing is under way
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Progress")) // so it is not merged
	b.mu.Lock()
	b.listDelay, b.listing = 0, nil
	b.mu.Unlock()
	require.NoError(t, <-moved, "the retry finds item 12 and moves it")
	id, known := c.KnownProjectItem("2")
	require.True(t, known, "the moved item is remembered")
	require.EqualValues(t, 12, id)
	b.mu.Lock()
	b.hidden = map[int]bool{12: true} // the next listing misses #2's card
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(ctx, "#2")
	require.NoError(t, err)
	assert.Equal(t, "In progress", is.State)
}

// TestProjectModeAReadAfterATransient404LearnsItsItemAgain: a read whose
// item answers 404 once (not a removal) lists afresh and finds the live
// item there; it remembers it even though a move kept that listing from
// being merged, so a later listing that misses the card does not make the
// running issue read as off the board.
func TestProjectModeAReadAfterATransient404LearnsItsItemAgain(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #2's item (12) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Progress")) // drops the kept listing
	var once atomic.Bool
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items/12") && once.CompareAndSwap(false, true) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	type read struct {
		state string
		err   error
	}
	done := make(chan read, 1)
	go func() {
		is, err := c.FetchIssueByIdentifier(ctx, "#2")
		r := read{err: err}
		if is != nil {
			r.state = is.State
		}
		done <- r
	}()
	<-pages                                                       // the 404 path's fresh listing is under way
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Review")) // so it is not merged
	b.mu.Lock()
	b.listDelay, b.listing = 0, nil
	b.mu.Unlock()
	r := <-done
	require.NoError(t, r.err)
	require.Equal(t, "In progress", r.state, "the fresh listing found #2's live item")
	id, known := c.KnownProjectItem("2")
	require.True(t, known, "the live item is learned again")
	require.EqualValues(t, 12, id)

	b.mu.Lock()
	b.hidden = map[int]bool{12: true} // the next listing misses #2's card
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(ctx, "#2")
	require.NoError(t, err)
	assert.Equal(t, "In progress", is.State)
}

// TestProjectModeAForgetAfterTheListingStillWins: a read that found an
// unknown issue's item in a listing remembers it only if that item has not
// been forgotten since that listing started, checked as it remembers: a
// 404 another read got after the listing ended still keeps the item out.
func TestProjectModeAForgetAfterTheListingStillWins(t *testing.T) {
	b, c := boardWithSix(t) // #6's card (item 18) on the board, unknown
	ctx := t.Context()
	id, found, since, err := c.ProjectLookup(ctx, "6") // a read's lookup
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 18, id)

	b.mu.Lock()
	b.items = b.items[:len(b.items)-1] // a person removes #6's card
	b.mu.Unlock()
	is, err := c.FetchIssueByIdentifier(ctx, "#6") // item 18 answers 404: forgotten
	require.NoError(t, err)
	assert.Empty(t, is.State)
	_, known := c.KnownProjectItem("6")
	require.False(t, known)

	c.RememberListedItem("6", id, since) // the first read goes on to remember
	_, known = c.KnownProjectItem("6")
	assert.False(t, known, "an item that answered 404 is not put back from a listing taken before it")
	b.mu.Lock()
	before := b.itemHits[18]
	b.mu.Unlock()
	_, err = c.FetchIssueByIdentifier(ctx, "#6")
	require.NoError(t, err)
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.Equal(t, before, b.itemHits[18], "the dead item is not asked again")
}

// TestProjectModeAnItemForgottenAgainStaysOut: an item's last 404 counts,
// not its first. A listing taken after a one-off 404 but before the card's
// removal still holds the item, and a read that found it there does not put
// it back.
func TestProjectModeAnItemForgottenAgainStaysOut(t *testing.T) {
	b, c := boardWithSix(t) // #6's card (item 18) on the board, unknown
	ctx := t.Context()
	var once atomic.Bool
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items/18") && once.CompareAndSwap(false, true) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	_, _, _, err := c.ProjectLookup(ctx, "6") // a listing: #6's item becomes known
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(ctx, "#6") // a one-off 404; its fresh listing learns 18 again
	require.NoError(t, err)
	require.Equal(t, "In progress", is.State)
	id, found, since, err := c.ProjectLookup(ctx, "6") // a listing taken after that 404
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 18, id)

	b.mu.Lock()
	b.items = b.items[:len(b.items)-1] // a person removes #6's card
	b.mu.Unlock()
	is, err = c.FetchIssueByIdentifier(ctx, "#6") // item 18 answers 404 again
	require.NoError(t, err)
	assert.Empty(t, is.State)

	c.RememberListedItem("6", id, since) // the read that took that listing goes on
	_, known := c.KnownProjectItem("6")
	assert.False(t, known, "an item is not put back from a listing taken before its last 404")
}

// TestProjectModeAnotherItemsForgetDoesNotKeepAnItemOut: a read whose live
// item answered 404 once learns it again from its fresh listing even when
// another issue's removed card answers 404 meanwhile; a move spanning the
// other read's fresh listing keeps that one from learning it, so only the
// first read can. A later listing that misses the card then does not make
// the running issue read as off the board.
func TestProjectModeAnotherItemsForgetDoesNotKeepAnItemOut(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // items 11 (#1), 12 (#2), 16 (#3), 17 (#4) known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "1", "In Progress")) // drops the kept listing
	var once atomic.Bool
	firstPages := make(chan struct{}, 16)
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items/12") && once.CompareAndSwap(false, true) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		}
		if isItemsListing(r) && r.URL.Query().Get("after") == "" {
			firstPages <- struct{}{}
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	joined := make(chan struct{}, 8)
	c.OnWaitingForListing(func() { joined <- struct{}{} })
	b.mu.Lock()
	b.listDelay = 150 * time.Millisecond
	b.mu.Unlock()
	two := make(chan error, 1)
	go func() { _, err := c.FetchIssueByIdentifier(ctx, "#2"); two <- err }()
	<-firstPages // #2's fresh listing (after its 404) is under way
	b.mu.Lock()
	var kept []*boardItem
	for _, it := range b.items {
		if it.id != 17 {
			kept = append(kept, it)
		}
	}
	b.items = kept // a person removes #4's card
	b.mu.Unlock()
	four := make(chan error, 1)
	go func() { _, err := c.FetchIssueByIdentifier(ctx, "#4"); four <- err }()
	<-joined // item 17 answered 404 and was forgotten; #4's read waits for #2's listing
	require.NoError(t, <-two)
	id, known := c.KnownProjectItem("2")
	require.True(t, known, "#2's fresh listing learns its live item")
	require.EqualValues(t, 12, id)
	<-firstPages                                             // #4's fresh listing is under way
	require.NoError(t, c.UpdateIssueState(ctx, "3", "Done")) // so it is not merged
	b.mu.Lock()
	b.listDelay = 0
	b.mu.Unlock()
	require.NoError(t, <-four)

	b.mu.Lock()
	b.hidden = map[int]bool{12: true} // the next listing misses #2's card
	b.mu.Unlock()
	_, err = c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	is, err := c.FetchIssueByIdentifier(ctx, "#2")
	require.NoError(t, err)
	assert.Equal(t, "In progress", is.State)
}

// TestProjectModeA404ReadDoesNotAnswerFromAnOlderListing: a read whose item
// answers 404 while a listing that still holds the removed card is under
// way answers from a listing started after that 404, so not from the
// removed card's old status.
func TestProjectModeA404ReadDoesNotAnswerFromAnOlderListing(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // #1's item (11) is known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing
	pages := make(chan struct{}, 16)
	b.mu.Lock()
	b.listDelay, b.listing = 150*time.Millisecond, pages
	b.mu.Unlock()
	polled := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); polled <- err }()
	<-pages
	<-pages // page 1, with #1's card, was served
	b.mu.Lock()
	b.items = b.items[1:] // a person removes #1's card now
	b.listing = nil
	b.mu.Unlock()
	is, err := c.FetchIssueByIdentifier(ctx, "#1") // item 11: 404
	require.NoError(t, err)
	require.NoError(t, <-polled)
	assert.Empty(t, is.State, "the removed card is not read from the older listing")
}

// TestProjectModeAGitHubTimeoutIsSharedNotRetried: a read that waited for
// another read's listing takes its failure when GitHub did not answer in
// time (the request's own timeout, which reads as a deadline too) rather
// than listing the board again; it lists again only when the other read's
// own request ended.
func TestProjectModeAGitHubTimeoutIsSharedNotRetried(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx) // the board and its field are known
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing

	entered, release, joined := make(chan struct{}, 8), make(chan struct{}), make(chan struct{}, 8)
	var listings atomic.Int32
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if isItemsListing(r) {
			listings.Add(1)
			entered <- struct{}{}
			<-release
			return nil, fmt.Errorf("awaiting headers (Client.Timeout exceeded): %w", context.DeadlineExceeded)
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	c.OnWaitingForListing(func() { joined <- struct{}{} })

	errs := make(chan error, 2)
	go func() { _, err := c.FetchCandidateIssues(ctx); errs <- err }()
	<-entered // the first read is listing
	go func() { _, err := c.FetchCandidateIssues(ctx); errs <- err }()
	<-joined // the second waits for it
	close(release)
	for range 2 {
		require.ErrorIs(t, <-errs, context.DeadlineExceeded)
	}
	assert.Equal(t, int32(1), listings.Load(), "one listing, shared")

	// The listing read's own request ending is another matter: the waiter,
	// whose request is live, lists for itself.
	block := make(chan struct{})
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if isItemsListing(r) && listings.Add(1) == 2 {
			entered <- struct{}{}
			<-block
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	leaderCtx, cancel := context.WithCancel(ctx)
	go func() { _, err := c.FetchCandidateIssues(leaderCtx); errs <- err }()
	<-entered
	waiter := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); waiter <- err }()
	<-joined
	cancel()
	close(block)
	require.ErrorIs(t, <-errs, context.Canceled)
	require.NoError(t, <-waiter, "the waiter listed for itself")
}

// TestProjectModeAListingThatPanicsReleasesItsWaiters: a read whose listing
// does not return (a panic) still ends the listing, so a read waiting for
// it lists for itself instead of waiting until its own request ends.
func TestProjectModeAListingThatPanicsReleasesItsWaiters(t *testing.T) {
	b, srv := newFakeBoard(t, "User")
	seedBoard(b)
	c := newBoardClient(srv, "")
	ctx := t.Context()
	_, err := c.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	require.NoError(t, c.UpdateIssueState(ctx, "2", "In Progress")) // drops the kept listing

	entered, release, joined := make(chan struct{}, 8), make(chan struct{}), make(chan struct{}, 8)
	var listings atomic.Int32
	c.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if isItemsListing(r) && listings.Add(1) == 1 {
			entered <- struct{}{}
			<-release
			panic("the listing blew up")
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	c.OnWaitingForListing(func() { joined <- struct{}{} })

	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = c.FetchCandidateIssues(ctx)
	}()
	<-entered
	waiter := make(chan error, 1)
	go func() { _, err := c.FetchCandidateIssues(ctx); waiter <- err }()
	<-joined
	close(release)
	assert.Equal(t, "the listing blew up", <-panicked)
	select {
	case err := <-waiter:
		require.NoError(t, err, "the waiter listed for itself")
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter was left waiting for a listing that never ends")
	}
}
