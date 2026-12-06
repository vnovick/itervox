package memory

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/metrics"
)

// Semantic holds the embeddings hybrid search uses: one vector per memory
// entry (keyed by a hash of the embedder and the entry's text and tags,
// persisted as int8 in the scope's VectorCacheFile) and the query vectors of
// recent issues (memory only, bounded).
//
// Concurrency contract. The lookups (QueryVector, EntryVector) only read
// the in-memory maps under a brief lock: no disk, no network. They are what
// the orchestrator's event loop calls during selection. Everything that
// reaches the embeddings server or the disk (WarmEntries, WarmQueries,
// Query) runs on the caller's goroutine, which must not be the event loop:
// the orchestrator warms from its tracker-poll goroutine and a startup
// goroutine; the HTTP search runs on its request goroutine. Each request is
// bounded by Timeout. A failure is logged at debug level, counted
// (itervox_memory_embedding_fallbacks_total) and leaves selection on BM25.
type Semantic struct {
	embedder     Embedder
	workflowPath string
	timeout      time.Duration

	mu      sync.Mutex
	loaded  bool
	entries map[string]Vector // contentKey → vector, both scopes
	queries map[string]Vector // contentKey → vector
	qorder  []string          // insertion order of queries, oldest first
}

// Batch and cache bounds.
const (
	// embedBatch is the most texts one embeddings request carries.
	embedBatch = 64
	// maxQueryVectors bounds the query vectors kept in memory.
	maxQueryVectors = 512
)

// NewSemantic returns the embeddings store for a workflow's memory, nil
// when embedder is nil (no endpoint: no embeddings, no network). timeout
// bounds each embeddings request (2 s when not positive).
func NewSemantic(workflowPath string, embedder Embedder, timeout time.Duration) *Semantic {
	if embedder == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return &Semantic{
		embedder: embedder, workflowPath: workflowPath, timeout: timeout,
		entries: map[string]Vector{}, queries: map[string]Vector{},
	}
}

// Lookup is s as a VectorLookup for SelectWith: nil (BM25 only, no
// fallback counted) when s is nil.
func (s *Semantic) Lookup() VectorLookup {
	if s == nil {
		return nil
	}
	return s
}

// QueryVector returns the cached query vector of t. Cache only.
func (s *Semantic) QueryVector(t Target) (Vector, bool) {
	if s == nil {
		return Vector{}, false
	}
	key := contentKey(s.embedder.Name(), QueryText(t))
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.queries[key]
	return v, ok
}

// EntryVector returns the cached vector of e. Cache only.
func (s *Semantic) EntryVector(e Entry) (Vector, bool) {
	if s == nil {
		return Vector{}, false
	}
	key := contentKey(s.embedder.Name(), entryEmbedText(e))
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.entries[key]
	return v, ok
}

// load reads both scopes' cache files once. Off the event loop.
func (s *Semantic) load() {
	s.mu.Lock()
	done := s.loaded
	s.mu.Unlock()
	if done {
		return
	}
	read := map[string]Vector{}
	for _, sc := range Scopes {
		vecs, err := readVectorCache(VectorCachePath(s.workflowPath, sc), s.embedder.Name())
		if err != nil {
			slog.Debug("memory: vector cache ignored", "scope", sc, "error", err)
		}
		for k, v := range vecs {
			read[k] = v
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		for k, v := range read {
			if _, ok := s.entries[k]; !ok {
				s.entries[k] = v
			}
		}
		s.loaded = true
	}
}

// WarmEntries makes sure every active entry has a vector: it loads the
// cache files, embeds the entries they miss (batched, each request bounded
// by the timeout) and rewrites a scope's cache file when its set of vectors
// changed (new entries, or entries edited or removed since). Off the event
// loop. Returns the first embeddings error (already counted and logged).
func (s *Semantic) WarmEntries(ctx context.Context, entries []Entry) error {
	if s == nil {
		return nil
	}
	s.load()
	name := s.embedder.Name()
	type item struct {
		key   string
		scope Scope
		text  string
	}
	var all, missing []item
	seen := map[string]bool{}
	s.mu.Lock()
	for _, e := range entries {
		if e.Status != StatusActive {
			continue
		}
		text := entryEmbedText(e)
		it := item{key: contentKey(name, text), scope: e.Scope, text: text}
		all = append(all, it)
		if _, ok := s.entries[it.key]; !ok && !seen[it.key] {
			missing = append(missing, it)
			seen[it.key] = true
		}
	}
	s.mu.Unlock()

	var firstErr error
	for start := 0; start < len(missing); start += embedBatch {
		batch := missing[start:min(start+embedBatch, len(missing))]
		texts := make([]string, len(batch))
		for i, it := range batch {
			texts[i] = it.text
		}
		vecs, err := s.embed(ctx, texts)
		if err != nil {
			firstErr = err
			break
		}
		s.mu.Lock()
		for i, it := range batch {
			s.entries[it.key] = Quantize(vecs[i])
		}
		s.mu.Unlock()
	}

	// Persist each scope's current vectors; entries no longer present drop
	// out of the file (invalidation by content hash).
	for _, sc := range Scopes {
		path := VectorCachePath(s.workflowPath, sc)
		if path == "" {
			continue
		}
		want := map[string]Vector{}
		s.mu.Lock()
		for _, it := range all {
			if it.scope != sc {
				continue
			}
			if v, ok := s.entries[it.key]; ok {
				want[it.key] = v
			}
		}
		s.mu.Unlock()
		have, _ := readVectorCache(path, name)
		if sameKeys(have, want) {
			continue
		}
		if err := writeVectorCache(path, name, want, filePerm(sc)); err != nil {
			slog.Debug("memory: vector cache not written", "scope", sc, "error", err)
		}
	}
	return firstErr
}

// WarmQueries embeds the query texts not cached yet (batched, bounded by
// the timeout). Off the event loop.
func (s *Semantic) WarmQueries(ctx context.Context, texts []string) error {
	if s == nil {
		return nil
	}
	name := s.embedder.Name()
	var missing, keys []string
	seen := map[string]bool{}
	s.mu.Lock()
	for _, t := range texts {
		if t == "" {
			continue
		}
		k := contentKey(name, t)
		if _, ok := s.queries[k]; ok || seen[k] {
			continue
		}
		seen[k] = true
		missing = append(missing, t)
		keys = append(keys, k)
	}
	s.mu.Unlock()
	for start := 0; start < len(missing); start += embedBatch {
		end := min(start+embedBatch, len(missing))
		vecs, err := s.embed(ctx, missing[start:end])
		if err != nil {
			return err
		}
		s.mu.Lock()
		for i, v := range vecs {
			s.putQuery(keys[start+i], Quantize(v))
		}
		s.mu.Unlock()
	}
	return nil
}

// Query returns t's query vector, embedding it (bounded by the timeout)
// when it is not cached. Off the event loop (the HTTP search).
func (s *Semantic) Query(ctx context.Context, t Target) (Vector, error) {
	if v, ok := s.QueryVector(t); ok {
		return v, nil
	}
	if err := s.WarmQueries(ctx, []string{QueryText(t)}); err != nil {
		return Vector{}, err
	}
	v, _ := s.QueryVector(t)
	return v, nil
}

// putQuery stores a query vector, evicting the oldest past the bound.
// Caller holds s.mu.
func (s *Semantic) putQuery(key string, v Vector) {
	if _, ok := s.queries[key]; !ok {
		s.qorder = append(s.qorder, key)
	}
	s.queries[key] = v
	for len(s.qorder) > maxQueryVectors {
		delete(s.queries, s.qorder[0])
		s.qorder = s.qorder[1:]
	}
}

// embed makes one bounded embeddings request; a failure is counted and
// logged at debug level.
func (s *Semantic) embed(ctx context.Context, texts []string) ([][]float32, error) {
	cctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	vecs, err := s.embedder.Embed(cctx, texts)
	if err == nil && len(vecs) != len(texts) {
		err = errEmbed
	}
	if err != nil {
		reason := fallbackReason(err)
		if cctx.Err() != nil {
			reason = "timeout"
		}
		metrics.MemoryEmbeddingFallback(reason)
		slog.Debug("memory: embeddings unavailable; memory search uses BM25", "reason", reason, "error", err)
		return nil, err
	}
	return vecs, nil
}

func sameKeys(a, b map[string]Vector) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			return false
		}
	}
	return true
}
