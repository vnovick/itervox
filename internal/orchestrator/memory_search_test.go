package orchestrator

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/tracker"
)

// embedServer is a fake OpenAI-compatible embeddings server: a text
// mentioning pnpm (or "package manager") points one way, anything else the
// other. It counts requests; fail makes it answer 500.
type embedServer struct {
	*httptest.Server
	requests atomic.Int64
	fail     atomic.Bool
}

func newEmbedServer(t *testing.T) *embedServer {
	t.Helper()
	s := &embedServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if s.fail.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var out struct {
			Data []item `json:"data"`
		}
		for i, text := range req.Input {
			v := []float32{0.1, 1}
			if l := strings.ToLower(text); strings.Contains(l, "pnpm") || strings.Contains(l, "package manager") {
				v = []float32{1, 0.1}
			}
			out.Data = append(out.Data, item{Index: i, Embedding: v})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(s.Close)
	return s
}

func memoryOrchestrator(t *testing.T, cfg *config.Config, issue domain.Issue) (*Orchestrator, *State) {
	t.Helper()
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &promptCapturingRunner{}, &stubWorkspaceProvider{path: t.TempDir()})
	o.events = make(chan OrchestratorEvent, 64)
	state := NewState(cfg)
	return o, &state
}

func memoryRun(t *testing.T, o *Orchestrator, state *State, issue domain.Issue) *RunEntry {
	t.Helper()
	entry := &RunEntry{Issue: issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = o.startRun(t.Context(), state, entry)
	return entry
}

func hybridMemory(endpoint string) config.MemoryConfig {
	m := memoryOn
	m.Search = config.MemorySearchHybrid
	m.Embeddings = config.MemoryEmbeddingsConfig{Endpoint: endpoint, Model: "fake", TimeoutMs: 2000}
	return m
}

// TestMemoryCandidatesRecordedOnRun (measurement): startRun records, next to
// the selected MemoryIDs, the ids memory ranked for the run (pinned first,
// proposed entries never) and how ("bm25"), and the run's exit carries both
// onto the CompletedRun.
func TestMemoryCandidatesRecordedOnRun(t *testing.T) {
	wf := memoryProject(t)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = wf
	cfg.Memory = memoryOn
	cfg.Agent.Profiles["implementer"] = implementerProfile
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm build", State: "In Progress"}
	o, state := memoryOrchestrator(t, cfg, issue)
	require.Nil(t, o.MemorySemantic(), "BM25 by default: no embeddings store")

	entry := memoryRun(t, o, state, issue)
	assert.Equal(t, []string{"pr-size", "pnpm"}, entry.MemoryIDs)
	assert.Equal(t, []string{"pr-size", "pnpm"}, entry.MemoryCandidateIDs)
	assert.Equal(t, "bm25", entry.MemorySearch)

	o.recordHistory(entry, issue, time.Now(), "succeeded")
	hist := o.RunHistory()
	require.NotEmpty(t, hist)
	last := hist[len(hist)-1]
	assert.Equal(t, []string{"pr-size", "pnpm"}, last.MemoryCandidateIDs)
	assert.Equal(t, "bm25", last.MemorySearch)

	tight := *cfg
	tight.Memory.TokenBudget = memory.ApproxTokens("## Memory") + 20 // room for the pinned entry only
	o2, state2 := memoryOrchestrator(t, &tight, issue)
	small := memoryRun(t, o2, state2, issue)
	assert.Equal(t, []string{"pr-size"}, small.MemoryIDs)
	assert.Equal(t, []string{"pr-size", "pnpm"}, small.MemoryCandidateIDs, "a candidate the budget left out is still recorded")
}

// TestMemoryHybridWarmedOffLoopThenSelectedOnLoop: with hybrid search, the
// tracker-poll path (warmMemoryForPoll, off the loop) embeds the
// candidates' queries and the entries; startRun (event loop) then ranks
// with them without a request of its own. When the server fails, startRun
// still selects at once, with BM25. The prompt digest of a run whose
// selection is unchanged is the BM25 run's digest.
func TestMemoryHybridWarmedOffLoopThenSelectedOnLoop(t *testing.T) {
	wf := memoryProject(t)
	srv := newEmbedServer(t)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = wf
	cfg.Memory = memoryOn
	cfg.Agent.Profiles["implementer"] = implementerProfile
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "Switch the package manager", State: "In Progress"}

	bmO, bmState := memoryOrchestrator(t, cfg, issue)
	bm := memoryRun(t, bmO, bmState, issue)

	hcfg := *cfg
	hcfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	o, state := memoryOrchestrator(t, &hcfg, issue)
	require.NotNil(t, o.MemorySemantic())

	cold := memoryRun(t, o, state, issue)
	assert.Equal(t, "bm25", cold.MemorySearch, "nothing warmed yet: BM25")
	assert.Zero(t, srv.requests.Load(), "startRun never calls the embeddings server")

	o.warmMemoryForPoll(t.Context(), []domain.Issue{issue})
	warmedRequests := srv.requests.Load()
	assert.Positive(t, warmedRequests)
	warm := memoryRun(t, o, state, issue)
	assert.Equal(t, "hybrid", warm.MemorySearch)
	assert.Equal(t, warmedRequests, srv.requests.Load(), "selection reads the cache only")
	assert.Equal(t, []string{"pr-size", "pnpm"}, warm.MemoryIDs)
	assert.Equal(t, bm.MemoryIDs, warm.MemoryIDs)
	assert.Equal(t, bm.PromptDigest, warm.PromptDigest, "same selection, same prompt digest")
	assert.Equal(t, bm.PromptParts, warm.PromptParts)

	// A failing server: the next poll's warm-up fails (counted), dispatch
	// still selects at once.
	srv.fail.Store(true)
	other := domain.Issue{ID: "id2", Identifier: "ENG-2", Title: "pnpm lockfile drift", State: "In Progress"}
	o.warmMemoryForPoll(t.Context(), []domain.Issue{other})
	start := time.Now()
	fallback := memoryRun(t, o, state, other)
	assert.Less(t, time.Since(start), time.Second)
	assert.Equal(t, "bm25", fallback.MemorySearch)
	assert.Equal(t, []string{"pr-size", "pnpm"}, fallback.MemoryIDs)
}

// TestMemoryNoEmbeddingsWithoutHybridEndpoint: an endpoint with
// memory.search bm25, or hybrid with no endpoint, builds no embeddings
// store, and the poll path makes no request.
func TestMemoryNoEmbeddingsWithoutHybridEndpoint(t *testing.T) {
	srv := newEmbedServer(t)
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm", State: "In Progress"}
	for name, m := range map[string]config.MemoryConfig{
		"endpoint but bm25": func() config.MemoryConfig {
			m := hybridMemory(srv.URL)
			m.Search = config.MemorySearchBM25
			return m
		}(),
		"hybrid without endpoint": hybridMemory(""),
		"memory off": func() config.MemoryConfig {
			m := hybridMemory(srv.URL)
			m.Enabled = false
			return m
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			cfg := automationBaseCfg()
			cfg.WorkflowPath = memoryProject(t)
			cfg.Memory = m
			o, state := memoryOrchestrator(t, cfg, issue)
			assert.Nil(t, o.MemorySemantic())
			o.warmMemoryForPoll(t.Context(), []domain.Issue{issue})
			o.warmMemoryAtStart(t.Context())
			o.memoryWg.Wait()
			_ = memoryRun(t, o, state, issue)
			assert.Zero(t, srv.requests.Load())
		})
	}
}
