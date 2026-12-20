package server

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
)

// RelatedItemView is one issue in an issue's related work
// (docs/design/manager.md §3): titles and links only, each field redacted
// and bounded as a run's `## Related work` block prints it; never another
// issue's description or comments.
type RelatedItemView struct {
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	State      string `json:"state"`
	// URL is the issue's link; empty when unknown.
	URL string `json:"url,omitempty"`
	// PRURL / PRState are the issue's latest pull request and what became
	// of it (open, merged, closed, reverted); empty without one.
	PRURL   string `json:"prUrl,omitempty"`
	PRState string `json:"prState,omitempty"`
	// Live is set when an agent is running for the issue.
	Live bool `json:"live,omitempty"`
	// Kind is the signal that picked the issue: declared, files, answer or
	// text. Reason says why in a few words ("blocks this", "also edits
	// src/export.ts", "shares: export, csv").
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// RelatedResponse is GET /api/v1/issues/{identifier}/related: the items a
// run of the issue dispatched now would get.
type RelatedResponse struct {
	Identifier string `json:"identifier"`
	// Enabled is related.enabled. Ready is set once the index behind it has
	// been built; before that the list is empty.
	Enabled bool `json:"enabled"`
	Ready   bool `json:"ready"`
	// Unavailable is set when the issue is neither running nor indexed and
	// the tracker did not answer for it: Items then hold only the links
	// known locally (declared blockers and dependencies), so the list may
	// be incomplete. Left out when the answer is complete.
	Unavailable bool              `json:"unavailable,omitempty"`
	Items       []RelatedItemView `json:"items"`
}

// RelatedClient backs GET /api/v1/issues/{identifier}/related. It runs on
// the HTTP goroutine and must not wait for the orchestrator's event loop.
type RelatedClient interface {
	Related(ctx context.Context, identifier string) RelatedResponse
}

// handleIssueRelated serves GET /api/v1/issues/{identifier}/related.
func (s *Server) handleIssueRelated(w http.ResponseWriter, r *http.Request) {
	if s.related == nil {
		writeError(w, http.StatusServiceUnavailable, "not_supported", "related work is not available")
		return
	}
	id := chi.URLParam(r, "identifier")
	resp := s.related.Related(r.Context(), id)
	resp.Identifier = id
	if resp.Items == nil {
		resp.Items = []RelatedItemView{}
	}
	writeJSON(w, http.StatusOK, resp)
}
