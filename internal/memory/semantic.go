package memory

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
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

	// warm serializes WarmEntries (a one-slot semaphore, so a waiting
	// warm-up gives up when its context ends).
	warm chan struct{}

	// onCacheWriteFailure is told about the first failed vector cache write
	// of a run of failures (set once before use; nil: logged only), and
	// cacheWriteFailing is that run: set by a failed write, cleared by a
	// successful one, so the failure is warned about once, not every
	// warm-up.
	onCacheWriteFailure func(error)
	cacheWriteFailing   atomic.Bool

	mu sync.Mutex
	// loaded holds the scopes whose cache file was read successfully (or
	// does not exist). A scope whose file failed to read is read again by
	// the next warm-up, and until then its file is rewritten only from a
	// full set of vectors: the file may hold the only copy.
	loaded map[Scope]bool
	// loadFailing holds the scopes whose cache file failed to read in the
	// current run of failures, so the failure is warned about once.
	loadFailing map[Scope]bool
	entries     map[string]Vector // contentKey → vector, both scopes
	// used is each entry vector's last use (insert or lookup), on the
	// tick clock: while a memory file cannot be read, the stale vectors
	// past entryCap are evicted least recently used first.
	used     map[string]uint64
	tick     uint64
	entryCap int
	queries  map[string]Vector // contentKey → vector
	qorder   []string          // insertion order of queries, oldest first
}

// Batch and cache bounds.
const (
	// embedBatch is the most texts one embeddings request carries.
	embedBatch = 64
	// maxQueryVectors bounds the query vectors kept in memory.
	maxQueryVectors = 512
	// maxEntryVectors bounds the entry vectors kept in memory: twice what
	// both memory files can hold, so only stale vectors (kept while a file
	// cannot be read) are ever evicted.
	maxEntryVectors = 4 * MaxEntries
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
		used: map[string]uint64{}, entryCap: maxEntryVectors,
		loaded: map[Scope]bool{}, loadFailing: map[Scope]bool{},
		warm: make(chan struct{}, 1),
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
	if ok {
		s.touch(key)
	}
	return v, ok
}

// touch marks an entry vector used now. Caller holds s.mu.
func (s *Semantic) touch(key string) {
	s.tick++
	s.used[key] = s.tick
}

// putEntry stores an entry vector. Caller holds s.mu.
func (s *Semantic) putEntry(key string, v Vector) {
	s.entries[key] = v
	s.touch(key)
}

// evictStale drops the least recently used vectors that are not live
// until at most entryCap remain (live vectors are never evicted). Caller
// holds s.mu.
func (s *Semantic) evictStale(live map[string]bool) {
	if len(s.entries) <= s.entryCap {
		return
	}
	var stale []string
	for k := range s.entries {
		if !live[k] {
			stale = append(stale, k)
		}
	}
	slices.SortFunc(stale, func(a, b string) int { return cmp.Compare(s.used[a], s.used[b]) })
	for _, k := range stale {
		if len(s.entries) <= s.entryCap {
			break
		}
		delete(s.entries, k)
		delete(s.used, k)
	}
}

// load reads the cache file of each scope not read successfully yet.
// A file that fails to read is warned about once per run of failures and
// read again by the next warm-up. Off the event loop; caller holds s.warm.
func (s *Semantic) load() {
	for _, sc := range Scopes {
		s.mu.Lock()
		done := s.loaded[sc]
		s.mu.Unlock()
		if done {
			continue
		}
		vecs, err := readVectorCache(VectorCachePath(s.workflowPath, sc), s.embedder.Name())
		s.mu.Lock()
		if err != nil {
			first := !s.loadFailing[sc]
			s.loadFailing[sc] = true
			s.mu.Unlock()
			if first {
				slog.Warn("memory: vector cache unreadable; it is kept until every entry of its scope has a vector again, then rewritten",
					"scope", sc, "error", err)
			} else {
				slog.Debug("memory: vector cache still unreadable", "scope", sc, "error", err)
			}
			continue
		}
		for k, v := range vecs {
			if _, ok := s.entries[k]; !ok {
				s.putEntry(k, v)
			}
		}
		s.loaded[sc] = true
		s.loadFailing[sc] = false
		s.mu.Unlock()
	}
}

// WarmEntries makes sure every active entry of the workflow's memory files
// has a vector: it loads the cache files, reads the memory files (fresh,
// inside the warm-up lock), embeds the entries the cache misses (batched,
// each request bounded by the timeout) and rewrites a scope's cache file
// when its set of vectors changed (new entries, or entries edited or
// removed since). Off the event loop. Returns the first embeddings error
// (already counted and logged), or ctx's error when the lock was not
// taken in time.
//
// Warm-ups are serialized (the startup warm-up and every poll's), and each
// one reads the memory files only once it holds the lock, so a slower
// warm-up never writes a cache file from an older entry list than one
// already written. A memory file that cannot be read or parsed contributes
// nothing and its scope's cache file is left as it is: a broken hand edit
// never empties the persisted vectors. In-memory vectors of entries that no
// longer exist are evicted only after both files were read successfully
// (until then the stale ones past maxEntryVectors go, least recently used
// first). A cache file that could not be read (a transient error, or a
// corrupt file) is rewritten only once every active entry of its scope has
// a vector, so a failed load never replaces the persisted vectors with a
// smaller set, and a corrupt file is repaired by the first warm-up that
// succeeds.
func (s *Semantic) WarmEntries(ctx context.Context) error {
	if s == nil {
		return nil
	}
	select {
	case s.warm <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.warm }()
	return s.warmEntriesLocked(ctx)
}

// ErrWarmBusy is TryWarmEntries finding another warm-up running.
var ErrWarmBusy = errors.New("memory: another entry warm-up is running")

// TryWarmEntries is WarmEntries when no other warm-up holds the lock, and
// ErrWarmBusy at once when one does (the startup warm-up embedding every
// entry, say): a caller with its own short budget, a tracker poll, never
// waits behind it. The entries are warmed by the running warm-up or the
// next poll; until then selection counts not_ready and uses BM25.
func (s *Semantic) TryWarmEntries(ctx context.Context) error {
	if s == nil {
		return nil
	}
	select {
	case s.warm <- struct{}{}:
	default:
		return ErrWarmBusy
	}
	defer func() { <-s.warm }()
	return s.warmEntriesLocked(ctx)
}

// warmEntriesLocked is WarmEntries' work. Caller holds s.warm.
func (s *Semantic) warmEntriesLocked(ctx context.Context) error {
	s.load()
	name := s.embedder.Name()
	type item struct {
		key   string
		scope Scope
		text  string
	}
	var all, missing []item
	seen := map[string]bool{}
	readOK := map[Scope]bool{}
	complete := true
	files := ReadAll(s.workflowPath)
	s.mu.Lock()
	for _, f := range files {
		if f.Err != nil {
			complete = false
			slog.Debug("memory: memory file not warmed; its vector cache is kept", "scope", f.Scope, "error", f.Err)
			continue
		}
		readOK[f.Scope] = true
		for _, e := range f.Entries {
			if e.Status != StatusActive {
				continue
			}
			text := entryEmbedText(e)
			it := item{key: contentKey(name, text), scope: f.Scope, text: text}
			all = append(all, it)
			if _, ok := s.entries[it.key]; !ok && !seen[it.key] {
				missing = append(missing, it)
				seen[it.key] = true
			}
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
			s.putEntry(it.key, Quantize(vecs[i]))
		}
		s.mu.Unlock()
	}

	live := make(map[string]bool, len(all))
	for _, it := range all {
		live[it.key] = true
	}
	s.mu.Lock()
	if complete {
		// Both files read: drop the vectors of entries edited or removed
		// since, so the map holds the current entries only.
		maps.DeleteFunc(s.entries, func(k string, _ Vector) bool { return !live[k] })
		maps.DeleteFunc(s.used, func(k string, _ uint64) bool { return !live[k] })
	} else {
		// A file could not be read: its entries' vectors are kept, but
		// bounded, so edits in the readable file cannot grow the map
		// until the broken one is fixed.
		s.evictStale(live)
	}
	s.mu.Unlock()

	// Persist each readable scope's current vectors; entries no longer
	// present drop out of the file (invalidation by content hash).
	for _, sc := range Scopes {
		path := VectorCachePath(s.workflowPath, sc)
		if path == "" || !readOK[sc] {
			continue
		}
		want := map[string]Vector{}
		full := true
		s.mu.Lock()
		for _, it := range all {
			if it.scope != sc {
				continue
			}
			if v, ok := s.entries[it.key]; ok {
				want[it.key] = v
			} else {
				full = false
			}
		}
		loaded := s.loaded[sc]
		s.mu.Unlock()
		have, herr := readVectorCache(path, name)
		switch {
		case herr != nil || !loaded:
			// The file could not be read, now or when it was loaded: it
			// may hold vectors this process never saw, so it is replaced
			// only by a full set (which also repairs a corrupt file).
			if !full {
				continue
			}
		case sameKeys(have, want):
			continue
		}
		err := writeVectorCache(path, name, want, filePerm(sc))
		s.noteCacheWrite(sc, err)
		if err == nil && (herr != nil || !loaded) {
			if herr != nil {
				slog.Info("memory: vector cache rewritten from a full set of vectors", "scope", sc)
			}
			s.mu.Lock()
			s.loaded[sc], s.loadFailing[sc] = true, false
			s.mu.Unlock()
		}
	}
	return firstErr
}

// OnCacheWriteFailure sets what is told about a failed vector cache write
// (once per run of failures). Call before the first warm-up; nil-safe.
func (s *Semantic) OnCacheWriteFailure(f func(error)) {
	if s != nil {
		s.onCacheWriteFailure = f
	}
}

// noteCacheWrite reports a vector cache write: the first failure of a run
// of failures is a warning (and reaches onCacheWriteFailure), the repeats
// are debug; a success ends the run. The in-memory vectors are kept either
// way, but without the file a restart embeds every entry again.
func (s *Semantic) noteCacheWrite(sc Scope, err error) {
	if err == nil {
		s.cacheWriteFailing.Store(false)
		return
	}
	if !s.cacheWriteFailing.CompareAndSwap(false, true) {
		slog.Debug("memory: vector cache not written", "scope", sc, "error", err)
		return
	}
	slog.Warn("memory: vector cache not written; every restart embeds the entries again until it can be", "scope", sc, "error", err)
	if s.onCacheWriteFailure != nil {
		s.onCacheWriteFailure(err)
	}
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
