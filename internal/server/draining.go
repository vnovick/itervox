package server

import (
	"errors"
	"net/http"
)

// writeDrainingConflict writes 409 {"code":"draining"} when err is
// ErrDraining (CORE-057), or 409 {"code":"halted"} when it is ErrHalted
// (#375), and reports whether it did. The request was refused, not queued:
// the daemon is shutting down or reloading, or halted, and admits no new
// work.
func writeDrainingConflict(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, ErrDraining):
		writeError(w, http.StatusConflict, "draining",
			"daemon is draining for shutdown or reload; not admitting new work — retry once it is back")
	case errors.Is(err, ErrHalted):
		writeError(w, http.StatusConflict, "halted", haltedMessage)
	default:
		return false
	}
	return true
}

// haltedMessage answers work refused while the daemon is halted (#375).
const haltedMessage = "the daemon is halted: nothing starts until itervox resume"
