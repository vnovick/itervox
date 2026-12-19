package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
)

// Embedder turns texts into vectors. The HTTP embedder below talks to an
// OpenAI-compatible server; a built-in static embedder can implement the
// same interface later without touching selection.
type Embedder interface {
	// Name identifies the embedder and its model: cached vectors are keyed
	// by it, so a different model never reuses another's vectors.
	Name() string
	// Embed returns one vector per text, in order. It must honour ctx.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// HTTPEmbedder calls an OpenAI-compatible embeddings endpoint
// (POST {"model", "input": [...], "dimensions"?} → {"data": [{"index",
// "embedding"}]}), such as a local Ollama, llama.cpp or LM Studio server.
type HTTPEmbedder struct {
	Endpoint   string
	Model      string
	Dimensions int
	// APIKey, when set, is sent as a bearer token.
	APIKey string
	// Client defaults to a plain http.Client; the caller's context bounds
	// each call.
	Client *http.Client
}

// NewHTTPEmbedder builds the embedder memory.embeddings configures, nil
// when no endpoint is set.
func NewHTTPEmbedder(c config.MemoryEmbeddingsConfig) *HTTPEmbedder {
	if c.Endpoint == "" {
		return nil
	}
	return &HTTPEmbedder{Endpoint: c.Endpoint, Model: c.Model, Dimensions: c.Dimensions, APIKey: c.APIKey}
}

// Name implements Embedder.
func (h *HTTPEmbedder) Name() string {
	return "http:" + h.Endpoint + "#" + h.Model + dimsSuffix(h.Dimensions)
}

// maxEmbedResponseBytes bounds an embeddings response.
const maxEmbedResponseBytes = 32 << 20

// errEmbed marks an embeddings failure (bad status, bad body).
var errEmbed = errors.New("memory: embeddings")

// Embed implements Embedder.
func (h *HTTPEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body := map[string]any{"input": texts}
	if h.Model != "" {
		body["model"] = h.Model
	}
	if h.Dimensions > 0 {
		body["dimensions"] = h.Dimensions
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errEmbed, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errEmbed, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if h.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+h.APIKey)
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err // a context error stays recognisable (timeout)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%w: status %d", errEmbed, resp.StatusCode)
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEmbedResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", errEmbed, err)
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("%w: %d vectors for %d inputs", errEmbed, len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	dims := -1
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(texts) || vecs[d.Index] != nil || len(d.Embedding) == 0 {
			return nil, fmt.Errorf("%w: malformed data entry", errEmbed)
		}
		if dims >= 0 && len(d.Embedding) != dims {
			return nil, fmt.Errorf("%w: vectors of different sizes", errEmbed)
		}
		dims = len(d.Embedding)
		vecs[d.Index] = d.Embedding
	}
	return vecs, nil
}

// fallbackReason classifies an embeddings error for the fallback counter.
func fallbackReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Client.Timeout") {
		return "timeout"
	}
	return "error"
}

// EmbedWithin makes one embeddings request for texts, bounded by timeout,
// and checks that it returned one vector per text. On a failure it returns
// the error and its fallback reason, "timeout" or "error". It counts and
// logs nothing: memory search and related work count their own fallbacks.
// Never on the event loop.
func EmbedWithin(ctx context.Context, e Embedder, texts []string, timeout time.Duration) ([][]float32, string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	vecs, err := e.Embed(cctx, texts)
	if err == nil && len(vecs) != len(texts) {
		err = errEmbed
	}
	if err != nil {
		reason := fallbackReason(err)
		if cctx.Err() != nil {
			reason = "timeout"
		}
		return nil, reason, err
	}
	return vecs, "", nil
}
