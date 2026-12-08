package memory

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/metrics"
)

// oldOverlapScore is the pre-BM25 ranking (one point per distinct shared
// word, two more per tag naming a label or issue word), kept here only to
// show the case BM25 fixes.
func oldOverlapScore(e Entry, t Target) int {
	terms := words(strings.Join([]string{t.Title, t.Description, strings.Join(t.Labels, " "), t.Profile}, " "))
	n := 0
	for w := range words(e.Text + " " + strings.Join(e.Tags, " ")) {
		if terms[w] {
			n++
		}
	}
	for _, tag := range e.Tags {
		if terms[strings.ToLower(tag)] {
			n += 2
		}
	}
	return n
}

// TestMemoryBM25RanksRelevantAboveUnrelatedWhereOverlapTied: the old word
// overlap gave a relevant entry (it names the issue's rare term, "login")
// and an unrelated one (it names "test", a word half the memory uses) the
// same score, and the id tie-break put the unrelated one first. BM25's IDF
// ranks the relevant entry first, with no synonyms involved.
func TestMemoryBM25RanksRelevantAboveUnrelatedWhereOverlapTied(t *testing.T) {
	entries := []Entry{
		entry("z-login", "Login goes through the SSO redirect; keep the callback URL allowlisted."),
		entry("a-tests", "Run the test suite with the race detector."),
		entry("c-fixtures", "Test fixtures live under testdata."),
		entry("d-golden", "Golden test files are regenerated with make golden."),
		entry("e-ci", "The nightly test job runs under CPU saturation."),
	}
	target := Target{Title: "Fix flaky login test"}
	require.Equal(t, oldOverlapScore(entries[0], target), oldOverlapScore(entries[1], target),
		"precondition: the old overlap scoring tied the two")
	assert.Equal(t, 1, oldOverlapScore(entries[0], target))

	ranked, mode := rank(applicable(entries, ""), target, nil)
	assert.Equal(t, SearchBM25, mode)
	assert.Equal(t, "z-login", ranked[0].ID, "the rare, relevant term outranks the common one")
	assert.Greater(t, ranked[0].score, ranked[1].score)

	sel := Select(entries, target, 100_000)
	assert.Equal(t, "z-login", sel.IDs()[0])
	assert.Equal(t, SearchBM25, sel.Search)
	assert.Len(t, sel.Candidates, len(entries))
}

// TestMemoryBM25TagsAndLabelsWeighted: a tag outranks the same word in an
// entry's text even though the tag makes the entry longer, and a label
// outranks a title word; stemming joins inflections. The fixtures tie (or
// favour the other entry on length) without the weights, so each weight
// decides its own check.
func TestMemoryBM25TagsAndLabelsWeighted(t *testing.T) {
	entries := []Entry{
		entry("a-text", "Use the shared web component."),
		entry("b-tag", "Use the shared button component.", func(e *Entry) { e.Tags = []string{"web"} }),
	}
	ranked, _ := rank(entries, Target{Title: "Broken page", Labels: []string{"web"}}, nil)
	assert.Equal(t, "b-tag", ranked[0].ID, "the tag weight beats the shorter text")
	assert.Greater(t, ranked[0].score, ranked[1].score)

	byLabel := []Entry{
		entry("a-title", "checkout flow stays slow"),
		entry("b-label", "mobile flow stays slow"),
	}
	ranked, _ = rank(byLabel, Target{Title: "checkout", Labels: []string{"mobile"}}, nil)
	assert.Equal(t, "b-label", ranked[0].ID, "a label counts more than a title word")
	assert.Greater(t, ranked[0].score, ranked[1].score)

	assert.Equal(t, []string{"retry", "retry", "retry", "test", "test", "run", "install", "pass"},
		tokens("retries retried retry tests testing running install pass"))
	assert.Equal(t, []string{"status", "analysis", "bus"}, tokens("status analysis bus"), "-us/-is/short words keep their s")
	ranked, _ = rank([]Entry{entry("x", "unrelated words"), entry("y", "The webhook retried twice")}, Target{Title: "retries"}, nil)
	assert.Equal(t, "y", ranked[0].ID, "retries meets retried")
}

// TestMemoryBM25DeterministicTies: equal scores fall back to use count,
// recency and id, the same on every call. "z" sorts last by id but was
// updated more recently than "a" and "b", so it comes before them: the
// recency step decides it (dropping or inverting it moves "z").
func TestMemoryBM25DeterministicTies(t *testing.T) {
	entries := []Entry{
		entry("b", "deploy notes"),
		entry("a", "deploy notes"),
		entry("c", "deploy notes", func(e *Entry) { e.UseCount = 3 }),
		entry("z", "deploy notes", func(e *Entry) { e.Updated = e.Updated.Add(24 * time.Hour) }),
	}
	for range 20 {
		assert.Equal(t, []string{"c", "z", "a", "b"}, Select(entries, Target{Title: "deploy"}, 100_000).IDs())
	}
}

// fakeEmbeddings is an OpenAI-compatible embeddings server for tests. Each
// text becomes a bag-of-concepts vector, so synonyms with no shared word
// ("sign-in" and "SSO") land close together.
type fakeEmbeddings struct {
	srv      *httptest.Server
	requests atomic.Int64
	inputs   atomic.Int64
	mu       sync.Mutex
	status   int
	delay    time.Duration
	seen     []string
}

var fakeConcepts = [][]string{
	{"sso", "signin", "sign", "login", "auth", "password", "callback"},
	{"database", "postgres", "sql", "migration", "schema"},
	{"deploy", "release", "rollout", "staging"},
}

func fakeVector(text string) []float32 {
	v := make([]float32, len(fakeConcepts)+1)
	v[len(fakeConcepts)] = 0.05
	for w := range words(strings.ReplaceAll(text, "-", "")) {
		for i, c := range fakeConcepts {
			if slices.Contains(c, w) {
				v[i]++
			}
		}
	}
	return v
}

func newFakeEmbeddings(t *testing.T) *fakeEmbeddings {
	t.Helper()
	f := &fakeEmbeddings{status: http.StatusOK}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		f.mu.Lock()
		status, delay := f.status, f.delay
		f.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if status != http.StatusOK {
			http.Error(w, "boom", status)
			return
		}
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.inputs.Add(int64(len(req.Input)))
		f.mu.Lock()
		f.seen = append(f.seen, req.Input...)
		f.mu.Unlock()
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Data []item `json:"data"`
		}{}
		// Reverse order: the client must place vectors by index.
		for i := len(req.Input) - 1; i >= 0; i-- {
			out.Data = append(out.Data, item{Index: i, Embedding: fakeVector(req.Input[i])})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeEmbeddings) set(status int, delay time.Duration) {
	f.mu.Lock()
	f.status, f.delay = status, delay
	f.mu.Unlock()
}

func (f *fakeEmbeddings) semantic(t *testing.T, workflowPath string, timeout time.Duration) *Semantic {
	t.Helper()
	emb := NewHTTPEmbedder(config.MemoryEmbeddingsConfig{Endpoint: f.srv.URL + "/v1/embeddings", Model: "fake"})
	require.NotNil(t, emb)
	return NewSemantic(workflowPath, emb, timeout)
}

func tempWorkflow(t *testing.T) string {
	t.Helper()
	t.Setenv(UserMemoryEnv, "off")
	return filepath.Join(t.TempDir(), "WORKFLOW.md")
}

// writeProjectEntries writes entries as wf's project memory file: what
// WarmEntries reads.
func writeProjectEntries(t *testing.T, wf string, entries ...Entry) {
	t.Helper()
	path := ProjectPath(wf)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, encode(entries), 0o644))
}

// TestMemoryHybridRRFFusesEmbeddings: with a fake embeddings server, an
// entry that shares no word with the issue but means the same thing
// ("SSO callback" for a sign-in bug) is fused above an unrelated entry
// BM25 alone ties it with; the selection records mode hybrid.
func TestMemoryHybridRRFFusesEmbeddings(t *testing.T) {
	f := newFakeEmbeddings(t)
	wf := tempWorkflow(t)
	sem := f.semantic(t, wf, 2*time.Second)
	entries := []Entry{
		entry("a-migrations", "Every schema migration needs a down step."),
		entry("b-sso", "The SSO callback URL must be allowlisted in the identity provider."),
		entry("c-flaky", "Flaky jobs: rerun once before investigating."),
	}
	writeProjectEntries(t, wf, entries...)
	target := Target{Title: "Users cannot sign-in on the new domain"}

	bmOnly := Select(entries, target, 100_000)
	assert.Equal(t, SearchBM25, bmOnly.Search)
	assert.Equal(t, "a-migrations", bmOnly.IDs()[0], "BM25 alone has nothing to go on: id order")

	ctx := context.Background()
	require.NoError(t, sem.WarmEntries(ctx))
	require.NoError(t, sem.WarmQueries(ctx, []string{QueryText(target)}))
	sel := SelectWith(entries, target, 100_000, sem.Lookup())
	assert.Equal(t, SearchHybrid, sel.Search)
	assert.Equal(t, "b-sso", sel.IDs()[0], "the embedding ranking lifts the synonym match")
	assert.Equal(t, sel.IDs(), sel.Candidates)

	// The fusion itself: k = 60, 1-based ranks, both lists.
	both := Target{Title: "schema migration for the sso login"}
	require.NoError(t, sem.WarmQueries(ctx, []string{QueryText(both)}))
	ranked, mode := rank(entries, both, sem)
	assert.Equal(t, SearchHybrid, mode)
	require.Len(t, ranked, 3)
	// a-migrations: BM25 rank 1, cosine rank 1 or 2; b-sso: BM25 rank 2,
	// cosine rank 1 or 2; c-flaky: matches neither list strongly.
	for _, s := range ranked {
		assert.LessOrEqual(t, s.score, 2.0/61+1e-12, "two lists, k = 60: at most 2/61")
	}
	assert.InDelta(t, 2.0/61+2.0/62, ranked[0].score+ranked[1].score, 1e-12,
		"the two matching entries share ranks 1 and 2 of both lists")
}

// TestMemoryHybridFallsBackOnErrorAndTimeout: an embeddings server that
// errors or is slower than the timeout leaves selection on BM25, counted
// by reason; a run selected before its query was warmed counts not_ready.
func TestMemoryHybridFallsBackOnErrorAndTimeout(t *testing.T) {
	f := newFakeEmbeddings(t)
	wf := tempWorkflow(t)
	sem := f.semantic(t, wf, 100*time.Millisecond)
	entries := []Entry{entry("a", "alpha deploy"), entry("b", "beta release")}
	writeProjectEntries(t, wf, entries...)
	target := Target{Title: "deploy"}
	ctx := context.Background()

	errBefore := metrics.MemoryEmbeddingFallbackCount("error")
	f.set(http.StatusInternalServerError, 0)
	assert.Error(t, sem.WarmQueries(ctx, []string{QueryText(target)}))
	assert.Equal(t, errBefore+1, metrics.MemoryEmbeddingFallbackCount("error"))

	timeoutBefore := metrics.MemoryEmbeddingFallbackCount("timeout")
	f.set(http.StatusOK, time.Second)
	start := time.Now()
	assert.Error(t, sem.WarmEntries(ctx))
	assert.Less(t, time.Since(start), 900*time.Millisecond, "bounded by the timeout")
	assert.Equal(t, timeoutBefore+1, metrics.MemoryEmbeddingFallbackCount("timeout"))

	notReady := metrics.MemoryEmbeddingFallbackCount("not_ready")
	sel := SelectWith(entries, target, 100_000, sem.Lookup())
	assert.Equal(t, SearchBM25, sel.Search)
	assert.Equal(t, Select(entries, target, 100_000).IDs(), sel.IDs(), "the fallback is exactly BM25")
	assert.Equal(t, notReady+1, metrics.MemoryEmbeddingFallbackCount("not_ready"))

	_, err := sem.Query(ctx, target)
	assert.Error(t, err)
}

// TestMemoryInt8RoundTripAccuracy: int8 quantization with a per-vector
// scale keeps every element within half a step and cosine similarity
// within 0.001 of the float vectors'.
func TestMemoryInt8RoundTripAccuracy(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		a, b := make([]float32, 384), make([]float32, 384)
		for i := range a {
			a[i] = float32(r.NormFloat64())
			b[i] = a[i]*0.6 + float32(r.NormFloat64())*0.4
		}
		qa, qb := Quantize(a), Quantize(b)
		back := qa.Floats()
		for i := range a {
			assert.LessOrEqual(t, math.Abs(float64(back[i]-a[i])), float64(qa.Scale)/2+1e-6)
		}
		assert.InDelta(t, floatCosine(a, b), Cosine(qa, qb), 0.001)
		assert.InDelta(t, 1.0, Cosine(qa, Quantize(back)), 1e-9, "re-quantizing is stable")
	}
	assert.Zero(t, Cosine(Quantize([]float32{0, 0}), Quantize([]float32{1, 0})))
	assert.Zero(t, Cosine(Quantize([]float32{1}), Quantize([]float32{1, 0})), "size mismatch")
	assert.Equal(t, int8(127), Quantize([]float32{-0.5, 2}).Q[1])
}

func floatCosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// TestMemoryVectorCacheInvalidatedByContentHash: vectors are cached on disk
// by a hash of the entry's text and tags. A new process loads them with no
// request; an edited entry is embedded again and its old vector leaves the
// file; another model never reuses them.
func TestMemoryVectorCacheInvalidatedByContentHash(t *testing.T) {
	f := newFakeEmbeddings(t)
	wf := tempWorkflow(t)
	entries := []Entry{entry("a", "deploy on fridays is frozen"), entry("b", "postgres runs in docker")}
	writeProjectEntries(t, wf, entries...)
	ctx := context.Background()

	require.NoError(t, f.semantic(t, wf, time.Second).WarmEntries(ctx))
	assert.Equal(t, int64(2), f.inputs.Load())
	path := VectorCachePath(wf, ScopeProject)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "deploy", "the cache holds hashes and vectors, never the text")
	assert.NotContains(t, string(raw), f.srv.URL, "nor the endpoint")

	fresh := f.semantic(t, wf, time.Second)
	require.NoError(t, fresh.WarmEntries(ctx))
	assert.Equal(t, int64(2), f.inputs.Load(), "a new process reuses the cached vectors")
	_, ok := fresh.EntryVector(entries[0])
	assert.True(t, ok)

	edited := slices.Clone(entries)
	edited[0].Text = "deploys on fridays need a second approver"
	writeProjectEntries(t, wf, edited...)
	require.NoError(t, fresh.WarmEntries(ctx))
	assert.Equal(t, int64(3), f.inputs.Load(), "only the edited entry is embedded again")
	cached, err := readVectorCache(path, fresh.embedder.Name())
	require.NoError(t, err)
	assert.Len(t, cached, 2, "the old vector was pruned")
	assert.Contains(t, cached, contentKey(fresh.embedder.Name(), entryEmbedText(edited[0])))
	assert.NotContains(t, cached, contentKey(fresh.embedder.Name(), entryEmbedText(entries[0])))
	_, ok = fresh.EntryVector(entries[0])
	assert.False(t, ok, "the old vector is evicted from memory too, not only from the file")
	_, ok = fresh.EntryVector(edited[0])
	assert.True(t, ok)

	other := NewSemantic(wf, NewHTTPEmbedder(config.MemoryEmbeddingsConfig{Endpoint: f.srv.URL + "/v1/embeddings", Model: "other"}), time.Second)
	require.NoError(t, other.WarmEntries(ctx))
	assert.Equal(t, int64(5), f.inputs.Load(), "another model embeds everything again")
}

// TestMemoryNoNetworkWhenEndpointUnset: without memory.embeddings.endpoint
// there is no embedder, no Semantic and no lookup, so selection never makes
// a request (and counts no fallback).
func TestMemoryNoNetworkWhenEndpointUnset(t *testing.T) {
	emb := NewHTTPEmbedder(config.MemoryEmbeddingsConfig{Model: "m"})
	assert.Nil(t, emb)
	var e Embedder
	if emb != nil {
		e = emb
	}
	sem := NewSemantic("WORKFLOW.md", e, time.Second)
	assert.Nil(t, sem)
	assert.Nil(t, sem.Lookup(), "a nil Semantic is a nil lookup, not a typed nil")
	require.NoError(t, sem.WarmEntries(context.Background()))
	require.NoError(t, sem.WarmQueries(context.Background(), []string{"x"}))
	before := metrics.MemoryEmbeddingFallbackCount("not_ready")
	sel := SelectWith([]Entry{entry("a", "deploy")}, Target{Title: "deploy"}, 1000, sem.Lookup())
	assert.Equal(t, SearchBM25, sel.Search)
	assert.Equal(t, before, metrics.MemoryEmbeddingFallbackCount("not_ready"))
}

// TestMemorySearchEntries: the agent search returns only active entries in
// scope for the profile that match, best first, capped at 20, pinned with
// no priority.
func TestMemorySearchEntries(t *testing.T) {
	var entries []Entry
	for i := range 30 {
		entries = append(entries, entry("deploy-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "deploy step"))
	}
	entries = append(entries,
		entry("pinned-other", "unrelated pinned thing", pin),
		entry("proposed", "deploy proposed", func(e *Entry) { e.Status = StatusProposed }),
		entry("reviewer", "deploy reviewer only", func(e *Entry) { e.Profiles = []string{"reviewer"} }),
		entry("best", "deploy deploy rollback deploy", func(e *Entry) { e.Tags = []string{"deploy"} }),
	)
	hits, mode := SearchEntries(entries, "how do we deploy", "implementer", 100, nil)
	assert.Equal(t, SearchBM25, mode)
	require.Len(t, hits, MaxSearchLimit)
	assert.Equal(t, "best", hits[0].ID)
	for _, h := range hits {
		assert.NotContains(t, []string{"pinned-other", "proposed", "reviewer"}, h.ID)
		assert.Positive(t, h.Score)
	}
	// The filters on their own, where the left-out entries would rank first
	// if they got through: a proposed entry and another profile's entry
	// that match better than the ones that may be returned, and a pinned
	// entry that matches nothing. A pinned entry that matches weakly ranks
	// by its score, below the better unpinned match: no priority.
	small := []Entry{
		entry("ok", "deploy rollout step"),
		entry("proposed", "deploy rollout deploy rollout", func(e *Entry) { e.Status = StatusProposed }),
		entry("reviewer", "deploy rollout deploy rollout", func(e *Entry) { e.Profiles = []string{"reviewer"} }),
		entry("pinned-other", "unrelated pinned thing", pin),
		entry("pinned-weak", "deploy pinned thing", pin),
	}
	filtered, _ := SearchEntries(small, "deploy rollout", "implementer", MaxSearchLimit, nil)
	ids := make([]string, 0, len(filtered))
	for _, h := range filtered {
		ids = append(ids, h.ID)
	}
	assert.Equal(t, []string{"ok", "pinned-weak"}, ids,
		"only active entries in scope for the profile that match; pinned gets no priority")

	rev, _ := SearchEntries(entries, "deploy reviewer", "reviewer", 3, nil)
	require.Len(t, rev, 3)
	assert.Equal(t, "reviewer", rev[0].ID, "a profile-scoped entry reaches its profile")
	none, _ := SearchEntries(entries, "zzz", "", 5, nil)
	assert.Empty(t, none)
}

// mapLookup is a VectorLookup over fixed vectors: the query's by title,
// the entries' by id.
type mapLookup struct {
	query   map[string][]float32
	entries map[string][]float32
}

func (m mapLookup) QueryVector(t Target) (Vector, bool) {
	v, ok := m.query[t.Title]
	return Quantize(v), ok
}

func (m mapLookup) EntryVector(e Entry) (Vector, bool) {
	v, ok := m.entries[e.ID]
	return Quantize(v), ok
}

// TestMemorySearchEntriesHybrid: with a vector lookup the search fuses
// BM25 with cosine similarity and says "hybrid". An entry matches when it
// shares a term with the query or its vector points the query's way: one
// similar in meaning only is returned below the one matching both ways,
// and one matching neither way (orthogonal, opposite) is left out.
func TestMemorySearchEntriesHybrid(t *testing.T) {
	entries := []Entry{
		entry("words", "deploy freeze on fridays"),
		entry("meaning", "ship releases from main only"),
		entry("orthogonal", "postgres in docker"),
		entry("opposite", "unrelated note"),
		entry("pinned-meaning", "cut a release branch", pin),
	}
	vec := mapLookup{
		query: map[string][]float32{"deploy": {1, 0}},
		entries: map[string][]float32{
			"words": {1, 0.1}, "meaning": {0.9, 0.2}, "orthogonal": {0, 1}, "opposite": {-1, 0},
			"pinned-meaning": {0.5, 0.5},
		},
	}
	hits, mode := SearchEntries(entries, "deploy", "", 10, vec)
	assert.Equal(t, SearchHybrid, mode)
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.ID)
		assert.Positive(t, h.Score)
	}
	assert.Equal(t, []string{"words", "meaning", "pinned-meaning"}, ids,
		"both ways first, then by similarity (pinned gets no priority); no match either way is left out")
}

// TestMemoryStemInflectionsMeet: every inflection of a word stems the same,
// including words whose own stem ends in -ing or -ed, and a word that only
// ends in -ing is not cut.
func TestMemoryStemInflectionsMeet(t *testing.T) {
	groups := [][]string{
		{"string", "strings"},
		{"spring", "springs"},
		{"embed", "embeds", "embedding", "embedded"},
		{"test", "tests", "testing", "tested"},
		{"retry", "retries", "retried"},
		{"run", "runs", "running"},
		{"deploy", "deploys", "deploying", "deployed"},
		{"need", "needs", "needed"},
		{"fix", "fixing", "fixed"},
	}
	for _, g := range groups {
		want := stem(g[0])
		for _, w := range g[1:] {
			assert.Equal(t, want, stem(w), "%q and %q", g[0], w)
		}
	}
	assert.Equal(t, "string", stem("string"), "a word that merely ends in -ing is kept")
	assert.Equal(t, "thing", stem("things"))
}
