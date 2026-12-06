package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/memory"
)

// MemorySearcher is optionally implemented by the MemoryClient: the
// read-only memory_search a running agent calls through its action grant.
type MemorySearcher interface {
	// SearchMemory ranks the active memory entries in scope for profile
	// against query exactly like run selection (BM25, fused with embeddings
	// when hybrid search is on) and returns the best limit (1..20), text
	// redacted.
	SearchMemory(ctx context.Context, query, profile string, limit int) MemorySearchView
}

// MemorySearchView is POST /api/v1/agent-actions/{identifier}/memory-search.
type MemorySearchView struct {
	// Search is how the entries were ranked: "bm25" or "hybrid".
	Search  string              `json:"search"`
	Results []MemorySearchEntry `json:"results"`
	// Partial is set when a memory file could not be read or parsed: the
	// results come from the other file only. Unreadable names its scopes.
	Partial    bool           `json:"partial,omitempty"`
	Unreadable []memory.Scope `json:"unreadable,omitempty"`
}

// MemorySearchEntry is one memory search result.
type MemorySearchEntry struct {
	ID   string      `json:"id"`
	Type memory.Type `json:"type"`
	Text string      `json:"text"`
	Tags []string    `json:"tags,omitempty"`
	// Score is the entry's relevance, comparable only within one search.
	Score float64 `json:"score"`
}

// memorySearchDefaultLimit is the limit when the request names none.
const memorySearchDefaultLimit = 5

// handleAgentMemorySearch is POST
// /api/v1/agent-actions/{identifier}/memory-search: body {"query": "...",
// "limit": N}. Gated by the run's action grant (action memory_search); the
// grant's profile scopes the entries, as the run's own memory block was.
// Read-only: it never records usage.
func (s *Server) handleAgentMemorySearch(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.validateAgentActionRequest(w, r, config.AgentActionMemorySearch)
	if !ok {
		return
	}
	searcher, ok := s.memory.(MemorySearcher)
	if s.memory == nil || !ok {
		writeError(w, http.StatusServiceUnavailable, "memory_unavailable", "memory is not configured")
		return
	}
	var body struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	query := strings.TrimSpace(body.Query)
	if query == "" || len(query) > memory.MaxSearchQueryBytes {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "query is required (at most 2000 bytes)", "query")
		return
	}
	limit := body.Limit
	if limit == 0 {
		limit = memorySearchDefaultLimit
	}
	if limit < 1 || limit > memory.MaxSearchLimit {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 20", "limit")
		return
	}
	out := searcher.SearchMemory(r.Context(), query, grant.Profile, limit)
	if out.Results == nil {
		out.Results = []MemorySearchEntry{}
	}
	writeJSON(w, http.StatusOK, out)
}
