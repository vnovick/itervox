package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// #375: halt every agent now, and stop one agent with a reason.

// handleHalt serves POST /api/v1/halt {"reason":"…"} (#375): all dispatch
// pauses and every running worker is cancelled now. 200
// {"dispatchPaused":{…,"halt":true}} once the event loop applied it.
func (s *Server) handleHalt(w http.ResponseWriter, r *http.Request) {
	hc, ok := s.dispatch.(HaltClient)
	if s.dispatch == nil || !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "halt is not available")
		return
	}
	reason, ok := readStopReason(w, r)
	if !ok {
		return
	}
	row, err := hc.Halt(r.Context(), reason, requestActor(r))
	s.writePauseResult(w, row, err)
}

// readStopReason reads the optional {"reason":"…"} body of a halt or a
// stop (#375), bounded like a pause reason. It writes the 400 itself.
func readStopReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return "", false
		}
	}
	reason := strings.TrimSpace(body.Reason)
	if len(reason) > pauseReasonMaxBytes {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "reason is longer than 500 bytes", "reason")
		return "", false
	}
	return reason, true
}

// requestActor names who sent r (#375): the principal, or, for the hub's
// own member token, the person the hub names in HubCallerHeader
// ("hub:<name>"). Never a secret.
func requestActor(r *http.Request) string {
	p, ok := principalFrom(r.Context())
	if !ok {
		return ""
	}
	if p.isHub() {
		if name, ok := hubCallerName(r.Header.Get(HubCallerHeader)); ok {
			return "hub:" + name
		}
	}
	return p.actor()
}

// handleCancelIssue cancels the running worker for the given issue
// identifier. An optional {"reason":"…"} body (#375) is recorded on the
// paused issue with who asked.
func (s *Server) handleCancelIssue(w http.ResponseWriter, r *http.Request) {
	identifier := chi.URLParam(r, "identifier")
	reason, ok := readStopReason(w, r)
	if !ok {
		return
	}
	var err error
	if st, ok := s.client.(IssueStopper); ok && reason != "" {
		err = st.StopIssue(identifier, reason, requestActor(r))
	} else {
		err = s.client.CancelIssue(identifier)
	}
	if err != nil {
		writeBusyOr404(w, err, "not_running", "issue "+identifier+" is not running")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true, "identifier": identifier})
}
