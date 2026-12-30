package tracker_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vnovick/itervox/internal/domain"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	ghclient "github.com/vnovick/itervox/internal/tracker/github"
	"github.com/vnovick/itervox/internal/tracker/linear"
	"github.com/vnovick/itervox/internal/tracker/local"
)

// #388: a create whose follow-up writes failed names them
// (tracker.FollowUpError), and LinkIssue redoes them without repeating a
// write that already landed.

// linearLinkFake serves issue reads (with configurable blockers), relation
// creates and the parent update, failing relation creates while failRel.
type linearLinkFake struct {
	mu       sync.Mutex
	blockers map[string][]string // issue id -> blocker ids it reports
	ops      []linearCreateRequest
	failRel  bool
}

func (f *linearLinkFake) named(op string) []linearCreateRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []linearCreateRequest
	for _, r := range f.ops {
		if strings.Contains(r.Query, op) {
			out = append(out, r)
		}
	}
	return out
}

func newLinearLinkFake(t *testing.T) (*linearLinkFake, *linear.Client) {
	t.Helper()
	f := &linearLinkFake{blockers: map[string][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req linearCreateRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ops = append(f.ops, req)
		var data map[string]any
		switch {
		case strings.Contains(req.Query, "ItervoxResolveCreateIssueContext"):
			data = map[string]any{"issue": map[string]any{
				"id": "uuid-src", "identifier": "ENG-1", "state": map[string]any{"name": "Todo"},
				"team": map[string]any{"id": "team-1", "states": map[string]any{"nodes": []any{map[string]any{"id": "st", "name": "Todo"}}}},
			}}
		case strings.Contains(req.Query, "ItervoxCreateIssue"):
			data = map[string]any{"issueCreate": map[string]any{"success": true, "issue": map[string]any{
				"id": "uuid-new", "identifier": "ENG-2", "title": "Step", "state": map[string]any{"name": "Todo"}}}}
		case strings.Contains(req.Query, "ItervoxSyncRelationCreate"):
			if f.failRel {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			in := req.Variables["input"].(map[string]any)
			id, blocker := in["relatedIssueId"].(string), in["issueId"].(string)
			f.blockers[id] = append(f.blockers[id], blocker)
			data = map[string]any{"issueRelationCreate": map[string]any{"success": true}}
		case strings.Contains(req.Query, "ItervoxSetParent"):
			data = map[string]any{"issueUpdate": map[string]any{"success": true}}
		case strings.Contains(req.Query, "ItervoxIssueDetail"):
			id := req.Variables["id"].(string)
			var rel []any
			for _, b := range f.blockers[id] {
				rel = append(rel, map[string]any{"type": "blocks", "issue": map[string]any{"id": b, "identifier": "X-" + b, "state": map[string]any{"name": "Todo"}}})
			}
			data = map[string]any{"issue": map[string]any{"id": id, "identifier": "ENG-" + id, "title": "T",
				"state": map[string]any{"name": "Todo"}, "inverseRelations": map[string]any{"nodes": rel},
				"comments": map[string]any{"nodes": []any{}}}}
		default:
			t.Errorf("unexpected Linear operation: %s", req.Query)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return f, linear.NewClient(linear.ClientConfig{APIKey: "test-" + "key", Endpoint: srv.URL})
}

// TestLinkIssueLinear: a failed blocks relation comes back as a
// FollowUpError naming it, with the created issue; LinkIssue creates a
// relation only when the issue's blockers do not list it yet and sets the
// parent with an issueUpdate.
func TestLinkIssueLinear(t *testing.T) {
	f, client := newLinearLinkFake(t)
	f.failRel = true
	is, err := client.CreateIssue(t.Context(), "uuid-src", tracker.NewIssue{Title: "Step", State: "Todo",
		BlockedBySource: true, BlocksID: "uuid-parent"})
	var fe *tracker.FollowUpError
	require.ErrorAs(t, err, &fe)
	require.NotNil(t, is)
	assert.Equal(t, []string{tracker.FollowUpBlockedBySource, tracker.FollowUpBlocks}, fe.Failed, "both attempted, both named")

	f.failRel = false
	in := tracker.NewIssue{BlocksID: "uuid-parent", ParentID: "uuid-p2"}
	require.NoError(t, client.LinkIssue(t.Context(), "uuid-new", "uuid-src", in,
		[]string{tracker.FollowUpBlockedBySource, tracker.FollowUpBlocks, tracker.FollowUpParent}))
	assert.Equal(t, []string{"uuid-src"}, f.blockers["uuid-new"])
	assert.Equal(t, []string{"uuid-new"}, f.blockers["uuid-parent"])
	set := f.named("ItervoxSetParent")
	require.Len(t, set, 1)
	assert.Equal(t, map[string]any{"id": "uuid-new", "parentId": "uuid-p2"}, set[0].Variables)

	rels := len(f.named("ItervoxSyncRelationCreate"))
	require.NoError(t, client.LinkIssue(t.Context(), "uuid-new", "uuid-src", in,
		[]string{tracker.FollowUpBlockedBySource, tracker.FollowUpBlocks}))
	assert.Len(t, f.named("ItervoxSyncRelationCreate"), rels, "relations already there are not made again")

	before := len(f.named("ItervoxIssueDetail"))
	require.NoError(t, client.LinkIssue(t.Context(), "uuid-new", "", tracker.NewIssue{BlocksID: "uuid-p", ParentID: "uuid-p"},
		[]string{tracker.FollowUpBlocks}))
	assert.Len(t, f.named("ItervoxIssueDetail"), before, "blocking the linked parent needs no relation")
}

// ghLinkFake serves the parent's body, its sub-issues, the child, and
// counts writes; failBody fails the parent body PATCH, failSub the link.
type ghLinkFake struct {
	mu         sync.Mutex
	parentBody string
	subs       []int
	order      []string
	failBody   bool
	failSub    bool
	listPages  int
}

func newGHLinkFake(t *testing.T) (*ghLinkFake, *ghclient.Client) {
	t.Helper()
	f := &ghLinkFake{parentBody: "Retry safely."}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		if r.Method != http.MethodGet {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9008, "number": 8, "title": body["title"], "state": "open", "body": body["body"]})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/8":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9008, "number": 8, "title": "Step", "state": "open"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "Parent", "state": "open", "body": f.parentBody})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/repo/issues/7":
			f.order = append(f.order, "blocker")
			if f.failBody {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			f.parentBody, _ = body["body"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "Parent"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/7/sub_issues":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			items := []any{}
			for i, n := range f.subs {
				if i/100 == max(page, 1)-1 {
					items = append(items, map[string]any{"number": n})
				}
			}
			f.listPages++
			_ = json.NewEncoder(w).Encode(items)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/7/sub_issues":
			f.order = append(f.order, "sub-issue")
			if f.failSub {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			assert.Equal(t, float64(9008), body["sub_issue_id"])
			f.subs = append(f.subs, 8)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, ghclient.NewClient(ghclient.ClientConfig{APIKey: "test-" + "token", ProjectSlug: "owner/repo", Endpoint: srv.URL,
		ActiveStates: []string{"todo"}, TerminalStates: []string{"done"}})
}

// TestLinkIssueGitHub: the create writes the parent's blocker line before
// the sub-issue link and attempts both, naming each that failed; LinkIssue
// adds what is missing only (the blocker line once, the sub-issue only
// when the parent does not list it).
func TestLinkIssueGitHub(t *testing.T) {
	f, client := newGHLinkFake(t)
	f.failBody, f.failSub = true, true
	in := tracker.NewIssue{Title: "Step", State: "todo", ParentID: "7", BlocksID: "7"}
	is, err := client.CreateIssue(t.Context(), "7", in)
	var fe *tracker.FollowUpError
	require.ErrorAs(t, err, &fe)
	require.NotNil(t, is)
	assert.Equal(t, []string{tracker.FollowUpBlocks, tracker.FollowUpParent}, fe.Failed)
	assert.Equal(t, []string{"blocker", "sub-issue"}, f.order, "the hold first, then the link, both attempted")

	f.failBody, f.failSub = false, false
	require.NoError(t, client.LinkIssue(t.Context(), "8", "7", in, fe.Failed))
	assert.Equal(t, "Retry safely.\n\nBlocked by #8 "+syncBlockersMarker(), f.parentBody)
	assert.Equal(t, []int{8}, f.subs)

	writes := len(f.order)
	require.NoError(t, client.LinkIssue(t.Context(), "8", "7", in, fe.Failed))
	assert.Len(t, f.order, writes, "nothing written twice")

	// The parent's sub-issues are read past the first page of 100.
	f.subs = nil
	for n := 100; n < 200; n++ {
		f.subs = append(f.subs, n)
	}
	f.subs = append(f.subs, 8)
	f.listPages, writes = 0, len(f.order)
	require.NoError(t, client.LinkIssue(t.Context(), "8", "7", in, []string{tracker.FollowUpParent}))
	assert.Equal(t, 2, f.listPages, "found on page 2")
	assert.Len(t, f.order, writes, "listed on a later page: not linked again")

	f.failSub = true
	f.subs = nil
	err = client.LinkIssue(t.Context(), "8", "7", in, []string{tracker.FollowUpParent})
	require.ErrorAs(t, err, &fe)
	assert.Equal(t, []string{tracker.FollowUpParent}, fe.Failed)
}

// TestLinkIssueLocal: a failed blocked_by write on the issue to block is a
// FollowUpError; LinkIssue adds it once the file is writable, and only once.
func TestLinkIssueLocal(t *testing.T) {
	dir := t.TempDir()
	cfg := local.Config{Dir: dir, Prefix: "ITX", ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}}
	tr := local.New(cfg)
	_, err := tr.CreateIssue(t.Context(), "", tracker.NewIssue{Title: "Parent", State: "Todo"})
	require.NoError(t, err)
	parentFile := filepath.Join(dir, "ITX-1.md")
	good, err := os.ReadFile(parentFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(parentFile, []byte("---\ntitle: [unclosed\n---\n"), 0o644)) // does not parse: refused

	in := tracker.NewIssue{Title: "Step", State: "Todo", BlocksID: "ITX-1"}
	is, err := tr.CreateIssue(t.Context(), "", in)
	var fe *tracker.FollowUpError
	require.ErrorAs(t, err, &fe)
	require.NotNil(t, is)
	assert.Equal(t, []string{tracker.FollowUpBlocks}, fe.Failed)

	require.NoError(t, os.WriteFile(parentFile, good, 0o644))
	require.NoError(t, tr.LinkIssue(t.Context(), is.ID, "", in, fe.Failed))
	require.NoError(t, tr.LinkIssue(t.Context(), is.ID, "", in, fe.Failed))
	raw, err := os.ReadFile(parentFile)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `blocked_by: ["ITX-2"]`)
}

// TestPartialCreate: only an issue that exists beside a FollowUpError is a
// partial success; any other error, or no issue, is a failed create.
func TestPartialCreate(t *testing.T) {
	is := &domain.Issue{Identifier: "ENG-2"}
	fe := &tracker.FollowUpError{Identifier: "ENG-2", Failed: []string{tracker.FollowUpStatus}, Err: errors.New("boom")}
	assert.True(t, tracker.PartialCreate(is, fe))
	assert.True(t, tracker.PartialCreate(is, fmt.Errorf("wrapped: %w", fe)))
	assert.False(t, tracker.PartialCreate(nil, fe), "no issue: nothing was created")
	assert.False(t, tracker.PartialCreate(is, errors.New("boom")))
	assert.False(t, tracker.PartialCreate(is, nil))
}
