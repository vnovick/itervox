package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/related"
)

// restartedRelated is f's daemon after a restart: a new orchestrator from
// New, with the same config (hybrid search on, the same workflow path) and
// the same issues. Its embeddings cache starts empty.
func restartedRelated(t *testing.T, f *relatedFixture, issues *[]domain.Issue) *Orchestrator {
	t.Helper()
	o := New(f.cfg, f.mt, nil, &stubWorkspaceProvider{path: t.TempDir()})
	o.SetRelatedSources(RelatedSources{Issues: func(context.Context) ([]domain.Issue, error) {
		return slices.Clone(*issues), nil
	}})
	require.NotNil(t, o.relatedEmb)
	return o
}

// relatedFileVectors reads the vector cache file of f as embedder name
// wrote it.
func relatedFileVectors(t *testing.T, f *relatedFixture, name string) map[string]memory.Vector {
	t.Helper()
	vecs, err := memory.ReadVectorCache(relatedVectorPath(f.cfg.WorkflowPath), name)
	require.NoError(t, err)
	return vecs
}

// embedderName is the name f's embeddings cache keys its vectors by.
func embedderName(f *relatedFixture) string { return f.o.relatedEmb.embedder.Name() }

// failuresFrom drains o's event channel and returns the failure records.
func failuresFrom(o *Orchestrator) []FailureRecord {
	var got []FailureRecord
	for len(o.events) > 0 {
		if ev := <-o.events; ev.Type == EventFailureRecorded {
			got = append(got, *ev.Failure)
		}
	}
	return got
}

// TestRelatedVectorsSurviveARestart: the index goroutine writes the vectors
// to .itervox/runtime/related-vectors.json (0600) after the pass that
// embedded them. A restarted daemon reads nothing in New; its index
// goroutine reads the file before its first build and reuses every vector
// without calling the endpoint, and the run's block still finds the issue
// that means the same.
func TestRelatedVectorsSurviveARestart(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	f.build(t)
	requests, _ := fake.counts("")
	require.Positive(t, requests)

	path := relatedVectorPath(f.cfg.WorkflowPath)
	assert.Equal(t, filepath.Join(filepath.Dir(f.cfg.WorkflowPath), ".itervox", "runtime", "related-vectors.json"), path)
	info, err := os.Stat(path)
	require.NoError(t, err, "written after the pass that embedded the issues")
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	assert.Len(t, relatedFileVectors(t, f, embedderName(f)), 13)

	o := restartedRelated(t, f, issues)
	assert.Zero(t, o.relatedEmb.cached(), "New reads no file")
	ctx, cancel := context.WithCancel(t.Context())
	o.startRelatedIndex(ctx) // the real index goroutine
	require.Eventually(t, func() bool { n, _ := o.relatedIdx.index().Vectors(); return n == 13 }, 5*time.Second, 5*time.Millisecond)
	cancel()
	o.relatedWg.Wait()
	after, _ := fake.counts("")
	assert.Equal(t, requests, after, "every vector came from the file")
	assert.Equal(t, 13, o.relatedEmb.cached())

	f.o = o
	p, entry := f.render(t)
	assert.Equal(t, embedBM25Block+"\n- ENG-21 · Fix rounding on invoices · Todo · similar in meaning", relatedBlockOf(p))
	assert.Equal(t, []string{"ENG-22", "ENG-21"}, entry.RelatedIDs)
	after, _ = fake.counts("")
	assert.Equal(t, requests, after)
}

// TestRelatedVectorFileReadOnceBeforeTheFirstBuild: the file is read by
// the first build only; a file changed afterwards is never read again
// (the next write replaces it).
func TestRelatedVectorFileReadOnceBeforeTheFirstBuild(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	f.build(t)
	o := restartedRelated(t, f, issues)
	o.buildRelatedIndexOnce(t.Context())
	require.Equal(t, 13, o.relatedEmb.cached())

	logs := captureSlog(t)
	require.NoError(t, os.WriteFile(relatedVectorPath(f.cfg.WorkflowPath), []byte("{not json"), 0o600))
	o.buildRelatedIndexOnce(t.Context())
	assert.NotContains(t, logs.String(), "vector cache unreadable", "read once")
	assert.Equal(t, 13, o.relatedEmb.cached())
}

// TestRelatedVectorFileCorruptIsIgnored: a corrupt file is an empty cache,
// with one warning, and never stops the build: every issue is embedded
// again and the file is written anew.
func TestRelatedVectorFileCorruptIsIgnored(t *testing.T) {
	logs := captureSlog(t)
	fake := newFakeEmbeddings(t)
	f, _ := newEmbedFixture(t, fake)
	path := relatedVectorPath(f.cfg.WorkflowPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"embedder":`), 0o600))

	f.build(t)
	assert.Equal(t, 1, strings.Count(logs.String(), "related-work vector cache unreadable"), logs.String())
	assert.Equal(t, 13, fake.distinctTexts(), "every issue embedded again")
	n, _ := f.o.relatedIdx.index().Vectors()
	assert.Equal(t, 13, n)
	assert.Len(t, relatedFileVectors(t, f, embedderName(f)), 13, "the file is written anew")
}

// TestRelatedVectorFileDropsVectorsOfAnotherSize: vectors whose size
// differs from the rest of the file's (another model behind the same
// name) are left out at load; their issues are embedded again, the others
// are reused.
func TestRelatedVectorFileDropsVectorsOfAnotherSize(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	f.build(t)
	name := embedderName(f)
	vecs := relatedFileVectors(t, f, name)
	require.Len(t, vecs, 13)
	textOf := func(identifier string) string {
		for _, is := range *issues {
			if is.Identifier == identifier {
				return related.EmbedText(is.Title, *orEmpty(is.Description))
			}
		}
		t.Fatalf("no issue %s", identifier)
		return ""
	}
	for _, id := range []string{"ENG-21", "ENG-22"} {
		key := memory.ContentKey(name, textOf(id))
		require.Contains(t, vecs, key)
		vecs[key] = memory.Quantize([]float32{1, 2, 3})
	}
	require.NoError(t, memory.WriteVectorCache(relatedVectorPath(f.cfg.WorkflowPath), name, vecs, 0o600))
	_, before21 := fake.counts(textOf("ENG-21"))
	_, before20 := fake.counts(textOf("ENG-20"))

	o := restartedRelated(t, f, issues)
	o.buildRelatedIndexOnce(t.Context())
	_, n21 := fake.counts(textOf("ENG-21"))
	_, n22 := fake.counts(textOf("ENG-22"))
	_, n20 := fake.counts(textOf("ENG-20"))
	assert.Equal(t, before21+1, n21, "a vector of another size is embedded again")
	assert.Equal(t, 2, n22)
	assert.Equal(t, before20, n20, "the others are reused")
	n, _ := o.relatedIdx.index().Vectors()
	assert.Equal(t, 13, n)
	for _, v := range relatedFileVectors(t, f, name) {
		assert.Len(t, v.Q, len(embedConcepts("")), "the file holds one size again")
	}
}

// TestRelatedVectorFileOfAnotherEmbedderReusesNothing: the file records
// its embedder and its keys include the embedder's name, so another model
// reuses no vector: every issue is embedded again, and the file is
// rewritten for the new model.
func TestRelatedVectorFileOfAnotherEmbedderReusesNothing(t *testing.T) {
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	f.build(t)
	oldName := embedderName(f)
	_, n := fake.counts(related.EmbedText("Fix rounding on invoices", "Invoice amounts round down."))
	require.Equal(t, 1, n)

	f.cfg.Memory.Embeddings.Model = "fake-2"
	o := restartedRelated(t, f, issues)
	o.buildRelatedIndexOnce(t.Context())
	_, n = fake.counts(related.EmbedText("Fix rounding on invoices", "Invoice amounts round down."))
	assert.Equal(t, 2, n, "embedded again for the other model")
	assert.Equal(t, 13, o.relatedEmb.cached())
	assert.Len(t, relatedFileVectors(t, f, o.relatedEmb.embedder.Name()), 13)
	assert.Empty(t, relatedFileVectors(t, f, oldName), "the old model's file was replaced")
}

// TestRelatedVectorFileStaysBounded: the file keeps at most
// relatedVectorFileMax vectors, those of the most recently active issues
// (the cache itself keeps them all), and a vector the idle rule drops
// leaves the file too.
func TestRelatedVectorFileStaysBounded(t *testing.T) {
	fileMax := relatedVectorFileMax
	t.Cleanup(func() { relatedVectorFileMax = fileMax })
	relatedVectorFileMax = 5

	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	f.build(t)
	assert.Equal(t, 13, f.o.relatedEmb.cached(), "the cache keeps every vector")
	name := embedderName(f)
	vecs := relatedFileVectors(t, f, name)
	require.Len(t, vecs, 5)
	embeddable := f.o.relatedIdx.index().Embeddable()
	require.Len(t, embeddable, 13)
	for _, e := range embeddable[:5] {
		assert.Contains(t, vecs, memory.ContentKey(name, e.Text), "%s is among the most recently active", e.Identifier)
	}
	o := restartedRelated(t, f, issues)
	o.buildRelatedIndexOnce(t.Context())
	assert.Equal(t, 13, o.relatedEmb.cached())
	for i, e := range embeddable {
		_, n := fake.counts(e.Text)
		if i < 5 {
			assert.Equal(t, 1, n, "%s: its vector came from the file", e.Identifier)
		} else {
			assert.Equal(t, 2, n, "%s: not in the file, embedded again", e.Identifier)
		}
	}
	requests, _ := fake.counts("")
	assert.Equal(t, 2, requests, "one request before the restart, one for the eight left")
	assert.Len(t, relatedFileVectors(t, f, name), 5, "still bounded after the restart")

	// The idle rule: an edited issue's old vector leaves the cache and the
	// file once no build asked for it in relatedVectorIdleBuilds builds.
	relatedVectorFileMax = fileMax
	f.o = o
	oldText := related.EmbedText("Fix rounding on invoices", "Invoice amounts round down.")
	oldKey := memory.ContentKey(name, oldText)
	for i := range *issues {
		if (*issues)[i].Identifier == "ENG-21" {
			(*issues)[i].Description = strp("Invoice amounts round up.")
		}
	}
	f.build(t)
	require.Contains(t, relatedFileVectors(t, f, name), oldKey, "kept while it may come back")
	for range relatedVectorIdleBuilds {
		f.build(t)
	}
	vecs = relatedFileVectors(t, f, name)
	assert.NotContains(t, vecs, oldKey, "dropped by the idle rule, from the file too")
	assert.Len(t, vecs, 13)
}

// TestRelatedVectorFileWriteFailureKeepsTheCache: a file that cannot be
// written leaves the cache as it was (the runs keep their vectors), is a
// warning and a RecentFailures record (persist / related_vectors) once per
// run of failures, and is written by the first build after it can be.
func TestRelatedVectorFileWriteFailureKeepsTheCache(t *testing.T) {
	logs := captureSlog(t)
	fake := newFakeEmbeddings(t)
	f, issues := newEmbedFixture(t, fake)
	o := restartedRelated(t, f, issues) // New wires the failure record
	path := relatedVectorPath(f.cfg.WorkflowPath)
	require.NoError(t, os.MkdirAll(path, 0o700)) // a directory where the file goes

	o.buildRelatedIndexOnce(t.Context())
	assert.Equal(t, 13, o.relatedEmb.cached(), "the cache is kept")
	n, _ := o.relatedIdx.index().Vectors()
	assert.Equal(t, 13, n)
	got := failuresFrom(o)
	require.Len(t, got, 1)
	assert.Equal(t, FailureKindPersist, got[0].Kind)
	assert.Equal(t, "related_vectors", got[0].Source)
	assert.Contains(t, got[0].Message, "related-work vector cache not written")
	const warn = `level=WARN msg="orchestrator: related-work vector cache not written`
	assert.Equal(t, 1, strings.Count(logs.String(), warn))

	o.buildRelatedIndexOnce(t.Context()) // tried again, still failing
	assert.Empty(t, failuresFrom(o), "once per run of failures")
	assert.Equal(t, 1, strings.Count(logs.String(), warn))
	assert.Equal(t, 13, o.relatedEmb.cached())

	require.NoError(t, os.Remove(path))
	o.buildRelatedIndexOnce(t.Context())
	assert.Len(t, relatedFileVectors(t, f, o.relatedEmb.embedder.Name()), 13, "written once it can be")
	requests, _ := fake.counts("")
	assert.Equal(t, 1, requests, "nothing was embedded again")
}

// TestRelatedVectorFileNotWrittenWithoutHybrid: with memory.search bm25
// related work has no embeddings, and nothing is read or written.
func TestRelatedVectorFileNotWrittenWithoutHybrid(t *testing.T) {
	f, _ := newEmbedFixture(t, nil)
	require.Nil(t, f.o.relatedEmb)
	f.build(t)
	_, err := os.Stat(filepath.Dir(relatedVectorPath(f.cfg.WorkflowPath)))
	assert.ErrorIs(t, err, os.ErrNotExist, "no runtime directory, no file")
}
