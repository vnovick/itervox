package orchestrator

import (
	"context"
	"log/slog"
	"maps"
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
//     The vectors live in memory only: a restart embeds again. A vector no
//     build asked for in relatedVectorIdleBuilds builds is dropped.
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

// relatedEmbeddings is related work's embeddings cache. Written on the index
// goroutine only; mu guards it for the readers a test adds.
type relatedEmbeddings struct {
	embedder memory.Embedder
	timeout  time.Duration

	mu sync.Mutex
	// vecs holds a vector per embedded text, by memory.ContentKey.
	vecs map[string]relatedVector
	// build counts the embedding passes.
	build uint64
	// failing is set by a failed request and cleared by one that answers,
	// so a run of failures is warned about once.
	failing bool
}

// relatedVector is a cached vector and the last pass that asked for it.
type relatedVector struct {
	v     memory.Vector
	asked uint64
}

// newRelatedEmbeddings builds related work's embeddings cache: nil (BM25
// only, never a network call) unless related work is on and hybrid search
// is configured.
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
	return &relatedEmbeddings{embedder: emb, timeout: timeout, vecs: map[string]relatedVector{}}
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
	queued := map[string]bool{}
	r.mu.Lock()
	r.build++
	pass := r.build
	for _, w := range want {
		key := memory.ContentKey(name, w.Text)
		if v, ok := r.vecs[key]; ok {
			v.asked = pass
			r.vecs[key] = v
			continue
		}
		if queued[key] || len(texts) == relatedEmbedPerBuild {
			continue
		}
		queued[key] = true
		texts, keys = append(texts, w.Text), append(keys, key)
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
			r.vecs[keys[start+i]] = relatedVector{v: memory.Quantize(v), asked: pass}
		}
		r.failing = false
		r.mu.Unlock()
		added = true
	}
	r.mu.Lock()
	maps.DeleteFunc(r.vecs, func(_ string, v relatedVector) bool { return pass-v.asked >= relatedVectorIdleBuilds })
	r.mu.Unlock()
	return added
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
