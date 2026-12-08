package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/metrics"
)

// gateEmbedder is an in-process Embedder: each call announces itself on
// entered (when set) and waits for release (when set) before answering
// with a vector derived from the text.
type gateEmbedder struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int64
	inputs  atomic.Int64 // texts embedded, over every call
	name    string
	fail    atomic.Bool // answer every call with errEmbed (an endpoint down)
}

func (g *gateEmbedder) Name() string { return "gate" + g.name }

func (g *gateEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	g.calls.Add(1)
	if g.fail.Load() {
		return nil, errEmbed
	}
	g.inputs.Add(int64(len(texts)))
	if g.entered != nil {
		select {
		case g.entered <- struct{}{}:
		default:
		}
	}
	if g.release != nil {
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = fakeVector(t)
	}
	return out, nil
}

func cachedKeys(t *testing.T, wf string, sem *Semantic) map[string]bool {
	t.Helper()
	cached, err := readVectorCache(VectorCachePath(wf, ScopeProject), sem.embedder.Name())
	require.NoError(t, err)
	out := map[string]bool{}
	for k := range cached {
		out[k] = true
	}
	return out
}

func keyOf(sem *Semantic, e Entry) string { return contentKey(sem.embedder.Name(), entryEmbedText(e)) }

// TestMemoryVectorCacheKeptWhenMemoryFileUnparseable: a memory file that
// fails to parse (a hand edit in progress) contributes nothing to the
// warm-up, and its scope's vector cache file and in-memory vectors are
// kept as they were; once it parses again nothing is embedded again.
func TestMemoryVectorCacheKeptWhenMemoryFileUnparseable(t *testing.T) {
	wf := tempWorkflow(t)
	emb := &gateEmbedder{}
	sem := NewSemantic(wf, emb, time.Second)
	entries := []Entry{entry("a", "deploy on fridays is frozen"), entry("b", "postgres runs in docker")}
	writeProjectEntries(t, wf, entries...)
	ctx := context.Background()
	require.NoError(t, sem.WarmEntries(ctx))
	require.Len(t, cachedKeys(t, wf, sem), 2)

	require.NoError(t, os.WriteFile(ProjectPath(wf), []byte(`{"memories": [`), 0o644))
	require.NoError(t, sem.WarmEntries(ctx))
	assert.Len(t, cachedKeys(t, wf, sem), 2, "a parse failure never empties the cache file")
	_, ok := sem.EntryVector(entries[0])
	assert.True(t, ok, "nor evicts the in-memory vectors")

	writeProjectEntries(t, wf, entries...)
	calls := emb.calls.Load()
	require.NoError(t, NewSemantic(wf, emb, time.Second).WarmEntries(ctx))
	assert.Equal(t, calls, emb.calls.Load(), "a fresh process still finds every vector on disk")
}

// TestMemoryVectorCacheWriteFailureReportedOnce: a vector cache file that
// cannot be written (a directory in its place) is reported once per run
// of failures, not every warm-up; the vectors stay in memory; a write that
// succeeds ends the run, so the next failure is reported again.
func TestMemoryVectorCacheWriteFailureReportedOnce(t *testing.T) {
	wf := tempWorkflow(t)
	emb := &gateEmbedder{}
	sem := NewSemantic(wf, emb, time.Second)
	var reported []error
	sem.OnCacheWriteFailure(func(err error) { reported = append(reported, err) })
	e := entry("a", "deploy on fridays is frozen")
	writeProjectEntries(t, wf, e)
	cache := VectorCachePath(wf, ScopeProject)
	require.NoError(t, os.MkdirAll(cache, 0o755)) // the write's rename fails
	ctx := context.Background()

	require.NoError(t, sem.WarmEntries(ctx))
	require.NoError(t, sem.WarmEntries(ctx))
	require.Len(t, reported, 1, "reported once, not on every warm-up")
	_, ok := sem.EntryVector(e)
	assert.True(t, ok, "the vector is kept in memory")

	require.NoError(t, os.Remove(cache))
	require.NoError(t, sem.WarmEntries(ctx))
	assert.Len(t, cachedKeys(t, wf, sem), 1, "written once it can be")
	require.NoError(t, os.Remove(cache))
	require.NoError(t, os.MkdirAll(cache, 0o755))
	require.NoError(t, sem.WarmEntries(ctx))
	assert.Len(t, reported, 2, "a new run of failures is reported again")
}

// TestMemoryConcurrentWarmUpsNeverWriteAnOlderList: warm-ups are
// serialized and read the memory file once they hold the lock, so a slow
// warm-up (the startup one) that finishes while a newer one waits never
// writes the cache from its older entry list: the file ends with the
// vectors of the entries the memory file holds last, and no entry is
// embedded twice.
func TestMemoryConcurrentWarmUpsNeverWriteAnOlderList(t *testing.T) {
	wf := tempWorkflow(t)
	emb := &gateEmbedder{entered: make(chan struct{}, 1), release: make(chan struct{})}
	sem := NewSemantic(wf, emb, 10*time.Second)
	e1, e2 := entry("e1", "deploy on fridays is frozen"), entry("e2", "postgres runs in docker")
	writeProjectEntries(t, wf, e1)
	ctx := context.Background()

	slow := make(chan error, 1)
	go func() { slow <- sem.WarmEntries(ctx) }()
	<-emb.entered // the slow warm-up read {e1} and is embedding it

	// The second warm-up starts while the first holds the lock, and the
	// memory file changes only after it started: it must read the file
	// once it holds the lock, not when it was called.
	fast := make(chan error, 1)
	go func() { fast <- sem.WarmEntries(ctx) }()
	select {
	case <-fast:
		t.Fatal("a second warm-up ran while the first held the lock")
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case <-emb.entered:
		t.Fatal("a second warm-up reached the embedder while the first held the lock")
	default:
	}
	writeProjectEntries(t, wf, e1, e2) // an operator adds e2 while it waits
	close(emb.release)
	require.NoError(t, <-slow)
	require.NoError(t, <-fast)

	assert.Equal(t, map[string]bool{keyOf(sem, e1): true, keyOf(sem, e2): true}, cachedKeys(t, wf, sem),
		"the waiting warm-up read the file once it held the lock, so e2 is cached")
	_, ok := sem.EntryVector(e2)
	assert.True(t, ok, "e2 has a vector")
	assert.Equal(t, int64(2), emb.inputs.Load(), "e1 once, then e2 once: no entry is embedded twice")

	// A waiting warm-up gives up with its context instead of queueing past
	// it, and never reaches the embedder.
	blocked := &gateEmbedder{name: "-other", entered: make(chan struct{}, 1), release: make(chan struct{})}
	s2 := NewSemantic(wf, blocked, 10*time.Second)
	first := make(chan error, 1)
	go func() { first <- s2.WarmEntries(ctx) }()
	<-blocked.entered
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, s2.WarmEntries(short), context.DeadlineExceeded)
	assert.Equal(t, int64(1), blocked.calls.Load(), "the waiting warm-up never called the embedder")
	// TryWarmEntries does not wait at all.
	assert.ErrorIs(t, s2.TryWarmEntries(ctx), ErrWarmBusy)
	assert.Equal(t, int64(1), blocked.calls.Load())
	close(blocked.release)
	require.NoError(t, <-first)
	require.NoError(t, s2.TryWarmEntries(ctx), "the lock is free again")
}

// TestMemorySemanticConcurrentUse drives one Semantic the way the daemon
// does, all at once: warm-ups (startup and poll), query warm-ups, the HTTP
// search's Query and run selection's cache lookups, while the memory file
// changes. Under -race it pins the type's concurrency contract.
func TestMemorySemanticConcurrentUse(t *testing.T) {
	wf := tempWorkflow(t)
	sem := NewSemantic(wf, &gateEmbedder{}, time.Second)
	entries := []Entry{entry("a", "deploy on fridays is frozen"), entry("b", "postgres runs in docker")}
	writeProjectEntries(t, wf, entries...)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 10 {
				_ = sem.WarmEntries(ctx)
				_ = sem.WarmQueries(ctx, []string{"deploy " + strings.Repeat("x", i+j)})
			}
		})
		wg.Go(func() {
			for range 20 {
				target := Target{Title: "deploy friday"}
				_, _ = sem.Query(ctx, target)
				_ = SelectWith(entries, target, 100_000, sem.Lookup())
				_, _ = sem.EntryVector(entries[1])
			}
		})
	}
	wg.Go(func() {
		for j := range 10 {
			writeProjectEntries(t, wf, entries[0], entry("c", "note "+strings.Repeat("y", j)))
		}
		writeProjectEntries(t, wf, entries...)
	})
	wg.Wait()
	require.NoError(t, sem.WarmEntries(ctx))
	assert.Equal(t, map[string]bool{keyOf(sem, entries[0]): true, keyOf(sem, entries[1]): true}, cachedKeys(t, wf, sem),
		"after the dust settles the cache holds exactly the current entries")
	sel := SelectWith(entries, Target{Title: "deploy friday"}, 100_000, sem.Lookup())
	assert.Equal(t, SearchHybrid, sel.Search)
}

// TestMemoryHybridNeedsEntryVectors: a cached query vector with no entry
// vector (the entry warm-up failed or has not run) ranks exactly like
// BM25, so the selection says bm25 and counts a not_ready fallback rather
// than claiming hybrid.
func TestMemoryHybridNeedsEntryVectors(t *testing.T) {
	wf := tempWorkflow(t)
	sem := NewSemantic(wf, &gateEmbedder{}, time.Second)
	entries := []Entry{entry("a", "alpha deploy"), entry("b", "beta release")}
	target := Target{Title: "deploy"}
	require.NoError(t, sem.WarmQueries(context.Background(), []string{QueryText(target)}))
	_, ok := sem.QueryVector(target)
	require.True(t, ok)

	before := metrics.MemoryEmbeddingFallbackCount("not_ready")
	sel := SelectWith(entries, target, 100_000, sem.Lookup())
	assert.Equal(t, SearchBM25, sel.Search)
	assert.Equal(t, Select(entries, target, 100_000).IDs(), sel.IDs())
	assert.Equal(t, before+1, metrics.MemoryEmbeddingFallbackCount("not_ready"))

	writeProjectEntries(t, wf, entries...)
	require.NoError(t, sem.WarmEntries(context.Background()))
	assert.Equal(t, SearchHybrid, SelectWith(entries, target, 100_000, sem.Lookup()).Search)
}

// TestMemoryOverBudgetOnlyForPinned: OverBudget means the pinned entries
// alone exceed the budget. A budget too small even for the block header
// with nothing pinned selects nothing and is not over budget; the same
// budget with a pinned entry is.
func TestMemoryOverBudgetOnlyForPinned(t *testing.T) {
	target := Target{Title: "deploy"}
	unpinned := Select([]Entry{entry("a", "deploy notes")}, target, 10)
	assert.False(t, unpinned.OverBudget)
	assert.Empty(t, unpinned.Entries)
	assert.Equal(t, 1, unpinned.Dropped)

	pinned := Select([]Entry{entry("p", "keep PRs small", pin), entry("a", "deploy notes")}, target, 10)
	assert.True(t, pinned.OverBudget)
	assert.Equal(t, []string{"p"}, pinned.IDs())
}

// TestMemoryDuplicateIDProjectCopyWins: with the same id in both files,
// run selection and the Store resolve it the same way (the project copy):
// the run gets the project entry, RecordUse bumps the project entry, and an
// edit changes the project entry; the private copy is left alone.
func TestMemoryDuplicateIDProjectCopyWins(t *testing.T) {
	s, user, project := testStore(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(user), 0o755))
	require.NoError(t, os.WriteFile(user, encode([]Entry{entry("dup", "PRIVATE deploy copy")}), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Dir(project), 0o755))
	require.NoError(t, os.WriteFile(project, encode([]Entry{entry("dup", "PROJECT deploy copy")}), 0o644))

	sel, errs := Resolve(s.WorkflowPath, Target{Title: "deploy"}, 100_000, nil)
	require.Empty(t, errs)
	require.Len(t, sel.Entries, 1)
	assert.Equal(t, ScopeProject, sel.Entries[0].Scope)
	assert.Contains(t, sel.Entries[0].Text, "PROJECT")

	require.NoError(t, s.RecordUse(sel.IDs(), time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, 1, ReadFile(ScopeProject, project).Entries[0].UseCount, "the copy the run used is bumped")
	assert.Zero(t, ReadFile(ScopePrivate, user).Entries[0].UseCount)

	text := "PROJECT deploy copy, edited"
	got, err := s.Update("dup", Patch{Text: &text})
	require.NoError(t, err)
	assert.Equal(t, ScopeProject, got.Scope)
	assert.Equal(t, text, ReadFile(ScopeProject, project).Entries[0].Text)
	assert.Equal(t, "PRIVATE deploy copy", ReadFile(ScopePrivate, user).Entries[0].Text)

	_, err = s.Promote("dup")
	assert.ErrorIs(t, err, ErrConflict, "already shared: a retry never appends a second project copy")
	assert.Len(t, ReadFile(ScopeProject, project).Entries, 1)
}

// TestMemoryTruncationIsRuneSafe: texts bounded for a query, an embeddings
// request or a search are cut on a rune boundary, never into invalid UTF-8.
func TestMemoryTruncationIsRuneSafe(t *testing.T) {
	long := strings.Repeat("é", maxQueryEmbedBytes) // 2 bytes each
	q := QueryText(Target{Title: "x" + long})
	assert.True(t, utf8.ValidString(q))
	assert.LessOrEqual(t, len(q), maxQueryEmbedBytes)
	st := SearchTarget("x"+strings.Repeat("ü", MaxSearchQueryBytes), "")
	assert.True(t, utf8.ValidString(st.Title))
	assert.LessOrEqual(t, len(st.Title), MaxSearchQueryBytes)
	assert.Equal(t, "ab", truncateBytes("abé", 3))
	assert.Equal(t, "abé", truncateBytes("abé", 4))
	assert.Empty(t, truncateBytes("é", 1))
}
