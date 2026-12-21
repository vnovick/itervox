package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// memorySearchFixture is a daemon API (bootstrap token "admin-token") whose
// Memory client is the real adapter over a project memory file, plus an
// action-grant store.
type memorySearchFixture struct {
	srv     *server.Server
	grants  *agentactions.Store
	memPath string // the project memory file
}

func newMemorySearchFixture(t *testing.T, entries []map[string]any) *memorySearchFixture {
	t.Helper()
	return newMemorySearchFixtureWith(t, entries, nil)
}

// newMemorySearchFixtureWith is newMemorySearchFixture with the adapter's
// embeddings store built by semantic from the workflow path (nil: BM25).
func newMemorySearchFixtureWith(t *testing.T, entries []map[string]any, semantic func(wf string) *memory.Semantic) *memorySearchFixture {
	t.Helper()
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\n---\n"), 0o644))
	t.Setenv(memory.UserMemoryEnv, "off")
	raw, err := json.Marshal(map[string]any{"memories": entries})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "memory.json"), raw, 0o644))
	cfg := &config.Config{WorkflowPath: wf, Memory: config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000}}
	grants := agentactions.NewStore()
	adapter := &memoryAdapter{cfg: cfg}
	if semantic != nil {
		adapter.semantic = semantic(wf)
	}
	srv := server.New(server.Config{
		Snapshot:         func() server.StateSnapshot { return server.StateSnapshot{} },
		RefreshChan:      make(chan struct{}, 1),
		Memory:           adapter,
		ActionTokenStore: grants,
		APIToken:         "admin-token",
		AllowedHosts:     []string{"example.com"},
	})
	return &memorySearchFixture{srv: srv, grants: grants, memPath: filepath.Join(dir, ".itervox", "memory.json")}
}

func (f *memorySearchFixture) search(t *testing.T, identifier, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, json.NewEncoder(&buf).Encode(body))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-actions/"+identifier+"/memory-search", &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func memEntry(id, text string, extra map[string]any) map[string]any {
	e := map[string]any{"id": id, "type": "fact", "text": text, "scope": "project", "status": "active",
		"created": "2026-01-01T00:00:00Z", "updated": "2026-01-01T00:00:00Z"}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

// TestMemorySearchRouteScopeRedactionFiltering: POST
// /api/v1/agent-actions/{identifier}/memory-search answers only a run's
// action grant that allows memory_search for that issue (not the daemon's
// admin token, not a grant without the action, not another issue); it
// returns active entries in scope for the grant's profile, best first,
// capped by limit, with secrets redacted, and validates query and limit.
func TestMemorySearchRouteScopeRedactionFiltering(t *testing.T) {
	f := newMemorySearchFixture(t, []map[string]any{
		memEntry("deploy-freeze", "Deploys are frozen on Fridays.", map[string]any{"tags": []string{"deploy"}}),
		memEntry("deploy-token", "The deploy webhook was once called with ghp_0123456789abcdefghijklmnopqrstuvwxyzAB in the URL.", nil),
		memEntry("deploy-proposed", "Deploy with the blue/green script.", map[string]any{"status": "proposed"}),
		memEntry("deploy-reviewer", "Reviewers check the deploy checklist.", map[string]any{"profiles": []string{"reviewer"}}),
		memEntry("unrelated", "Postgres runs in docker locally.", nil),
	})
	grant, err := f.grants.IssueWithScope("ENG-1", "run-1", []string{config.AgentActionMemorySearch}, agentactions.Scope{Profile: "implementer"}, time.Hour)
	require.NoError(t, err)
	noAction, err := f.grants.IssueWithScope("ENG-1", "run-1", []string{config.AgentActionComment}, agentactions.Scope{Profile: "implementer"}, time.Hour)
	require.NoError(t, err)
	reviewer, err := f.grants.IssueWithScope("ENG-2", "run-2", []string{config.AgentActionMemorySearch}, agentactions.Scope{Profile: "reviewer"}, time.Hour)
	require.NoError(t, err)
	before, err := os.ReadFile(f.memPath)
	require.NoError(t, err)

	// Scope: only the grant, for its own issue and action.
	assert.Equal(t, http.StatusUnauthorized, f.search(t, "ENG-1", "", map[string]any{"query": "deploy"}).Code)
	assert.Equal(t, http.StatusUnauthorized, f.search(t, "ENG-1", "admin-token", map[string]any{"query": "deploy"}).Code,
		"the daemon's bearer token is not an action grant")
	assert.Equal(t, http.StatusForbidden, f.search(t, "ENG-1", noAction, map[string]any{"query": "deploy"}).Code)
	assert.Equal(t, http.StatusForbidden, f.search(t, "ENG-9", grant, map[string]any{"query": "deploy"}).Code)

	// Validation.
	assert.Equal(t, http.StatusBadRequest, f.search(t, "ENG-1", grant, map[string]any{"query": "  "}).Code)
	assert.Equal(t, http.StatusBadRequest, f.search(t, "ENG-1", grant, map[string]any{"query": strings.Repeat("x", 2001)}).Code)
	assert.Equal(t, http.StatusBadRequest, f.search(t, "ENG-1", grant, map[string]any{"query": "deploy", "limit": 21}).Code)

	rec := f.search(t, "ENG-1", grant, map[string]any{"query": "how do we deploy", "limit": 20})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out server.MemorySearchView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Equal(t, "bm25", out.Search)
	ids := make([]string, len(out.Results))
	for i, r := range out.Results {
		ids[i] = r.ID
		assert.Positive(t, r.Score)
	}
	assert.Equal(t, []string{"deploy-freeze", "deploy-token"}, ids, "active, implementer-scoped, matching; tag first")
	assert.Equal(t, []string{"deploy"}, out.Results[0].Tags)
	assert.NotContains(t, rec.Body.String(), "ghp_0123456789", "text is redacted")
	assert.Equal(t, memory.TypeFact, out.Results[1].Type)

	rec = f.search(t, "ENG-1", grant, map[string]any{"query": "deploy", "limit": 1})
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Len(t, out.Results, 1)

	rec = f.search(t, "ENG-2", reviewer, map[string]any{"query": "deploy checklist"})
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.NotEmpty(t, out.Results)
	assert.Equal(t, "deploy-reviewer", out.Results[0].ID, "the grant's profile scopes the entries")

	rec = f.search(t, "ENG-1", grant, map[string]any{"query": "kubernetes"})
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"search":"bm25","results":[]}`, rec.Body.String())

	// Read-only: none of the searches above recorded usage (useCount /
	// lastUsed): the memory file is byte for byte what it was.
	after, err := os.ReadFile(f.memPath)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "a memory search never records usage")
}

// fakeEmbedder is an in-process memory.Embedder: a text about deploys or
// releases points one way, anything else the other way.
type fakeEmbedder struct{}

func (fakeEmbedder) Name() string { return "fake" }

func (fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		l := strings.ToLower(text)
		if strings.Contains(l, "deploy") || strings.Contains(l, "release") || strings.Contains(l, "ship") {
			out[i] = []float32{1, 0}
		} else {
			out[i] = []float32{0, 1}
		}
	}
	return out, nil
}

// TestMemorySearchHybridEmbedsTheQuery: with an embeddings store the
// search embeds the query on the request goroutine and fuses BM25 with
// the entry vectors: it reports "hybrid", and an entry that shares no
// word with the query but means the same ("ship a release") is found,
// ranked below the entry that also matches the words.
func TestMemorySearchHybridEmbedsTheQuery(t *testing.T) {
	var sem *memory.Semantic
	f := newMemorySearchFixtureWith(t, []map[string]any{
		memEntry("deploy-freeze", "Deploys are frozen on Fridays.", nil),
		memEntry("ship", "Ship a release only from main.", nil),
		memEntry("unrelated", "Postgres runs in docker locally.", nil),
	}, func(wf string) *memory.Semantic {
		sem = memory.NewSemantic(wf, fakeEmbedder{}, time.Second)
		return sem
	})
	require.NoError(t, sem.WarmEntries(t.Context()))
	grant, err := f.grants.IssueWithScope("ENG-1", "run-1", []string{config.AgentActionMemorySearch}, agentactions.Scope{Profile: "implementer"}, time.Hour)
	require.NoError(t, err)

	rec := f.search(t, "ENG-1", grant, map[string]any{"query": "deploy friday"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out server.MemorySearchView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Equal(t, "hybrid", out.Search)
	ids := make([]string, len(out.Results))
	for i, r := range out.Results {
		ids[i] = r.ID
	}
	assert.Equal(t, []string{"deploy-freeze", "ship"}, ids,
		"the word match first, then the entry similar in meaning; the unrelated one not at all")
}

// TestMemorySearchActionArgs: `itervox action memory-search` needs --query
// and keeps --limit within 1..20.
func TestMemorySearchActionArgs(t *testing.T) {
	var stderr bytes.Buffer
	q, n, err := memorySearchActionArgs([]string{"--query", "deploy", "--limit", "3"}, &stderr)
	require.NoError(t, err)
	assert.Equal(t, "deploy", q)
	assert.Equal(t, 3, n)
	_, n, err = memorySearchActionArgs([]string{"--query", "x"}, &stderr)
	require.NoError(t, err)
	assert.Equal(t, memory.DefaultSearchLimit, n, "the server's default")
	_, _, err = memorySearchActionArgs(nil, &stderr)
	assert.Error(t, err)
	_, _, err = memorySearchActionArgs([]string{"--query", "x", "--limit", strconv.Itoa(memory.MaxSearchLimit + 1)}, &stderr)
	assert.Error(t, err)
	_, n, err = memorySearchActionArgs([]string{"--query", "x", "--limit", strconv.Itoa(memory.MaxSearchLimit)}, &stderr)
	require.NoError(t, err)
	assert.Equal(t, memory.MaxSearchLimit, n)
	_, _, err = memorySearchActionArgs([]string{"--query", strings.Repeat("q", memory.MaxSearchQueryBytes+1)}, &stderr)
	assert.ErrorContains(t, err, "--query must be at most", "refused before the request, like the server")
	// An unquoted query is refused, as search-work refuses it: Go's flag
	// parsing stops at "export", so the search would otherwise run for
	// "csv" alone and ignore --limit.
	_, _, err = memorySearchActionArgs([]string{"--query", "csv", "export", "--limit", "3"}, &stderr)
	assert.ErrorContains(t, err, `unexpected argument "export"`)
	q, _, err = memorySearchActionArgs([]string{"--query", "  csv export  "}, &stderr)
	require.NoError(t, err)
	assert.Equal(t, "csv export", q, "the query is trimmed, as search-work's is")
}

// TestMemorySearchReportsUnreadableMemoryFile: a memory file that does not
// parse is not silently treated as "no memory": the search answers from
// the other file with partial: true and the unreadable scope, and records
// the failure (RecentFailures).
func TestMemorySearchReportsUnreadableMemoryFile(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\n---\n"), 0o644))
	private := filepath.Join(dir, "home", "memory.json")
	t.Setenv(memory.UserMemoryEnv, private)
	require.NoError(t, os.MkdirAll(filepath.Dir(private), 0o755))
	require.NoError(t, os.WriteFile(private, []byte(`{"memories": [`), 0o600))
	raw, err := json.Marshal(map[string]any{"memories": []map[string]any{memEntry("deploy-freeze", "Deploys are frozen on Fridays.", nil)}})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "memory.json"), raw, 0o644))

	var recorded []orchestrator.FailureRecord
	a := &memoryAdapter{cfg: &config.Config{WorkflowPath: wf}, failures: func(r orchestrator.FailureRecord) bool {
		recorded = append(recorded, r)
		return true
	}}
	out := a.SearchMemory(t.Context(), "deploy", "implementer", 5)
	require.Len(t, out.Results, 1)
	assert.Equal(t, "deploy-freeze", out.Results[0].ID)
	assert.True(t, out.Partial)
	assert.Equal(t, []memory.Scope{memory.ScopePrivate}, out.Unreadable)
	require.Len(t, recorded, 1)
	assert.Equal(t, "memory", recorded[0].Source)
	assert.Contains(t, recorded[0].Message, "private")
}

// TestMemorySearchActionOutlastsEmbeddingsTimeout pins that the
// memory-search client budget outlasts the longest embeddings wait the
// server may take before its BM25 fallback, so the fallback answer reaches
// the agent instead of a client timeout. Other actions keep the default.
func TestMemorySearchActionOutlastsEmbeddingsTimeout(t *testing.T) {
	maxEmbed := time.Duration(config.MaxMemoryEmbeddingsTimeoutMs) * time.Millisecond
	assert.GreaterOrEqual(t, agentActionTimeout("memory-search"), maxEmbed+5*time.Second,
		"the client must wait past the server's embeddings timeout plus the BM25 fallback")
	assert.Equal(t, defaultAgentActionTimeout, agentActionTimeout("comment"))

	// invokeAgentActionResponse honours the budget it is given.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(slow.Close)
	_, err := invokeAgentActionResponse(slow.URL, "tok", map[string]any{}, 50*time.Millisecond)
	require.Error(t, err)
	out, err := invokeAgentActionResponse(slow.URL, "tok", map[string]any{}, 5*time.Second)
	require.NoError(t, err)
	assert.JSONEq(t, `{"results":[]}`, string(out))
}
