package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/logging"
)

// knowledge.go — the project brief.
//
//	GET  /api/v1/knowledge                 viewer   briefs, stale sections, proposals
//	POST /api/v1/knowledge/refresh         operator refresh one project ({"slug"}) or all
//	POST /api/v1/knowledge/{slug}/approve  operator the proposal becomes the brief
//	POST /api/v1/knowledge/{slug}/reject   operator discard the proposal
//
// None of these travel on the shared SSE frame: the Memory page's Knowledge
// tab fetches them. Brief and proposal text is tracker text, redacted
// before it was written.

// KnowledgeResponse is GET /api/v1/knowledge.
type KnowledgeResponse struct {
	// Enabled is knowledge.enabled.
	Enabled bool `json:"enabled"`
	// Supported is whether the tracker can read project context (Linear).
	Supported bool                    `json:"supported"`
	Projects  []knowledge.ProjectView `json:"projects"`
}

// KnowledgeClient backs the project brief endpoints. cmd/itervox adapts the
// knowledge files and the orchestrator; no method blocks on the event loop.
type KnowledgeClient interface {
	Knowledge() KnowledgeResponse
	// ApproveKnowledge / RejectKnowledge act on slug's pending proposal:
	// knowledge.ErrNoProposal when there is none, knowledge.ErrBadSlug for
	// a slug that cannot name a file.
	ApproveKnowledge(slug string) (knowledge.Proposal, error)
	RejectKnowledge(slug string) (knowledge.Proposal, error)
	// RefreshKnowledge asks for slug's refresh ("" for every project):
	// ErrBusy when the event channel is full, knowledge.ErrRefreshUnavailable
	// when the daemon cannot refresh briefs.
	RefreshKnowledge(slug string) error
}

// KnowledgeDecision is the approve/reject response.
type KnowledgeDecision struct {
	Slug      string `json:"slug"`
	Decision  string `json:"decision"`
	DraftedBy string `json:"draftedBy,omitempty"`
	BriefPath string `json:"briefPath,omitempty"`
}

func (s *Server) handleListKnowledge(w http.ResponseWriter, _ *http.Request) {
	if s.knowledge == nil {
		writeError(w, http.StatusServiceUnavailable, "not_supported", "project briefs are not available")
		return
	}
	resp := s.knowledge.Knowledge()
	if resp.Projects == nil {
		resp.Projects = []knowledge.ProjectView{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRefreshKnowledge(w http.ResponseWriter, r *http.Request) {
	if s.knowledge == nil {
		writeError(w, http.StatusServiceUnavailable, "not_supported", "project briefs are not available")
		return
	}
	var body struct {
		Slug string `json:"slug"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}
	switch err := s.knowledge.RefreshKnowledge(body.Slug); {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]string{"slug": body.Slug})
	case errors.Is(err, knowledge.ErrBadSlug):
		writeErrorWithField(w, http.StatusBadRequest, "bad_slug", "not a valid project slug", "slug")
	case errors.Is(err, knowledge.ErrRefreshUnavailable):
		writeError(w, http.StatusConflict, "knowledge_unavailable",
			"project briefs are off (knowledge.enabled) or the tracker cannot read project context")
	default:
		writeBusyOr404(w, err, "not_found", "the refresh could not be requested")
	}
}

func (s *Server) handleApproveKnowledge(w http.ResponseWriter, r *http.Request) {
	s.decideKnowledge(w, r, "approved")
}

func (s *Server) handleRejectKnowledge(w http.ResponseWriter, r *http.Request) {
	s.decideKnowledge(w, r, "rejected")
}

func (s *Server) decideKnowledge(w http.ResponseWriter, r *http.Request, decision string) {
	if s.knowledge == nil {
		writeError(w, http.StatusServiceUnavailable, "not_supported", "project briefs are not available")
		return
	}
	slug := chi.URLParam(r, "slug")
	act := s.knowledge.RejectKnowledge
	if decision == "approved" {
		act = s.knowledge.ApproveKnowledge
	}
	p, err := act(slug)
	switch {
	case err == nil:
		out := KnowledgeDecision{Slug: slug, Decision: decision, DraftedBy: p.DraftedBy}
		if decision == "approved" {
			out.BriefPath = knowledge.BriefRelPath(slug)
		}
		writeJSON(w, http.StatusOK, out)
	case errors.Is(err, knowledge.ErrBadSlug):
		writeErrorWithField(w, http.StatusBadRequest, "bad_slug", "not a valid project slug", "slug")
	case errors.Is(err, knowledge.ErrNoProposal):
		writeError(w, http.StatusNotFound, "no_proposal", "this project has no proposal waiting")
	default:
		writeError(w, http.StatusInternalServerError, "knowledge_write_failed", logging.RedactString(err.Error()))
	}
}
