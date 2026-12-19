package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vnovick/itervox/internal/config"
)

// InputSuggestionView is a waiting question's drafted answer
// (docs/design/manager.md §4.4): the text a person can send as it is or
// edit, and the items it relied on. It rides on the input-required row,
// the "Needs you" row and the run context. Every surface that shows it
// sends the answer through the ordinary reply paths; a draft never answers
// anything itself.
type InputSuggestionView struct {
	Text      string    `json:"text"`
	Sources   []string  `json:"sources,omitempty"`
	DraftedBy string    `json:"draftedBy,omitempty"`
	DraftedAt time.Time `json:"draftedAt,omitzero"`
}

// InputSuggestionRequest is a drafted answer as the suggest_input action
// hands it to the daemon.
type InputSuggestionRequest struct {
	Text    string
	Sources []string
	// Profile and RunSessionID name the drafting run (from its grant).
	Profile      string
	RunSessionID string
}

// InputSuggester is implemented by a Client that can attach a drafted
// answer to an issue's waiting question (the event loop decides): it
// returns ErrSuggestionInvalid for an empty or oversized draft,
// ErrSuggestionExists when the question already has a draft, ErrBusy when
// the daemon cannot take it now, and nil once it is queued.
type InputSuggester interface {
	SuggestInput(identifier string, s InputSuggestionRequest) error
}

// ErrSuggestionInvalid is the InputSuggester error for a draft the daemon
// refuses (empty, longer than 3000 characters, or too many sources).
var ErrSuggestionInvalid = errors.New("server: invalid drafted answer")

// ErrSuggestionExists is the InputSuggester error for a question that
// already has a drafted answer: a question takes one draft.
var ErrSuggestionExists = errors.New("server: the question already has a drafted answer")

// handleAgentSuggestInput is POST
// /api/v1/agent-actions/{identifier}/suggest-input: body {"text": "...",
// "sources": ["DEMO-12", "https://…"]}. Gated by the run's action grant
// (action suggest_input). It attaches a draft to the issue's waiting
// question for a person to send; it never answers or resumes anything.
// 202 once queued; 409 when the question already has a draft.
func (s *Server) handleAgentSuggestInput(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.validateAgentActionRequest(w, r, config.AgentActionSuggestInput)
	if !ok {
		return
	}
	suggester, ok := s.client.(InputSuggester)
	if !ok {
		writeError(w, http.StatusNotImplemented, "not_supported", "drafted answers are not supported by this daemon")
		return
	}
	var body struct {
		Text    string   `json:"text"`
		Sources []string `json:"sources"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil || strings.TrimSpace(body.Text) == "" {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "text is required", "text")
		return
	}
	identifier := chi.URLParam(r, "identifier")
	err := suggester.SuggestInput(identifier, InputSuggestionRequest{
		Text: body.Text, Sources: body.Sources, Profile: grant.Profile, RunSessionID: grant.RunSessionID,
	})
	switch {
	case errors.Is(err, ErrSuggestionInvalid):
		writeError(w, http.StatusBadRequest, "bad_request", strings.TrimPrefix(err.Error(), "server: "))
		return
	case errors.Is(err, ErrSuggestionExists):
		writeError(w, http.StatusConflict, "already_drafted", "the question already has a drafted answer; a question takes one draft")
		return
	case err != nil:
		writeBusyOr404(w, err, "not_found", "issue "+identifier+" is not waiting for input")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "identifier": identifier})
}
