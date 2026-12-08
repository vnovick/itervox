package memory

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedBuffer is a log sink safe for the warm-up's goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureLogs sends the default logger to a buffer for the test.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// TestMemoryVectorCacheLoadFailureNeverOverwritesIt: a cache file that
// cannot be read when the process loads it (a transient error: here a
// directory in its place for a while) is not treated as an empty cache.
// While the embeddings endpoint is down nothing replaces it, the next
// warm-up reads it again once it can, and its vectors are used without
// embedding anything.
func TestMemoryVectorCacheLoadFailureNeverOverwritesIt(t *testing.T) {
	wf := tempWorkflow(t)
	entries := []Entry{entry("a", "deploy on fridays is frozen"), entry("b", "postgres runs in docker")}
	writeProjectEntries(t, wf, entries...)
	ctx := context.Background()
	require.NoError(t, NewSemantic(wf, &gateEmbedder{}, time.Second).WarmEntries(ctx))
	cache := VectorCachePath(wf, ScopeProject)
	good, err := os.ReadFile(cache)
	require.NoError(t, err)

	// The file is unreadable when the new process loads it.
	aside := cache + ".aside"
	require.NoError(t, os.Rename(cache, aside))
	require.NoError(t, os.Mkdir(cache, 0o755))
	down := &gateEmbedder{}
	down.fail.Store(true)
	sem := NewSemantic(wf, down, time.Second)
	assert.Error(t, sem.WarmEntries(ctx), "the endpoint is down")

	// It can be read again; the endpoint is still down.
	require.NoError(t, os.Remove(cache))
	require.NoError(t, os.Rename(aside, cache))
	calls := down.calls.Load()
	require.NoError(t, sem.WarmEntries(ctx), "every vector comes from the file read again")
	assert.Equal(t, calls, down.calls.Load(), "nothing needed embedding")
	for _, e := range entries {
		_, ok := sem.EntryVector(e)
		assert.True(t, ok, "%s has its persisted vector", e.ID)
	}
	now, err := os.ReadFile(cache)
	require.NoError(t, err)
	assert.Equal(t, good, now, "the persisted vectors were never replaced")
}

// TestMemoryCorruptVectorCacheWarnedAndRepaired: a corrupt cache file is
// warned about once (not once per warm-up), left as it is while the
// entries cannot be embedded, and rewritten by the first warm-up that has
// a vector for every entry of its scope. A corrupt file in a scope with no
// active entries is repaired too.
func TestMemoryCorruptVectorCacheWarnedAndRepaired(t *testing.T) {
	logs := captureLogs(t)
	wf := tempWorkflow(t)
	e := entry("a", "deploy on fridays is frozen")
	writeProjectEntries(t, wf, e)
	cache := VectorCachePath(wf, ScopeProject)
	require.NoError(t, os.MkdirAll(filepath.Dir(cache), 0o755))
	corrupt := []byte(`{"version": 1, "vectors": {`)
	require.NoError(t, os.WriteFile(cache, corrupt, 0o644))

	emb := &gateEmbedder{}
	emb.fail.Store(true)
	sem := NewSemantic(wf, emb, time.Second)
	ctx := context.Background()
	assert.Error(t, sem.WarmEntries(ctx))
	assert.Error(t, sem.WarmEntries(ctx))
	assert.Equal(t, 1, strings.Count(logs.String(), `level=WARN msg="memory: vector cache unreadable`), logs.String())
	now, err := os.ReadFile(cache)
	require.NoError(t, err)
	assert.Equal(t, corrupt, now, "kept while the entries cannot be embedded")

	emb.fail.Store(false)
	require.NoError(t, sem.WarmEntries(ctx))
	got, err := readVectorCache(cache, emb.Name())
	require.NoError(t, err, "repaired")
	assert.Len(t, got, 1)

	// A scope with no active entries: nothing to embed, still repaired.
	wf2 := tempWorkflow(t)
	writeProjectEntries(t, wf2, entry("p", "proposed only", func(e *Entry) { e.Status = StatusProposed }))
	cache2 := VectorCachePath(wf2, ScopeProject)
	require.NoError(t, os.WriteFile(cache2, corrupt, 0o644))
	require.NoError(t, NewSemantic(wf2, &gateEmbedder{}, time.Second).WarmEntries(ctx))
	_, err = readVectorCache(cache2, emb.Name())
	assert.NoError(t, err, "the corrupt file of an empty scope is repaired")
}

// TestMemoryStaleEntryVectorsBoundedWhileAFileFails: while one memory file
// cannot be parsed, the vectors of its entries are kept, but each edit in
// the readable file no longer grows the in-memory map past its bound: the
// least recently used stale vectors are evicted, the current entries'
// vectors never.
func TestMemoryStaleEntryVectorsBoundedWhileAFileFails(t *testing.T) {
	root := t.TempDir()
	user := filepath.Join(root, "home", "memory.json")
	t.Setenv(UserMemoryEnv, user)
	wf := filepath.Join(root, "proj", "WORKFLOW.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(user), 0o755))
	require.NoError(t, os.WriteFile(user, []byte(`{"memories": [`), 0o600)) // broken hand edit

	sem := NewSemantic(wf, &gateEmbedder{}, time.Second)
	sem.entryCap = 3
	ctx := context.Background()
	var last Entry
	for i := range 8 {
		last = entry("note", "deploy note revision "+strconv.Itoa(i))
		writeProjectEntries(t, wf, last)
		require.NoError(t, sem.WarmEntries(ctx))
	}
	sem.mu.Lock()
	n, nUsed := len(sem.entries), len(sem.used)
	sem.mu.Unlock()
	assert.LessOrEqual(t, n, 3, "stale vectors are bounded while a file fails")
	assert.Equal(t, n, nUsed, "the use record follows the vectors")
	_, ok := sem.EntryVector(last)
	assert.True(t, ok, "the current entry's vector is never evicted")
}
