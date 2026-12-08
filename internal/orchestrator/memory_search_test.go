package orchestrator

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/rules"
	"github.com/vnovick/itervox/internal/tracker"
)

// embedServer is a fake OpenAI-compatible embeddings server: a text
// mentioning pnpm (or "package manager") points one way, one about a
// "default case" the opposite way, anything else in between. It counts
// requests; fail makes it answer 500, hang makes it wait for the request's
// context to end.
type embedServer struct {
	*httptest.Server
	requests atomic.Int64
	fail     atomic.Bool
	hang     atomic.Bool
}

func newEmbedServer(t *testing.T) *embedServer {
	t.Helper()
	s := &embedServer{}
	stop := make(chan struct{})
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if s.hang.Load() {
			_, _ = io.Copy(io.Discard, r.Body) // so the server notices the client hanging up
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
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
			switch l := strings.ToLower(text); {
			case strings.Contains(l, "pnpm") || strings.Contains(l, "package manager"):
				v = []float32{1, 0.1}
			case strings.Contains(l, "default case"):
				v = []float32{-1, -0.1}
			}
			out.Data = append(out.Data, item{Index: i, Embedding: v})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(stop) }) // runs first: no handler outlives the test
	return s
}

func memoryOrchestrator(t *testing.T, cfg *config.Config, issue domain.Issue, more ...domain.Issue) (*Orchestrator, *State) {
	t.Helper()
	mt := tracker.NewMemoryTracker(append([]domain.Issue{issue}, more...), cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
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

// pollThroughGoroutine runs one tracker poll the way the event loop does:
// planTrackerPoll + startTrackerPoll (the tracker-poll goroutine, which
// warms memory before it sends the result), and returns the result the
// goroutine sent. while runs on the test goroutine (the "loop") until the
// result arrives.
func pollThroughGoroutine(t *testing.T, o *Orchestrator, state *State, wait time.Duration, while func()) *trackerPollResult {
	t.Helper()
	req := o.planTrackerPoll(state, time.Now())
	require.NotNil(t, req, "a poll is due")
	o.startTrackerPoll(t.Context(), state, req)
	deadline := time.After(wait)
	for {
		select {
		case ev := <-o.events:
			if ev.Type == EventTrackerPolled {
				return ev.TrackerPoll
			}
		case <-deadline:
			t.Fatalf("the tracker poll did not report within %s", wait)
			return nil
		default:
			if while != nil {
				while()
			} else {
				time.Sleep(time.Millisecond)
			}
		}
	}
}

// TestMemoryCandidatesRecordedOnRun (measurement): startRun records, next to
// the selected MemoryIDs, the ids memory ranked for the run (pinned first,
// proposed entries never) and how ("bm25"), and the run's exit carries both
// onto the CompletedRun. A budget with room for the header and the pinned
// entry but not the next one keeps the pinned entry only, without being
// over budget, and still records the left-out candidate.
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

	// The exact cost of the header plus the pinned entry, from the real
	// block rendering: one more token than that fits the pinned entry and
	// not the next.
	var pinned memory.Entry
	for _, f := range memory.ReadAll(wf) {
		require.NoError(t, f.Err)
		for _, e := range f.Entries {
			if e.ID == "pr-size" {
				pinned = e
			}
		}
	}
	require.Equal(t, "pr-size", pinned.ID)
	pinnedOnly := memory.SelectWith([]memory.Entry{pinned}, memoryTarget("implementer", issue), 1<<20, nil)
	require.Positive(t, pinnedOnly.Tokens)
	tight := *cfg
	tight.Memory.TokenBudget = pinnedOnly.Tokens + 1
	sel, errs := resolveMemoryFor(&tight, "implementer", issue, rules.Set{}, nil)
	require.Empty(t, errs)
	assert.False(t, sel.OverBudget, "the pinned entry fits the budget")
	assert.Equal(t, 1, sel.Dropped, "the next entry does not")

	o2, state2 := memoryOrchestrator(t, &tight, issue)
	small := memoryRun(t, o2, state2, issue)
	assert.Equal(t, []string{"pr-size"}, small.MemoryIDs)
	assert.Equal(t, []string{"pr-size", "pnpm"}, small.MemoryCandidateIDs, "a candidate the budget left out is still recorded")
}

// memSwitch matches "Switch the package manager" by a word (BM25) but not
// by meaning (its embedding points away from the query's).
const memSwitch = `{"id":"switch","type":"fact","status":"active","text":"MEM-SWITCH switch statements need a default case."}`

// TestMemoryHybridWarmedOffLoopThenSelectedOnLoop: with hybrid search, the
// tracker-poll goroutine (startTrackerPoll → warmMemoryForPoll) embeds the
// candidates' queries and the entries before it sends the poll result,
// while the loop keeps selecting (startRun) from the cache at the same
// time. Once the result arrives, startRun ranks with the warmed vectors
// without a request of its own: the entry that matches by meaning ("pnpm"
// for "package manager") overtakes the one that matches only by a word,
// which BM25 alone ranks first. When the server fails, the poll's warm-up
// reaches it, the failure is counted, and startRun selects with BM25.
func TestMemoryHybridWarmedOffLoopThenSelectedOnLoop(t *testing.T) {
	wf := memoryProject(t)
	writeMemory(t, memory.ProjectPath(wf), memPnpm, memProposed, memSwitch)
	srv := newEmbedServer(t)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = wf
	cfg.Memory = memoryOn
	cfg.Agent.Profiles["implementer"] = implementerProfile
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "Switch the package manager", State: "Todo"}

	bmO, bmState := memoryOrchestrator(t, cfg, issue)
	bm := memoryRun(t, bmO, bmState, issue)
	assert.Equal(t, []string{"pr-size", "switch", "pnpm"}, bm.MemoryCandidateIDs, "BM25: the word match first")

	hcfg := *cfg
	hcfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	other := domain.Issue{ID: "id2", Identifier: "ENG-2", Title: "pnpm lockfile drift", State: "Backlog"} // not a candidate of the first poll
	o, state := memoryOrchestrator(t, &hcfg, issue, other)
	require.NotNil(t, o.MemorySemantic())

	cold := memoryRun(t, o, state, issue)
	assert.Equal(t, "bm25", cold.MemorySearch, "nothing warmed yet: BM25")
	assert.Zero(t, srv.requests.Load(), "startRun never calls the embeddings server")

	// The real poll path, with the loop selecting concurrently (-race
	// sees the warm-up's writes against startRun's cache reads).
	loopState := NewState(&hcfg)
	res := pollThroughGoroutine(t, o, state, 10*time.Second, func() {
		_ = memoryRun(t, o, &loopState, issue)
	})
	require.NoError(t, res.FetchErr)
	require.Len(t, res.Issues, 1)
	assert.Positive(t, res.MemoryWarm, "the warm-up ran on the poll goroutine")
	warmedRequests := srv.requests.Load()
	assert.Positive(t, warmedRequests)

	sem := o.MemorySemantic()
	for _, f := range memory.ReadAll(wf) {
		require.NoError(t, f.Err)
		for _, e := range f.Entries {
			if e.Status == memory.StatusActive {
				_, ok := sem.EntryVector(e)
				assert.True(t, ok, "entry %s was warmed by the poll", e.ID)
			}
		}
	}

	warm := memoryRun(t, o, state, issue)
	assert.Equal(t, "hybrid", warm.MemorySearch)
	assert.Equal(t, warmedRequests, srv.requests.Load(), "selection reads the cache only")
	assert.Equal(t, []string{"pr-size", "pnpm", "switch"}, warm.MemoryCandidateIDs,
		"the entry vectors were used: the meaning match overtakes the word match")

	// A failing server: the next poll's warm-up reaches it (a request),
	// the failure is counted, and dispatch selects with BM25.
	srv.fail.Store(true)
	o.tracker.(*tracker.MemoryTracker).SetIssueState(other.ID, "Todo")
	*state = NewState(&hcfg)
	errBefore := metrics.MemoryEmbeddingFallbackCount("error")
	before := srv.requests.Load()
	res = pollThroughGoroutine(t, o, state, 10*time.Second, nil)
	require.NoError(t, res.FetchErr)
	assert.Greater(t, srv.requests.Load(), before, "the warm-up called the failing server")
	assert.Equal(t, errBefore+1, metrics.MemoryEmbeddingFallbackCount("error"), "and the failure was counted")
	fallback := memoryRun(t, o, state, other)
	assert.Equal(t, "bm25", fallback.MemorySearch)
	assert.Equal(t, []string{"pr-size", "pnpm"}, fallback.MemoryIDs[:2])
}

// TestTrackerPollEmbeddingsWarmupDoesNotTripWatchdog: an embeddings server
// that hangs (and a timeout far past the poll budget) cannot hold the poll
// latch past the poll's own budget: the warm-up is bounded by what is left
// of it, the good result reaches the loop well inside the watchdog's
// limit, is accepted, and counts as a successful poll, so poll after poll
// never trips TrackerBreaker.
func TestTrackerPollEmbeddingsWarmupDoesNotTripWatchdog(t *testing.T) {
	srv := newEmbedServer(t)
	srv.hang.Store(true)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = memoryProject(t)
	cfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	cfg.Memory.Embeddings.TimeoutMs = 120_000 // set directly: past the config cap, past the watchdog
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm", State: "Todo"}
	o, state := memoryOrchestrator(t, cfg, issue)
	const budget = 300 * time.Millisecond
	o.trackerReadBudgetOverride = budget
	// A grace the helper's wait can outlast, so a warm-up that overran the
	// poll budget would trip the watchdog here (as the loop runs it while
	// the poll is in flight) instead of only timing out the helper.
	o.trackerReadGraceOverride = time.Second

	for i := range TrackerBreakerThreshold + 1 {
		res := pollThroughGoroutine(t, o, state, 10*time.Second, func() {
			o.reclaimStuckTrackerReads(state, time.Now())
			require.True(t, state.TrackerPoll.InFlight, "poll %d: the watchdog fired while the warm-up ran", i)
			time.Sleep(time.Millisecond)
		})
		held := res.FinishedAt.Add(res.MemoryWarm).Sub(res.Req.StartedAt)
		assert.Less(t, held, budget+time.Second, "poll %d: the latch is released within the budget", i)
		o.reclaimStuckTrackerReads(state, res.FinishedAt.Add(res.MemoryWarm))
		require.True(t, state.TrackerPoll.InFlight, "poll %d: the watchdog would have fired by the time the result was sent", i)
		require.True(t, o.acceptTrackerPoll(state, res, time.Now()), "poll %d: the good result is accepted", i)
		assert.Zero(t, state.TrackerBreaker.ConsecutiveTransportFailures)
		assert.False(t, state.TrackerBreaker.Open(time.Now()), "an embeddings outage never opens the tracker breaker")
	}
	assert.Positive(t, srv.requests.Load(), "the warm-up did reach the hanging server")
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
			o.warmMemoryForPoll(t.Context(), []domain.Issue{issue}, time.Now().Add(time.Minute))
			o.warmMemoryAtStart(t.Context())
			o.memoryWg.Wait()
			_ = memoryRun(t, o, state, issue)
			assert.Zero(t, srv.requests.Load())
		})
	}
}

// TestPollMemoryWarmupDoesNotWaitBehindStartupWarmup: while the startup
// warm-up holds the entry warm-up lock (embedding every entry against a
// slow server), a tracker poll warms its candidates' queries, skips the
// entry warm-up at once instead of waiting out its own budget for a lock
// it would not get, and hands its result to the loop promptly. A run
// selected meanwhile counts not_ready and uses BM25.
func TestPollMemoryWarmupDoesNotWaitBehindStartupWarmup(t *testing.T) {
	srv := newEmbedServer(t)
	srv.hang.Store(true)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = memoryProject(t)
	cfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	cfg.Memory.Embeddings.TimeoutMs = 120_000 // set directly: the startup request hangs until the test ends
	cfg.Agent.Profiles["implementer"] = implementerProfile
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm", State: "Todo"}
	o, state := memoryOrchestrator(t, cfg, issue)
	const budget = 10 * time.Second
	o.trackerReadBudgetOverride = budget

	startCtx, stopStart := context.WithCancel(t.Context())
	o.warmMemoryAtStart(startCtx)
	t.Cleanup(func() { stopStart(); o.memoryWg.Wait() })
	require.Eventually(t, func() bool { return srv.requests.Load() > 0 }, 5*time.Second, time.Millisecond,
		"the startup warm-up holds the lock and is embedding")
	srv.hang.Store(false) // the poll's own query request answers at once

	res := pollThroughGoroutine(t, o, state, 2*budget, nil)
	require.NoError(t, res.FetchErr)
	assert.Less(t, res.MemoryWarm, 2*time.Second,
		"the poll did not wait out its budget (%s) behind the startup warm-up", budget)
	_, ok := o.MemorySemantic().QueryVector(memoryTarget("", issue))
	assert.True(t, ok, "the poll still warmed its candidate's query")

	notReady := metrics.MemoryEmbeddingFallbackCount("not_ready")
	run := memoryRun(t, o, state, issue)
	assert.Equal(t, "bm25", run.MemorySearch, "entries not warmed yet: BM25")
	assert.Greater(t, metrics.MemoryEmbeddingFallbackCount("not_ready"), notReady, "and the fallback is counted")
}

// TestMemoryStartupWarmUpFailureWarned: an embeddings endpoint that fails
// at startup (a wrong URL or key) is a warning, once, besides the
// fallback count; a warm-up cut short by shutdown is not.
func TestMemoryStartupWarmUpFailureWarned(t *testing.T) {
	logs := captureSlog(t)
	srv := newEmbedServer(t)
	srv.fail.Store(true)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = memoryProject(t)
	cfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	o, _ := memoryOrchestrator(t, cfg, domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm", State: "Todo"})
	before := metrics.MemoryEmbeddingFallbackCount("error")

	o.warmMemoryAtStart(t.Context())
	o.memoryWg.Wait()
	const msg = `level=WARN msg="orchestrator: memory embeddings unavailable at startup`
	assert.Equal(t, 1, strings.Count(logs.String(), msg), logs.String())
	assert.Greater(t, metrics.MemoryEmbeddingFallbackCount("error"), before, "and the fallback is counted")

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	o.warmMemoryAtStart(stopped)
	o.memoryWg.Wait()
	assert.Equal(t, 1, strings.Count(logs.String(), msg), "shutdown is not a failure")
}

// TestMemoryVectorCacheWriteFailureRecorded: the orchestrator's embeddings
// store reports a vector cache file it cannot write to RecentFailures
// (persist / memory_vectors), once per run of failures.
func TestMemoryVectorCacheWriteFailureRecorded(t *testing.T) {
	srv := newEmbedServer(t)
	cfg := automationBaseCfg()
	cfg.WorkflowPath = memoryProject(t)
	cfg.Memory = hybridMemory(srv.URL + "/v1/embeddings")
	o, _ := memoryOrchestrator(t, cfg, domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "pnpm", State: "Todo"})
	require.NoError(t, os.MkdirAll(memory.VectorCachePath(cfg.WorkflowPath, memory.ScopeProject), 0o755))
	require.NoError(t, o.MemorySemantic().WarmEntries(t.Context()))
	require.NoError(t, o.MemorySemantic().WarmEntries(t.Context()))
	var got []FailureRecord
	for len(o.events) > 0 {
		if ev := <-o.events; ev.Type == EventFailureRecorded {
			got = append(got, *ev.Failure)
		}
	}
	require.Len(t, got, 1)
	assert.Equal(t, FailureKindPersist, got[0].Kind)
	assert.Equal(t, "memory_vectors", got[0].Source)
	assert.Contains(t, got[0].Message, "memory vector cache not written")
}
