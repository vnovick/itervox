package memory

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/vnovick/itervox/internal/atomicfs"
)

// Vector is an embedding stored as int8 with one scale per vector: element
// i is Q[i] × Scale. Quantizing to int8 keeps the cache file about a quarter
// of float32's size; cosine similarity barely moves (the scale cancels).
type Vector struct {
	Q     []int8
	Scale float32
}

// Quantize turns a float vector into an int8 Vector: Scale is the largest
// absolute element over 127, each element is rounded to the nearest step.
// An all-zero (or empty) vector quantizes to zeros with scale 0.
func Quantize(v []float32) Vector {
	var maxAbs float64
	for _, x := range v {
		maxAbs = max(maxAbs, math.Abs(float64(x)))
	}
	out := Vector{Q: make([]int8, len(v))}
	if maxAbs == 0 || math.IsNaN(maxAbs) || math.IsInf(maxAbs, 0) {
		return out
	}
	scale := maxAbs / 127
	out.Scale = float32(scale)
	for i, x := range v {
		out.Q[i] = int8(max(-127, min(127, math.Round(float64(x)/scale))))
	}
	return out
}

// Floats returns the dequantized vector.
func (v Vector) Floats() []float32 {
	out := make([]float32, len(v.Q))
	for i, q := range v.Q {
		out[i] = float32(q) * v.Scale
	}
	return out
}

// Cosine is the cosine similarity of a and b, computed on the int8 values
// (the per-vector scales cancel). 0 when either is zero or their sizes
// differ.
func Cosine(a, b Vector) float64 {
	if len(a.Q) == 0 || len(a.Q) != len(b.Q) {
		return 0
	}
	var dot, na, nb int64
	for i := range a.Q {
		x, y := int64(a.Q[i]), int64(b.Q[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return float64(dot) / (math.Sqrt(float64(na)) * math.Sqrt(float64(nb)))
}

// ContentKey is the cache key of a text embedded by embedder: a hash of
// both, so an edited entry, another model or another server misses.
func ContentKey(embedder, text string) string {
	h := sha256.Sum256([]byte(embedder + "\x00" + text))
	return hex.EncodeToString(h[:16])
}

// embedderTag is what a cache file records about the embedder: a hash of
// its name (which may hold an endpoint URL), never the name itself.
func embedderTag(name string) string {
	h := sha256.Sum256([]byte(name))
	return hex.EncodeToString(h[:8])
}

// entryEmbedText is what an entry's embedding is computed from: its text
// and tags.
func entryEmbedText(e Entry) string {
	s := e.Text
	for _, t := range e.Tags {
		s += "\n" + t
	}
	return s
}

// maxQueryEmbedBytes bounds the issue text sent for a query embedding.
const maxQueryEmbedBytes = 4 << 10

// QueryText is the text a target's query embedding is computed from: the
// issue title, the start of its description and its labels. The profile is
// left out (it is not about the task). The same target always gives the
// same text, so a vector warmed off the event loop is found at dispatch.
func QueryText(t Target) string {
	s := t.Title
	if t.Description != "" {
		s += "\n" + t.Description
	}
	for _, l := range t.Labels {
		s += "\n" + l
	}
	return truncateBytes(s, maxQueryEmbedBytes)
}

// VectorCacheFile is the embeddings cache next to a memory file: runtime
// state (gitignored), rebuilt from the memory file when missing.
const VectorCacheFile = "memory-vectors.json"

// VectorCachePath is the cache file for a scope's memory file, "" when the
// scope has none.
func VectorCachePath(workflowPath string, scope Scope) string {
	p := PathFor(workflowPath, scope)
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), VectorCacheFile)
}

// vectorCacheVersion is the cache file format.
const vectorCacheVersion = 1

// maxVectorCacheBytes bounds the cache file read.
const maxVectorCacheBytes = 64 << 20

type vectorCacheJSON struct {
	Version  int                        `json:"version"`
	Embedder string                     `json:"embedder"`
	Vectors  map[string]vectorEntryJSON `json:"vectors"`
}

type vectorEntryJSON struct {
	Scale float32 `json:"s"`
	Q     string  `json:"q"`
}

// ReadVectorCache reads a vector cache file written for embedder: memory's
// (VectorCacheFile) or related work's, keyed by ContentKey. A missing file,
// another format or another embedder is an empty cache, never an error the
// caller must handle (the vectors are recomputed). A file that cannot be
// read or parsed, or one over 64 MiB, is an error and an empty cache.
func ReadVectorCache(path, embedder string) (map[string]Vector, error) {
	out := map[string]Vector{}
	if path == "" {
		return out, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("memory: vector cache: %w", err)
	}
	if info.Size() > maxVectorCacheBytes {
		return out, fmt.Errorf("memory: vector cache %s is over %d bytes", path, maxVectorCacheBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, fmt.Errorf("memory: vector cache: %w", err)
	}
	var f vectorCacheJSON
	if err := json.Unmarshal(raw, &f); err != nil {
		return out, fmt.Errorf("memory: vector cache %s: %w", path, err)
	}
	if f.Version != vectorCacheVersion || f.Embedder != embedderTag(embedder) {
		return out, nil
	}
	for k, v := range f.Vectors {
		b, err := base64.StdEncoding.DecodeString(v.Q)
		if err != nil {
			continue
		}
		q := make([]int8, len(b))
		for i, x := range b {
			q[i] = int8(x)
		}
		out[k] = Vector{Q: q, Scale: v.Scale}
	}
	return out, nil
}

// WriteVectorCache writes vecs as a vector cache file for embedder
// (atomicfs, under the package's write lock), creating its directory. The
// file records a hash of the embedder's name, never the name itself.
func WriteVectorCache(path, embedder string, vecs map[string]Vector, perm os.FileMode) error {
	if path == "" {
		return nil
	}
	f := vectorCacheJSON{Version: vectorCacheVersion, Embedder: embedderTag(embedder), Vectors: make(map[string]vectorEntryJSON, len(vecs))}
	for k, v := range vecs {
		b := make([]byte, len(v.Q))
		for i, x := range v.Q {
			b[i] = byte(x)
		}
		f.Vectors[k] = vectorEntryJSON{Scale: v.Scale, Q: base64.StdEncoding.EncodeToString(b)}
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("memory: vector cache: %w", err)
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("memory: vector cache: %w", err)
	}
	if err := atomicfs.WriteFile(path, raw, perm); err != nil {
		return fmt.Errorf("memory: write %s: %w", path, err)
	}
	return nil
}

// dimsSuffix names a requested vector size in an embedder name.
func dimsSuffix(d int) string {
	if d <= 0 {
		return ""
	}
	return "/" + strconv.Itoa(d)
}
