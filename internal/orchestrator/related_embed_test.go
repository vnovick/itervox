package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/related"
)

// fakeEmbeddings is an embeddings server (httptest) that answers the
// requests memory's client sends, with deterministic vectors
// (embedConcepts). It counts its requests and how often each text was
// embedded, and can fail (500) or answer slowly.
type fakeEmbeddings struct {
	srv   *httptest.Server
	fail  atomic.Bool
	delay atomic.Int64 // nanoseconds before answering

	mu       sync.Mutex
	requests int
	texts    map[string]int
	// hold, when set, makes every request wait until it is closed.
	hold chan struct{}
}

func newFakeEmbeddings(t *testing.T) *fakeEmbeddings {
	t.Helper()
	f := &fakeEmbeddings{texts: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.requests++
		for _, s := range body.Input {
			f.texts[s]++
		}
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if d := time.Duration(f.delay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		if f.fail.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		type datum struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var out struct {
			Data []datum `json:"data"`
		}
		for i, s := range body.Input {
			out.Data = append(out.Data, datum{Index: i, Embedding: embedConcepts(s)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// counts are the requests made so far and the times text was embedded.
func (f *fakeEmbeddings) counts(text string) (requests, embedded int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.texts[text]
}

// distinctTexts is how many different texts were embedded.
func (f *fakeEmbeddings) distinctTexts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.texts)
}

// embedConceptWords are the words of each meaning the fake vectors know.
var embedConceptWords = [][]string{
	{"totals", "cent", "rounding", "round", "invoice", "invoices", "amounts", "discount"},
	{"csv", "export", "exported", "parser", "orders"},
	{"tls", "certificate"},
}

// embedConcepts is a text's fake embedding: 1 on what every text shares,
// one count per word of each meaning, 1 on "other" for a text of none.
func embedConcepts(text string) []float32 {
	v := make([]float32, len(embedConceptWords)+2)
	v[0] = 1
	known := false
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r < 'a' || r > 'z' }) {
		for c, words := range embedConceptWords {
			if slices.Contains(words, w) {
				v[c+1]++
				known = true
			}
		}
	}
	if !known {
		v[len(v)-1] = 1
	}
	return v
}

// embedIssues are relatedIssues plus a question of money: ENG-20 (the run's
// issue: totals a cent short), ENG-21 (the same meaning, no word in common)
// and ENG-22 (the word "cent", another meaning).
func embedIssues() []domain.Issue {
	at := time.Now().Add(-time.Hour)
	return append(relatedIssues(),
		domain.Issue{ID: "id20", Identifier: "ENG-20", Title: "Totals off by a cent", Description: strp("The totals are a cent short."),
			State: "Todo", UpdatedAt: &at},
		domain.Issue{ID: "id21", Identifier: "ENG-21", Title: "Fix rounding on invoices", Description: strp("Invoice amounts round down."),
			State: "Todo", UpdatedAt: &at},
		domain.Issue{ID: "id22", Identifier: "ENG-22", Title: "Cent sign missing in the header", State: "Todo", UpdatedAt: &at},
	)
}

// embedFixture is a related fixture whose run is ENG-20's, listing the
// issues in *issues (a test edits them between builds), with hybrid search
// configured against fake (nil: memory.search stays bm25).
func newEmbedFixture(t *testing.T, fake *fakeEmbeddings) (*relatedFixture, *[]domain.Issue) {
	t.Helper()
	f := newRelatedFixture(t, false)
	if fake != nil {
		f.cfg.Memory.Search = config.MemorySearchHybrid
		f.cfg.Memory.Embeddings = config.MemoryEmbeddingsConfig{Endpoint: fake.srv.URL, Model: "fake", TimeoutMs: 2000}
		f.o.relatedEmb = newRelatedEmbeddings(f.cfg)
		require.NotNil(t, f.o.relatedEmb)
	}
	issues := embedIssues()
	f.o.SetRelatedSources(RelatedSources{Issues: func(context.Context) ([]domain.Issue, error) {
		return slices.Clone(issues), nil
	}})
	f.issue = issues[len(issues)-3] // ENG-20
	return f, &issues
}

// embedBM25Block is the block ENG-20 got from the embed fixture before
// related work used embeddings: recorded from the code before this change.
const embedBM25Block = "## Related work\n" +
	"Other issues in this project that may matter to this one: titles and links only. Open one if you need it; ask before changing what another issue owns.\n" +
	"\n" +
	"- ENG-22 · Cent sign missing in the header · Todo · shares: cent"

// relatedBlockOf is the related-work block of a prompt, "" without one.
func relatedBlockOf(p string) string {
	i := strings.Index(p, related.Heading)
	if i < 0 {
		return ""
	}
	if j := strings.Index(p[i:], "\n\n## "); j >= 0 {
		return p[i : i+j]
	}
	return p[i:]
}

// TestRelatedHybridFindsMeaningAndBM25StaysByteIdentical (manager.md
// §3.2, signal 4): with hybrid search configured the run's block gains the
// issue that means the same (fake embeddings); with memory.search bm25 the
// block is byte for byte what it was before embeddings existed.
func TestRelatedHybridFindsMeaningAndBM25StaysByteIdentical(t *testing.T) {
	f, _ := newEmbedFixture(t, nil)
	assert.Nil(t, f.o.relatedEmb, "bm25: no embeddings cache, no endpoint")
	f.build(t)
	p, _ := f.render(t)
	assert.Equal(t, embedBM25Block, relatedBlockOf(p))

	fake := newFakeEmbeddings(t)
	h, _ := newEmbedFixture(t, fake)
	h.build(t)
	p, entry := h.render(t)
	assert.Equal(t, embedBM25Block+"\n- ENG-21 · Fix rounding on invoices · Todo · similar in meaning", relatedBlockOf(p))
	assert.Equal(t, []string{"ENG-22", "ENG-21"}, entry.RelatedIDs)
	n, centered := h.o.relatedIdx.index().Vectors()
	assert.Equal(t, 13, n, "every issue embedded")
	assert.False(t, centered, "13 vectors: under 50")
}

// TestRelatedStartRunNeverCallsTheEndpoint (manager.md §3.3): only the
// index build embeds; startRun, a worker's run and the related route read
// the built index and never reach the endpoint, even for an issue whose
// text is not embedded yet (BM25, counted).
func TestRelatedStartRunNeverCallsTheEndpoint(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, _ := newEmbedFixture(t, fake)
	f.build(t)
	built, _ := fake.counts("")
	require.Positive(t, built, "the build embedded the issues")

	for range 3 {
		entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
		_ = f.o.startRun(t.Context(), &f.state, entry)
		assert.Equal(t, []string{"ENG-22", "ENG-21"}, entry.RelatedIDs)
	}
	_, _ = f.render(t)
	res := f.o.RelatedWork(t.Context(), "ENG-20")
	require.True(t, res.Ready)

	// A text nobody embedded yet: BM25 at once, counted, no request.
	before := metrics.RelatedEmbeddingFallbackCount("not_ready")
	edited := f.issue
	edited.Description = strp("The totals are a cent short on refunds too.")
	entry := &RunEntry{Issue: edited, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Equal(t, []string{"ENG-22"}, entry.RelatedIDs, "BM25 alone")
	assert.Greater(t, metrics.RelatedEmbeddingFallbackCount("not_ready"), before)

	after, _ := fake.counts("")
	assert.Equal(t, built, after, "no embeddings request outside the index build")
}

// TestRelatedBuildPublishesBeforeItEmbeds (manager.md §3.3): a build
// publishes its index with the vectors already cached before it calls the
// endpoint, so while an embeddings request hangs runs get BM25 at once
// (counted); once it answers, the build publishes the vectors.
func TestRelatedBuildPublishesBeforeItEmbeds(t *testing.T) {
	fake := newFakeEmbeddings(t)
	hold := make(chan struct{})
	fake.mu.Lock()
	fake.hold = hold
	fake.mu.Unlock()
	f, _ := newEmbedFixture(t, fake)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.o.buildRelatedIndexOnce(context.Background())
	}()
	require.Eventually(t, func() bool { r, _ := fake.counts(""); return r > 0 }, 5*time.Second, 5*time.Millisecond)
	require.NotNil(t, f.o.relatedIdx.index(), "published before the embeddings answer")

	before := metrics.RelatedEmbeddingFallbackCount("not_ready")
	began := time.Now()
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Less(t, time.Since(began), time.Second, "startRun never waits for the endpoint")
	assert.Equal(t, []string{"ENG-22"}, entry.RelatedIDs, "BM25 while nothing is embedded")
	assert.Greater(t, metrics.RelatedEmbeddingFallbackCount("not_ready"), before)

	close(hold)
	<-done
	entry = &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Equal(t, []string{"ENG-22", "ENG-21"}, entry.RelatedIDs)
}

// TestRelatedEmbeddingsCacheByTextAndKeepItOnFailure: an unchanged text is
// never embedded again; an edited one is embedded once, by the next build;
// a failed request keeps every vector the cache held (the issues that did
// not change stay hybrid) and is counted; the texts it missed wait for a
// build that succeeds.
func TestRelatedEmbeddingsCacheByTextAndKeepItOnFailure(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	textOf := func(identifier string) string {
		for _, is := range *issues {
			if is.Identifier == identifier {
				return related.EmbedText(is.Title, *orEmpty(is.Description))
			}
		}
		t.Fatalf("no issue %s", identifier)
		return ""
	}
	edit := func(identifier, desc string) {
		for i := range *issues {
			if (*issues)[i].Identifier == identifier {
				(*issues)[i].Description = strp(desc)
			}
		}
	}

	f.build(t)
	first, _ := fake.counts("")
	require.Equal(t, 13, fake.distinctTexts())
	_, n := fake.counts(textOf("ENG-21"))
	require.Equal(t, 1, n)

	f.build(t) // nothing changed
	again, _ := fake.counts("")
	assert.Equal(t, first, again, "unchanged texts are not embedded again")

	edit("ENG-9", "Rotate the TLS certificate before it expires.")
	f.build(t)
	reqs, n := fake.counts(textOf("ENG-9"))
	assert.Equal(t, first+1, reqs, "one request for the one edited text")
	assert.Equal(t, 1, n)
	_, n = fake.counts(textOf("ENG-21"))
	assert.Equal(t, 1, n, "still embedded once")
	cached := f.o.relatedEmb.cached()

	// The endpoint fails: the cache stays as it was, the failure is counted,
	// and the issues that did not change are still matched by meaning.
	fake.fail.Store(true)
	before := metrics.RelatedEmbeddingFallbackCount("error")
	edit("ENG-22", "The cent sign is missing next to the amount.")
	f.build(t)
	assert.Equal(t, before+1, metrics.RelatedEmbeddingFallbackCount("error"))
	assert.Equal(t, cached, f.o.relatedEmb.cached(), "a failed call leaves the cache as it was")
	assert.True(t, f.o.relatedEmb.isFailing(), "a run of failures is warned about once")
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Contains(t, entry.RelatedIDs, "ENG-21", "the unchanged issues keep their vectors")

	// Back up: the next build embeds what the failure missed, once.
	fake.fail.Store(false)
	f.build(t)
	_, n = fake.counts(textOf("ENG-22"))
	assert.Equal(t, 2, n, "asked once while down, once after")
	_, n = fake.counts(textOf("ENG-21"))
	assert.Equal(t, 1, n)
	assert.False(t, f.o.relatedEmb.isFailing(), "an answer ends the run of failures")
}

// isFailing reports whether the last request failed.
func (r *relatedEmbeddings) isFailing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failing
}

// cached is the number of vectors the cache holds.
func (r *relatedEmbeddings) cached() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.vecs)
}

// orEmpty is s, or a pointer to "" for nil.
func orEmpty(s *string) *string {
	if s == nil {
		return strp("")
	}
	return s
}

// TestRelatedEmbeddingPassIsBounded: one build embeds at most
// relatedEmbedPerBuild texts, the most recently active first, and stops at
// relatedEmbedBudget; a request slower than the embeddings timeout fails
// as a timeout and is counted; the next build goes on.
func TestRelatedEmbeddingPassIsBounded(t *testing.T) {
	perBuild, budget := relatedEmbedPerBuild, relatedEmbedBudget
	t.Cleanup(func() { relatedEmbedPerBuild, relatedEmbedBudget = perBuild, budget })
	relatedEmbedPerBuild = 4

	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	newest := time.Now()
	(*issues)[0].UpdatedAt = &newest // ENG-1, the most recently active
	f.build(t)
	assert.Equal(t, 4, fake.distinctTexts(), "at most relatedEmbedPerBuild a build")
	assert.Equal(t, 4, f.o.relatedEmb.cached())
	_, n := fake.counts(related.EmbedText((*issues)[0].Title, *(*issues)[0].Description))
	assert.Equal(t, 1, n, "the most recently active issue first")
	f.build(t)
	assert.Equal(t, 8, fake.distinctTexts(), "the next build goes on")

	// A server slower than the timeout: a timeout, counted, within budget.
	f.o.relatedEmb.timeout = 50 * time.Millisecond
	relatedEmbedBudget = time.Second
	fake.delay.Store(int64(5 * time.Second))
	before := metrics.RelatedEmbeddingFallbackCount("timeout")
	began := time.Now()
	f.build(t)
	assert.Less(t, time.Since(began), 3*time.Second, "the pass is bounded")
	assert.Equal(t, before+1, metrics.RelatedEmbeddingFallbackCount("timeout"))
	assert.Equal(t, 8, f.o.relatedEmb.cached())
}

// TestRelatedEmbeddingsNeedRelatedAndHybrid: the cache exists only with
// related work on and hybrid search configured (search hybrid and an
// endpoint), whether or not memory itself is on.
func TestRelatedEmbeddingsNeedRelatedAndHybrid(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Related = relatedOnCfg()
	assert.Nil(t, newRelatedEmbeddings(cfg), "bm25")
	cfg.Memory.Search = config.MemorySearchHybrid
	assert.Nil(t, newRelatedEmbeddings(cfg), "hybrid without an endpoint")
	cfg.Memory.Embeddings.Endpoint = "http://127.0.0.1:1/v1/embeddings"
	cfg.Memory.Enabled = false
	assert.NotNil(t, newRelatedEmbeddings(cfg), "memory off does not matter")
	cfg.Related.Enabled = false
	assert.Nil(t, newRelatedEmbeddings(cfg), "related work off")
}
