package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// needs_person.go — needs-person items and PR lanes (#389) on the API.
// A needs-person item waits on a person without pausing its issue (a PR
// lane's round cap, or a run's <!-- itervox:needs-person --> marker, #387,
// raises one); it is in the snapshot (needsPerson, and a needs-person row of
// the Needs you lane) and leaves when a new head replaces the one it names,
// when its issue turns terminal, or when an operator dismisses or answers it
// here. The PR lanes are a read-only summary (prLanes).

// NeedsPersonRow is one needs-person item (StateSnapshot.NeedsPerson).
type NeedsPersonRow struct {
	// Key is the item's key, the handle of its dismiss route.
	Key        string `json:"key"`
	Identifier string `json:"identifier"`
	// Kind is what the item is about: for a round cap, the capped kind
	// (a check name, review, conflict, push, or a trigger type).
	Kind string `json:"kind"`
	// Text is the daemon's sentence (a round cap) or the run's marker text
	// (bounded, redacted; #387).
	Text string `json:"text"`
	// RunID is the run whose output raised the item (#387).
	RunID string `json:"runId,omitempty"`
	// Answer is a person's answer not posted yet: AnswerPending while it is
	// being posted, AnswerError when the post failed (the item can be
	// answered again; the answer is kept, never lost).
	Answer        string    `json:"answer,omitempty"`
	AnswerPending bool      `json:"answerPending,omitempty"`
	AnswerError   string    `json:"answerError,omitempty"`
	PRURL         string    `json:"prUrl,omitempty"`
	HeadSHA       string    `json:"headSha,omitempty"`
	RaisedAt      time.Time `json:"raisedAt"`
	// Source is what raised it ("pr_lane_cap", "run_output").
	Source string `json:"source"`
}

// PRLaneRow is one PR lane on one pull request (StateSnapshot.PRLanes): a
// read-only summary of the lane's state.
type PRLaneRow struct {
	Lane       string `json:"lane"`
	PRURL      string `json:"prUrl"`
	Identifier string `json:"identifier"`
	// Pending is how many events wait for the lane's next run.
	Pending int `json:"pending"`
	// RunID is the lane's live run; Queued is true while its next run waits
	// in the automation queue.
	RunID  string `json:"runId,omitempty"`
	Queued bool   `json:"queued,omitempty"`
	// Rounds are the rounds per kind since the last person's push, and
	// RoundsTotal their count (a run counts once).
	Rounds      map[string]int `json:"rounds,omitempty"`
	RoundsTotal int            `json:"roundsTotal,omitempty"`
	// LastHead is the newest head the lane saw; OwnHead the head its last
	// round left.
	LastHead string `json:"lastHead,omitempty"`
	OwnHead  string `json:"ownHead,omitempty"`
	// RunsOnHead is how many lane runs started on LastHead.
	RunsOnHead int `json:"runsOnHead,omitempty"`
	// CappedEvents / OncePerHeadSkips / PendingDropped count the events a
	// round cap stopped, once_per_head skipped and the pending bound
	// dropped.
	CappedEvents     int       `json:"cappedEvents,omitempty"`
	OncePerHeadSkips int       `json:"oncePerHeadSkips,omitempty"`
	PendingDropped   int       `json:"pendingDropped,omitempty"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// NeedsPersonDismisser is optionally implemented by the orchestrator client
// (#389): POST /api/v1/issues/{identifier}/needs-person/{key}/dismiss
// clears one needs-person item. It returns ErrBusy when the event channel
// is full and ErrNeedsPersonNotFound when the issue has no such item.
type NeedsPersonDismisser interface {
	DismissNeedsPerson(identifier, key string) error
}

// ErrNeedsPersonNotFound is NeedsPersonDismisser's "no such item" (→ 404).
var ErrNeedsPersonNotFound = errors.New("server: no such needs-person item")

// handleDismissNeedsPerson serves POST
// /api/v1/issues/{identifier}/needs-person/{key}/dismiss (operator): the
// item leaves the Needs you lane; the issue's runs are not touched.
func (s *Server) handleDismissNeedsPerson(w http.ResponseWriter, r *http.Request) {
	identifier := chi.URLParam(r, "identifier")
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	dismisser, ok := s.client.(NeedsPersonDismisser)
	if !ok {
		writeError(w, http.StatusNotImplemented, "not_supported", "needs-person items are not available")
		return
	}
	if key == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "an item key is required")
		return
	}
	if err := dismisser.DismissNeedsPerson(identifier, key); err != nil {
		if errors.Is(err, ErrNeedsPersonNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "issue "+identifier+" has no needs-person item "+key)
			return
		}
		writeBusyOr404(w, err, "not_found", "issue "+identifier+": "+err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "identifier": identifier, "key": key})
}

// NeedsPersonAnswerer is optionally implemented by the orchestrator client
// (#387): POST /api/v1/issues/{identifier}/needs-person/{key}/answer
// answers one needs-person item: the answer is posted on the issue and the
// item leaves the lane once the post succeeded (a failed post shows it
// again with answerError). It returns ErrNeedsPersonAnswer for an empty or
// too-long answer, ErrNeedsPersonNotFound when the issue has no such item,
// ErrNeedsPersonAnswerPending while its answer is being posted and ErrBusy
// when the event channel is full.
type NeedsPersonAnswerer interface {
	AnswerNeedsPerson(identifier, key, answer string) error
}

// ErrNeedsPersonAnswerPending is NeedsPersonAnswerer's "the previous
// answer is still being posted" (→ 409).
var ErrNeedsPersonAnswerPending = errors.New("server: the needs-person item's answer is being posted")

// ErrNeedsPersonAnswer is NeedsPersonAnswerer's refused answer (→ 400).
var ErrNeedsPersonAnswer = errors.New("server: a needs-person answer must be 1 to 8000 bytes")

// handleAnswerNeedsPerson serves POST
// /api/v1/issues/{identifier}/needs-person/{key}/answer (operator), body
// {"message": "..."}: the answer is posted on the issue and the item leaves
// the Needs you lane once it is; the issue's runs are not touched.
func (s *Server) handleAnswerNeedsPerson(w http.ResponseWriter, r *http.Request) {
	identifier := chi.URLParam(r, "identifier")
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	answerer, ok := s.client.(NeedsPersonAnswerer)
	if !ok {
		writeError(w, http.StatusNotImplemented, "not_supported", "needs-person items are not available")
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
		return
	}
	if key == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "an item key is required")
		return
	}
	if strings.TrimSpace(body.Message) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "message is required")
		return
	}
	if err := answerer.AnswerNeedsPerson(identifier, key, body.Message); err != nil {
		switch {
		case errors.Is(err, ErrNeedsPersonAnswer):
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		case errors.Is(err, ErrNeedsPersonNotFound):
			writeError(w, http.StatusNotFound, "not_found", "issue "+identifier+" has no needs-person item "+key)
		case errors.Is(err, ErrNeedsPersonAnswerPending):
			writeError(w, http.StatusConflict, "answer_pending", "the item's answer is still being posted")
		default:
			writeBusyOr404(w, err, "not_found", "issue "+identifier+": "+err.Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "identifier": identifier, "key": key})
}
