package orchestrator

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/related"
)

// Related work's embeddings (docs/design/manager.md §3.2, signal 4). With
// related work on and hybrid search configured (memory.search: hybrid with
// memory.embeddings.endpoint, whether or not memory itself is on), every
// index build embeds the issues' texts with memory's client, ON the index
// goroutine and within bounds:
//
//   - at most relatedEmbedPerBuild texts a build, the most recently active
//     issues first (related.Index.Embeddable), within relatedEmbedBudget,
//     each request bounded by memory.embeddings.timeout_ms;
//   - into a cache keyed by a hash of the embedder and the text
//     (memory.ContentKey), so an unchanged issue is never embedded again.
//     A vector no build asked for in relatedVectorIdleBuilds builds is
//     dropped.
//
// The cache survives a restart. It is kept in relatedVectorFile under the
// project's .itervox/runtime/ (gitignored), in memory's vector cache
// format (memory.ReadVectorCache, memory.WriteVectorCache), which records
// the embedder: another model or server reuses nothing. The index
// goroutine reads it once, before its first build (never New, never the
// event loop), and writes it after a pass that added or dropped vectors:
// at most relatedVectorFileMax, those the latest passes asked for first. A
// missing file is an empty cache, and so is a corrupt or unreadable one,
// with a warning. A failed write is warned about and recorded once per run
// of failures (RecentFailures, persist / related_vectors), keeps the cache
// as it is, and is tried again after the next pass.
//
// A failed request leaves the cache as it was and is counted
// (itervox_related_embedding_fallbacks_total, timeout or error); the texts
// it did not embed wait for the next build. A build publishes its index
// with the vectors already cached at once, and again once it has embedded
// new ones. startRun and the related route only read the published index:
// they never call the endpoint.

// Bounds of one build's embedding pass.
var (
	// relatedEmbedPerBuild is the most texts one build embeds.
	relatedEmbedPerBuild = 256
	// relatedEmbedBudget bounds one build's embedding requests together.
	relatedEmbedBudget = 10 * time.Second
)

// relatedVectorIdleBuilds is how many builds in a row a vector may go
// unasked for before it is dropped (the issue's text changed, or it left
// the index); a build that read fewer issues than usual drops nothing it
// will need again soon.
const relatedVectorIdleBuilds = 20

// relatedVectorFile is the cache file under the project's
// .itervox/runtime/; it is written 0600 (the vectors come from issue text).
const relatedVectorFile = "related-vectors.json"

// relatedVectorFileMax bounds the vectors the file keeps (5000 vectors of
// 4096 dimensions are about 28 MB, under the 64 MiB a vector cache read
// accepts). The cache itself keeps every vector a recent build asked for.
var relatedVectorFileMax = 5000

// relatedEmbeddings is related work's embeddings cache. Written on the index
// goroutine only; mu guards it for the readers a test adds.
type relatedEmbeddings struct {
	embedder memory.Embedder
	timeout  time.Duration
	// path is the cache file, "" without a workflow path (nothing is read
	// or written then).
	path string
	// onWriteFailure is told about the first failed write of the file in
	// a run of failures (set once in New; nil: logged only).
	onWriteFailure func(error)
	// load reads the file once, before the first build.
	load sync.Once

	mu sync.Mutex
	// vecs holds a vector per embedded text, by memory.ContentKey.
	vecs map[string]relatedVector
	// build counts the embedding passes.
	build uint64
	// failing is set by a failed request and cleared by one that answers,
	// so a run of failures is warned about once.
	failing bool
	// dirty is set by a pass that added or dropped vectors (or a load that
	// left some out) and cleared by a write of the file that succeeded.
	dirty bool
	// writeFailing is a run of failed writes, warned about once.
	writeFailing bool
}

// relatedVector is a cached vector, the last pass that asked for it and
// its place in that pass (the most recently active issue first).
type relatedVector struct {
	v     memory.Vector
	asked uint64
	rank  int
}

// newRelatedEmbeddings builds related work's embeddings cache: nil (BM25
// only, never a network call) unless related work is on and hybrid search
// is configured. It reads no file: the index goroutine does.
func newRelatedEmbeddings(cfg *config.Config) *relatedEmbeddings {
	if cfg == nil || !cfg.Related.Enabled || !cfg.Memory.HybridConfigured() {
		return nil
	}
	emb := memory.NewHTTPEmbedder(cfg.Memory.Embeddings)
	if emb == nil {
		return nil
	}
	timeout := time.Duration(cfg.Memory.Embeddings.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultMemoryEmbeddingsTimeoutMs) * time.Millisecond
	}
	return &relatedEmbeddings{embedder: emb, timeout: timeout, path: relatedVectorPath(cfg.WorkflowPath),
		vecs: map[string]relatedVector{}}
}

// relatedVectorPath is the cache file of a workflow: under its project's
// .itervox/runtime/, "" without a workflow path.
func relatedVectorPath(workflowPath string) string {
	if workflowPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(workflowPath), ".itervox", "runtime", relatedVectorFile)
}

// setOnWriteFailure sets what is told about the first failed write of the
// cache file in a run of failures. Call in New, before the index
// goroutine starts; nil-safe.
func (r *relatedEmbeddings) setOnWriteFailure(f func(error)) {
	if r != nil {
		r.onWriteFailure = f
	}
}

// recordRelatedVectorFailure records the first failed write of related
// work's vector cache file in a run of failures: without the file every
// restart embeds the issues again. The index goroutine; RecordFailure
// never blocks.
func (o *Orchestrator) recordRelatedVectorFailure(err error) {
	o.RecordFailure(FailureRecord{
		Kind: FailureKindPersist, Source: "related_vectors",
		Message: fmt.Sprintf("related-work vector cache not written: %v", err),
	})
}

// loadFile reads the cache file into the cache. Run once, by load, on the
// index goroutine before its first build. A missing file, or one another
// embedder wrote, adds nothing; a corrupt or unreadable one adds nothing
// and is a warning. Vectors of another size than most of the file's are
// left out, and so is anything past relatedVectorFileMax.
func (r *relatedEmbeddings) loadFile() {
	if r.path == "" {
		return
	}
	vecs, err := memory.ReadVectorCache(r.path, r.embedder.Name())
	if err != nil {
		slog.Warn("orchestrator: related-work vector cache unreadable; its issues are embedded again",
			"error", logging.RedactString(err.Error()))
		return
	}
	kept := oneVectorSize(vecs)
	if len(kept) > relatedVectorFileMax {
		for _, k := range slices.Sorted(maps.Keys(kept))[relatedVectorFileMax:] {
			delete(kept, k)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range kept {
		r.vecs[k] = relatedVector{v: v, asked: r.build}
	}
	if len(kept) < len(vecs) {
		r.dirty = true
	}
	slog.Debug("orchestrator: related-work vector cache read", "vectors", len(kept), "left_out", len(vecs)-len(kept))
}

// oneVectorSize returns the vectors of the size most of vecs have (the
// larger size on a tie): the others came from another model behind the
// same name. Empty vectors are left out.
func oneVectorSize(vecs map[string]memory.Vector) map[string]memory.Vector {
	count := map[int]int{}
	for _, v := range vecs {
		if len(v.Q) > 0 {
			count[len(v.Q)]++
		}
	}
	size := 0
	for d, n := range count {
		if n > count[size] || (n == count[size] && d > size) {
			size = d
		}
	}
	out := make(map[string]memory.Vector, count[size])
	for k, v := range vecs {
		if size > 0 && len(v.Q) == size {
			out[k] = v
		}
	}
	return out
}

// lookup is the cache as a related.VectorLookup. Never calls the endpoint.
func (r *relatedEmbeddings) lookup(text string) (memory.Vector, bool) {
	key := memory.ContentKey(r.embedder.Name(), text)
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vecs[key]
	return v.v, ok
}

// embedMissing embeds the texts of want the cache misses, within the
// pass's bounds, and reports whether it cached any. The index goroutine
// only. A failed request ends the pass and changes nothing; a daemon
// shutting down is not a failure.
func (r *relatedEmbeddings) embedMissing(ctx context.Context, want []related.Embeddable) bool {
	name := r.embedder.Name()
	var texts, keys []string
	var ranks []int
	queued := map[string]bool{}
	r.mu.Lock()
	r.build++
	pass := r.build
	for i, w := range want {
		key := memory.ContentKey(name, w.Text)
		if v, ok := r.vecs[key]; ok {
			v.asked, v.rank = pass, i
			r.vecs[key] = v
			continue
		}
		if queued[key] || len(texts) == relatedEmbedPerBuild {
			continue
		}
		queued[key] = true
		texts, keys, ranks = append(texts, w.Text), append(keys, key), append(ranks, i)
	}
	r.mu.Unlock()

	added := false
	deadline := time.Now().Add(relatedEmbedBudget)
	for start := 0; start < len(texts); start += memory.EmbedBatch {
		left := time.Until(deadline)
		if left <= 0 || ctx.Err() != nil {
			break
		}
		end := min(start+memory.EmbedBatch, len(texts))
		vecs, reason, err := memory.EmbedWithin(ctx, r.embedder, texts[start:end], min(r.timeout, left))
		if err != nil {
			if ctx.Err() == nil {
				r.noteFailure(reason, err)
			}
			break
		}
		r.mu.Lock()
		for i, v := range vecs {
			r.vecs[keys[start+i]] = relatedVector{v: memory.Quantize(v), asked: pass, rank: ranks[start+i]}
		}
		r.failing, r.dirty = false, true
		r.mu.Unlock()
		added = true
	}
	r.mu.Lock()
	before := len(r.vecs)
	maps.DeleteFunc(r.vecs, func(_ string, v relatedVector) bool { return pass-v.asked >= relatedVectorIdleBuilds })
	if len(r.vecs) < before {
		r.dirty = true
	}
	r.mu.Unlock()
	return added
}

// saveFile writes the cache file when a pass added or dropped vectors since
// the last write that succeeded: at most relatedVectorFileMax vectors,
// those the latest passes asked for first, the most recently active issue
// first. The index goroutine only. A failed write keeps the cache as it is
// and is tried again after the next pass; the first of a run of failures
// is a warning and reaches onWriteFailure, the rest are debug lines.
func (r *relatedEmbeddings) saveFile() {
	r.mu.Lock()
	if r.path == "" || !r.dirty {
		r.mu.Unlock()
		return
	}
	keys := slices.SortedFunc(maps.Keys(r.vecs), func(a, b string) int {
		va, vb := r.vecs[a], r.vecs[b]
		return cmp.Or(cmp.Compare(vb.asked, va.asked), cmp.Compare(va.rank, vb.rank), cmp.Compare(a, b))
	})
	keys = keys[:min(len(keys), relatedVectorFileMax)]
	out := make(map[string]memory.Vector, len(keys))
	for _, k := range keys {
		out[k] = r.vecs[k].v
	}
	r.mu.Unlock()

	err := memory.WriteVectorCache(r.path, r.embedder.Name(), out, 0o600)
	r.mu.Lock()
	first := err != nil && !r.writeFailing
	r.writeFailing = err != nil
	if err == nil {
		r.dirty = false
	}
	r.mu.Unlock()
	switch {
	case err == nil:
	case first:
		slog.Warn("orchestrator: related-work vector cache not written; a restart embeds the issues again until it can be",
			"error", logging.RedactString(err.Error()))
		if r.onWriteFailure != nil {
			r.onWriteFailure(err)
		}
	default:
		slog.Debug("orchestrator: related-work vector cache still not written", "error", logging.RedactString(err.Error()))
	}
}

// noteFailure counts a failed embeddings request; the first of a run of
// failures is a warning, the rest are debug lines. The cache is not
// touched.
func (r *relatedEmbeddings) noteFailure(reason string, err error) {
	metrics.RelatedEmbeddingFallback(reason)
	r.mu.Lock()
	first := !r.failing
	r.failing = true
	r.mu.Unlock()
	msg := logging.RedactString(err.Error())
	if first {
		slog.Warn("orchestrator: related-work embeddings unavailable; its text matching uses words alone until they answer "+
			"(check memory.embeddings.endpoint and its key; itervox_related_embedding_fallbacks_total counts each fallback)",
			"reason", reason, "error", msg)
		return
	}
	slog.Debug("orchestrator: related-work embeddings still unavailable", "reason", reason, "error", msg)
}
