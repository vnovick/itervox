package orchestrator

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/logging"
)

// #375 — the halt lever, and a person's stop of one issue with a reason.
//
// A halt is the daemon-wide dispatch pause (#213) with Halt set. It closes
// every admission path the pause closes (dispatch, retries, reviewers;
// automations and PR-event triggers queue; replies to waiting questions
// wait) and, in the same event-loop turn, cancels every running worker at
// once, with no drain, through the path a person's Pause takes: the
// agent's process group is killed and the issue paused (reason halted)
// with its workspace, branch and handoffs kept. The halt is persisted
// before any worker is cancelled, so a crash or a restart comes back
// halted. A plain pause never downgrades it and it never expires: only
// ResumeDispatch ends it, and the issues it stopped stay paused until each
// one is resumed. Off the loop, Halted keeps the planner, the dependency
// analyzer and the lesson and brief drafts from starting an agent turn.

// FeedHalted is the feed event of a halt: who (actor), why (reason) and
// the identifiers of the workers it stopped.
const FeedHalted = "halted"

// FeedIssueStopped records a person's stop of one issue that carried a
// reason: who (actor) and why (reason). Never agent output.
const FeedIssueStopped = "issue_stopped"

// maxHaltStopped bounds the identifiers a halt records.
const maxHaltStopped = 200

// PauseNote is a person's note on a paused issue (#375): why it was
// stopped, by whom and when. Event-loop state (State.PauseNotes), persisted
// beside the pause reasons and cleared with the pause (clearPauseReason).
type PauseNote struct {
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// newPauseNote is a note with its reason redacted and bounded and its actor
// bounded to one short line.
func newPauseNote(reason, by string, at time.Time) PauseNote {
	return PauseNote{Reason: sanitizeFailureMessage(reason), By: sanitizeActor(by), At: at.UTC()}
}

// sanitizeActor bounds who asked to one short redacted line.
func sanitizeActor(by string) string {
	by = strings.Join(strings.Fields(logging.RedactString(by)), " ")
	return sanitizeFailureField(by)
}

// stopNoteSet carries a person's note from the goroutine that asks for a
// stop (an HTTP handler) to the event loop that pauses the issue: the loop
// takes it when the run's exit (or the retry's cancel) arrives.
type stopNoteSet struct {
	mu    sync.Mutex
	notes map[string]PauseNote
}

func (s *stopNoteSet) put(identifier string, note PauseNote) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notes == nil {
		s.notes = make(map[string]PauseNote, 1)
	}
	s.notes[identifier] = note
}

func (s *stopNoteSet) take(identifier string) (PauseNote, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notes[identifier]
	delete(s.notes, identifier)
	return n, ok
}

func (s *stopNoteSet) drop(identifier string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.notes, identifier)
}

// Halt halts the daemon (#375): all dispatch pauses until ResumeDispatch
// and every running worker is cancelled now. reason and by (who asked: the
// API principal, or the person a hub action names) are redacted. Safe from
// any goroutine; returns the halt the loop applied, once it is on disk, so
// a restart right after (systemd's Restart=always, kill -9) comes back
// halted. A failed write leaves the halt in effect, logged and recorded
// as a failure; it is retried like any ledger write.
func (o *Orchestrator) Halt(ctx context.Context, reason, by string) (DispatchPause, error) {
	p, err := o.setDispatchPause(ctx, dispatchPauseRequest{pause: true, halt: true, reason: reason, by: by})
	if err != nil || o.dispatchPauseFile == "" {
		return p, err
	}
	if ferr := o.ledger(ledgerDispatchPause).flush(); ferr != nil {
		slog.Warn("orchestrator: the halt is in effect but not saved yet; a restart now would not keep it", "error", ferr)
	}
	return p, nil
}

// Halted reports whether the published snapshot shows a halt. For readers
// off the event loop (the planner, the dependency analyzer), which then
// start no agent turn.
func (o *Orchestrator) Halted() bool {
	o.snapMu.RLock()
	defer o.snapMu.RUnlock()
	return o.lastSnap.DispatchPaused.Halt
}

// StopIssue is CancelIssue with a person's note (#375): the reason and who
// asked are recorded on the paused issue and in the feed (issue_stopped).
// An empty reason records nothing extra. Safe from any goroutine.
func (o *Orchestrator) StopIssue(identifier, reason, by string) error {
	if strings.TrimSpace(reason) == "" {
		return o.CancelIssue(identifier)
	}
	o.stopNotes.put(identifier, newPauseNote(reason, by, time.Now()))
	err := o.CancelIssue(identifier)
	if err != nil {
		o.stopNotes.drop(identifier)
	}
	return err
}

// recordStopNote moves a pending note onto the paused issue and records it
// in the feed. Event loop only.
func (o *Orchestrator) recordStopNote(state *State, identifier string, halted bool) {
	note, ok := o.stopNotes.take(identifier)
	if !ok {
		return
	}
	if state.PauseNotes == nil {
		state.PauseNotes = make(map[string]PauseNote, 1)
	}
	state.PauseNotes[identifier] = note
	if !halted { // the halt's own feed event names every issue it stopped
		o.emitFeed(state, FeedIssueStopped, identifier, FeedPayload{Reason: note.Reason, Actor: note.By})
	}
}

// haltDispatch applies a halt. Event loop only. The halt is persisted
// before any worker is cancelled. A second halt keeps the first one's
// reason, actor and start, and cancels only what still runs.
func (o *Orchestrator) haltDispatch(state *State, reason, by string, now time.Time) {
	cur := state.DispatchPaused
	next := cur
	if !cur.Halt {
		next = DispatchPause{Active: true, Halt: true, Reason: sanitizeFailureMessage(reason),
			By: sanitizeActor(by), PausedAt: now.UTC()}
	}
	running := make([]*RunEntry, 0, len(state.Running))
	for _, e := range state.Running {
		if e != nil && e.Issue.Identifier != "" {
			running = append(running, e)
		}
	}
	slices.SortFunc(running, func(a, b *RunEntry) int { return strings.Compare(a.Issue.Identifier, b.Issue.Identifier) })
	stopped := make([]string, 0, len(running))
	for _, e := range running {
		stopped = append(stopped, e.Issue.Identifier)
	}
	next.Stopped = mergeStopped(cur.Stopped, stopped, cur.Halt)
	state.DispatchPaused = next
	o.saveDispatchPauseToDisk(state)

	for _, e := range running {
		ident := e.Issue.Identifier
		o.stopNotes.put(ident, PauseNote{Reason: next.Reason, By: next.By, At: now.UTC()})
		o.userCancelledMu.Lock()
		o.userCancelledIDs[ident] = struct{}{}
		o.userCancelledMu.Unlock()
		if e.WorkerCancel != nil {
			e.WorkerCancel()
		} else {
			o.cancelRunningWorker(ident, nil)
		}
	}
	if !cur.Halt || len(stopped) > 0 {
		o.emitFeed(state, FeedHalted, "", FeedPayload{Reason: next.Reason, Actor: next.By,
			Identifiers: stopped[:min(len(stopped), maxHaltStopped)], Count: len(stopped)})
	}
	slog.Warn("orchestrator: halted — every running agent cancelled, nothing starts until resumed",
		"reason", next.Reason, "by", next.By, "stopped", stopped)
}

// mergeStopped adds now to the identifiers an earlier halt (when keep)
// already stopped, without duplicates, bounded to maxHaltStopped.
func mergeStopped(prev, now []string, keep bool) []string {
	var out []string
	if keep {
		out = append(out, prev...)
	}
	for _, id := range now {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > maxHaltStopped {
		out = out[:maxHaltStopped]
	}
	return out
}

// haltedRun reports whether the halt in state stopped identifier.
func haltedRun(state *State, identifier string) bool {
	return state.DispatchPaused.Halt && slices.Contains(state.DispatchPaused.Stopped, identifier)
}
