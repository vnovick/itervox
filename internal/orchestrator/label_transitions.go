package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/tracker"
)

// #368 — label transitions: tracker.label_transitions swaps an issue's
// labels when it enters a state, written by the daemon itself, with no
// agent run (so a terminal state such as Done is allowed).
//
// State.LabelWatch holds the issues the transitions watch, by tracker ID:
//   - Managed issues: startRun records every worker or reviewer run's issue
//     (Managed). Only the event loop sets Managed, from its own dispatch, so
//     neither an agent nor a tracker label can make an issue managed;
//     only_managed (the default) transitions require it.
//   - With a transition that sets only_managed: false, also every issue the
//     candidate poll offers (unmanaged).
//
// A watched issue's state is observed from what the daemon already reads:
// each accepted candidate poll (free), and, for watched issues the poll no
// longer offers that are not in a terminal state (moved to Done or to
// review since the last poll), one batched by-ID read per
// labelWatchReadInterval (never a list of terminal issues, see #155). A
// state differing from the recorded one is an entry into it: when a
// transition's on_state matches, the edit is owed (Owed, OwedAt). The first
// sight of an issue is a baseline, not an entry.
//
// An owed edit is applied off the loop: the issue's state is read again by
// ID, and only while it is still in the owed state are the labels edited
// through tracker.LabelEditor (idempotent by name); a later move supersedes
// it. A failed write stays owed and is retried with backoff (logged, and
// recorded in RecentFailures and the feed), never dropped. The outcome comes
// back as EventLabelTransitionSettled. The ledger persists to
// label_transitions.json (ledger writer): after a restart an applied
// transition is not written again (the recorded state is already the owed
// one) and an owed one is still applied. Applied edits are recorded in the
// feed (label_transition), so the evidence and watch views show them.

// FeedLabelTransition is the feed kind of a label transition outcome:
// Outcome "applied" or "failed" (the first failure of an entry), Reason
// the state and the labels ("Done: -a +b"). Never issue text.
const FeedLabelTransition = "label_transition"

// Events of the label transitions.
const (
	// EventLabelWatchRead carries one off-loop by-ID read of watched issues.
	EventLabelWatchRead EventType = "LabelWatchRead"
	// EventLabelTransitionSettled carries the outcome of one owed edit.
	EventLabelTransitionSettled EventType = "LabelTransitionSettled"
)

// Outcomes of one apply.
const (
	labelApplied    = "applied"
	labelSuperseded = "superseded"
	labelDropped    = "dropped"
	labelFailed     = "failed"
	// labelAbandoned: a failing edit past labelMaxAttempts or
	// labelMaxOwedAge, given up (and reported).
	labelAbandoned = "abandoned"
)

const (
	// labelWatchReadInterval is the least time between two by-ID reads of
	// watched issues the candidate poll does not offer.
	labelWatchReadInterval = 5 * time.Minute
	// labelWatchReadBatch bounds one read.
	labelWatchReadBatch = 50
	// labelWatchCap bounds the ledger; the issues longest without a state
	// change go first (never one with an owed edit).
	labelWatchCap = 1000
	// labelWatchRetention drops an issue whose state has not changed for
	// this long (an owed edit is kept until it settles).
	labelWatchRetention = 90 * 24 * time.Hour
	// labelApplyStale is how long an apply or a read may stay in flight
	// before a tick assumes its event was lost.
	labelApplyStale = 2 * time.Minute
	// labelRetryBase and labelRetryMax bound the backoff of a failed edit.
	labelRetryBase = 30 * time.Second
	labelRetryMax  = time.Hour
	// labelTrackerTimeout bounds one read or edit.
	labelTrackerTimeout = 30 * time.Second
	// labelApplyParallel bounds the applies in flight at once, so a burst
	// of transitions never spends the tracker's budget in one tick.
	labelApplyParallel = 8
	// labelMissedReadsLimit stops watching an issue (with nothing owed) the
	// by-ID read did not return this many times in a row.
	labelMissedReadsLimit = 5
	// labelMaxAttempts and labelMaxOwedAge bound a failing edit: past
	// either it is abandoned (logged, recorded in RecentFailures and the
	// feed), never retried forever. With the backoff, 24 attempts span
	// about 18 hours.
	labelMaxAttempts = 24
	labelMaxOwedAge  = 7 * 24 * time.Hour
)

// LabelWatch is one watched issue (#368). A value type: maps.Clone copies
// it. Event-loop state, persisted to label_transitions.json.
type LabelWatch struct {
	IssueID    string `json:"issue_id"`
	Identifier string `json:"identifier"`
	// Managed is set only by startRun: an itervox worker or reviewer run
	// started on the issue.
	Managed bool `json:"managed,omitempty"`
	// State is the tracker state last observed; EnteredAt when it was
	// first observed in it, SeenAt when last.
	State     string    `json:"state"`
	EnteredAt time.Time `json:"entered_at"`
	SeenAt    time.Time `json:"seen_at"`
	// Owed is the state whose transitions are still to be written for the
	// entry into it at OwedAt; "" when nothing is owed.
	Owed          string    `json:"owed,omitempty"`
	OwedAt        time.Time `json:"owed_at,omitzero"`
	Attempts      int       `json:"attempts,omitempty"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
	LastError     string    `json:"last_error,omitempty"`
	// AppliedState and AppliedAt record the last transition written.
	AppliedState string    `json:"applied_state,omitempty"`
	AppliedAt    time.Time `json:"applied_at,omitzero"`
	// MissedReads counts the by-ID reads in a row that did not return the
	// issue.
	MissedReads int `json:"missed_reads,omitempty"`
	// ReadAt is when a by-ID read last returned the issue (a failed read,
	// or one that left it out, does not set it). `itervox run` settles on
	// its own issue's ReadAt, never on another issue's read.
	ReadAt time.Time `json:"read_at,omitzero"`

	// polled: the latest accepted candidate poll offered the issue.
	// readFirst: an earlier poll offered it and a later one did not (it
	// left the active states: moved to Done, to review), so the next by-ID
	// read takes it before the long-unseen entries. Not persisted.
	polled    bool
	readFirst bool

	// applyingSince is set while an apply is in flight. Not persisted:
	// after a restart nothing is in flight.
	applyingSince time.Time
}

// labelWatchRead is the payload of EventLabelWatchRead.
type labelWatchRead struct {
	// startedAt is when the read was launched: what a returned issue's
	// ReadAt records (the answer is at least that fresh).
	startedAt time.Time
	ids       []string
	issues    []domain.Issue
	err       error
}

// labelSettle is the payload of EventLabelTransitionSettled.
type labelSettle struct {
	issueID string
	owed    string
	owedAt  time.Time
	outcome string
	// current is the state the apply read (superseded: the new one).
	current     string
	add, remove []string
	err         error
}

// SetLabelTransitionsFile sets the path State.LabelWatch persists to. Must
// be called before Run.
func (o *Orchestrator) SetLabelTransitionsFile(path string) {
	o.labelTransitionsFile = path
}

// labelTransitionsOn reports whether any transition is configured
// (tracker.label_transitions is load-time, not a cfgMu field).
func (o *Orchestrator) labelTransitionsOn() bool {
	return o.cfg != nil && len(o.cfg.Tracker.LabelTransitions) > 0
}

// noteLabelManaged records a run's issue as managed. Called by startRun;
// automation runs do not make an issue managed. Event loop only.
func (o *Orchestrator) noteLabelManaged(state *State, entry *RunEntry, now time.Time) {
	if !o.labelTransitionsOn() || entry == nil || entry.Kind == "automation" || entry.Issue.ID == "" {
		return
	}
	if state.LabelWatch == nil {
		state.LabelWatch = make(map[string]LabelWatch)
	}
	w, ok := state.LabelWatch[entry.Issue.ID]
	if ok && w.Managed && w.Identifier == entry.Issue.Identifier {
		if o.observeLabelState(state, entry.Issue.ID, entry.Issue.Identifier, entry.Issue.State, now) {
			o.saveLabelWatch(state)
		}
		return
	}
	if !ok {
		w = LabelWatch{IssueID: entry.Issue.ID, State: entry.Issue.State, EnteredAt: now, SeenAt: now}
	}
	w.Managed, w.polled = true, true
	w.Identifier = cmp.Or(entry.Issue.Identifier, w.Identifier)
	state.LabelWatch[entry.Issue.ID] = w
	o.observeLabelState(state, entry.Issue.ID, entry.Issue.Identifier, entry.Issue.State, now)
	o.makeRoomInLabelWatch(state, now)
	o.saveLabelWatch(state)
}

// observeLabelState records a watched issue's current tracker state. A
// change is an entry into the new state: an edit owed for the previous
// entry is dropped (a later move wins), and the transitions whose on_state
// is the new state become owed. Returns whether the ledger changed in a way
// worth persisting. Event loop only.
func (o *Orchestrator) observeLabelState(state *State, issueID, identifier, current string, now time.Time) bool {
	w, ok := state.LabelWatch[issueID]
	current = strings.TrimSpace(current)
	if !ok || current == "" {
		return false
	}
	w.SeenAt = now
	if identifier != "" {
		w.Identifier = identifier
	}
	if w.State == "" {
		w.State, w.EnteredAt = current, now // a baseline, not an entry
		state.LabelWatch[issueID] = w
		return true
	}
	if strings.EqualFold(w.State, current) {
		state.LabelWatch[issueID] = w
		return false
	}
	prev := w.State
	w.State, w.EnteredAt = current, now
	if w.Owed != "" {
		slog.Info("label transition: dropped, the issue moved on before it was applied",
			"identifier", w.Identifier, "owed_state", w.Owed, "state", current)
		w.Owed, w.OwedAt, w.Attempts, w.NextAttemptAt, w.LastError = "", time.Time{}, 0, time.Time{}, ""
		w.applyingSince = time.Time{}
	}
	if _, _, matched := o.cfg.Tracker.LabelTransitionsFor(current, w.Managed); matched {
		w.Owed, w.OwedAt, w.NextAttemptAt = current, now, now
		slog.Info("label transition: owed", "identifier", w.Identifier, "from_state", prev, "state", current,
			"managed", w.Managed)
	}
	state.LabelWatch[issueID] = w
	return true
}

// observeLabelCandidates observes the watched issues among an accepted
// candidate poll and, with an only_managed: false transition, starts
// watching the others. Called before the outbox overlay, so the states are
// the tracker's. Event loop only.
func (o *Orchestrator) observeLabelCandidates(state *State, issues []domain.Issue, now time.Time) {
	if !o.labelTransitionsOn() {
		return
	}
	if state.LabelWatch == nil {
		state.LabelWatch = make(map[string]LabelWatch)
	}
	watchAll := o.cfg.Tracker.LabelTransitionsWatchAll()
	changed := false
	offered := make(map[string]struct{}, len(issues))
	for _, iss := range issues {
		offered[iss.ID] = struct{}{}
	}
	for id, w := range state.LabelWatch {
		_, now := offered[id]
		if w.polled && !now {
			w.readFirst = true
		}
		w.polled = now
		state.LabelWatch[id] = w
	}
	for _, iss := range issues {
		if iss.ID == "" {
			continue
		}
		if _, ok := state.LabelWatch[iss.ID]; !ok {
			if !watchAll {
				continue
			}
			state.LabelWatch[iss.ID] = LabelWatch{IssueID: iss.ID, Identifier: iss.Identifier, polled: true}
		}
		if o.observeLabelState(state, iss.ID, iss.Identifier, iss.State, now) {
			changed = true
		}
	}
	if o.makeRoomInLabelWatch(state, now) || changed {
		o.saveLabelWatch(state)
	}
}

// makeRoomInLabelWatch drops the issues past labelWatchRetention and, over
// labelWatchCap, those longest without a state change; never one with an
// owed edit. Returns whether it dropped any. Event loop only.
func (o *Orchestrator) makeRoomInLabelWatch(state *State, now time.Time) bool {
	dropped := false
	for id, w := range state.LabelWatch {
		if w.Owed == "" && !w.EnteredAt.IsZero() && now.Sub(w.EnteredAt) > labelWatchRetention {
			delete(state.LabelWatch, id)
			dropped = true
		}
	}
	if len(state.LabelWatch) <= labelWatchCap {
		return dropped
	}
	ids := make([]string, 0, len(state.LabelWatch))
	for id, w := range state.LabelWatch {
		if w.Owed == "" {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		return state.LabelWatch[a].EnteredAt.Compare(state.LabelWatch[b].EnteredAt)
	})
	for _, id := range ids {
		if len(state.LabelWatch) <= labelWatchCap {
			break
		}
		delete(state.LabelWatch, id)
		dropped = true
	}
	return dropped
}

// labelWatchReadTargets are the watched issues to read by ID: not offered
// by this poll (inPoll) and not last seen in a terminal state, oldest seen
// first, at most labelWatchReadBatch.
func labelWatchReadTargets(state *State, inPoll func(id string) bool) []string {
	var ids []string
	for id, w := range state.LabelWatch {
		if _, running := state.Running[id]; running || inPoll(id) || isTerminalState(w.State, *state) {
			continue
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		wa, wb := state.LabelWatch[a], state.LabelWatch[b]
		if wa.readFirst != wb.readFirst {
			if wa.readFirst {
				return -1
			}
			return 1
		}
		if c := wa.SeenAt.Compare(wb.SeenAt); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return ids[:min(len(ids), labelWatchReadBatch)]
}

// maybeReadLabelWatch starts the by-ID read of the watched issues the poll
// did not offer, at most once per labelWatchReadInterval, off the loop.
// Event loop only.
func (o *Orchestrator) maybeReadLabelWatch(state *State, polled []domain.Issue, now time.Time) {
	if !o.labelTransitionsOn() || len(state.LabelWatch) == 0 || o.tracker == nil {
		return
	}
	if state.LabelWatchReadInFlight && now.Sub(state.LabelWatchReadAt) < labelApplyStale {
		return
	}
	if !state.LabelWatchReadAt.IsZero() && now.Sub(state.LabelWatchReadAt) < o.labelReadInterval() {
		return
	}
	if trackerReadsBlocked(*state, now) {
		return
	}
	inPoll := make(map[string]struct{}, len(polled))
	for _, iss := range polled {
		inPoll[iss.ID] = struct{}{}
	}
	ids := labelWatchReadTargets(state, func(id string) bool { _, ok := inPoll[id]; return ok })
	if len(ids) == 0 {
		return
	}
	state.LabelWatchReadInFlight, state.LabelWatchReadAt = true, now
	tr := o.tracker
	goSafe(&o.discardWg, "label-watch-read", "", func() {
		ctx, cancel := context.WithTimeout(context.Background(), labelTrackerTimeout)
		defer cancel()
		issues, err := tr.FetchIssueStatesByIDs(ctx, ids)
		o.sendLabelEvent(OrchestratorEvent{Type: EventLabelWatchRead, labelRead: &labelWatchRead{startedAt: now, ids: ids, issues: issues, err: err}})
	}, o.withPanicFailure("label-watch-read", "", nil))
}

// labelReadInterval is labelWatchReadInterval, or the test override.
func (o *Orchestrator) labelReadInterval() time.Duration {
	if o.labelReadEvery > 0 {
		return o.labelReadEvery
	}
	if o.oneShot != nil {
		return 0 // `itervox run`: its one issue, read on every poll until it settles
	}
	return labelWatchReadInterval
}

// handleLabelWatchRead observes the states one read returned. An issue
// missing from the answer is not proof of deletion and stays watched.
// Event loop only.
func (o *Orchestrator) handleLabelWatchRead(state *State, ev OrchestratorEvent, now time.Time) {
	state.LabelWatchReadInFlight = false
	if ev.labelRead == nil {
		return
	}
	if ev.labelRead.err != nil {
		slog.Warn("label transition: reading watched issues failed; the next read retries",
			"error", ev.labelRead.err)
		return
	}
	changed := false
	returned := make(map[string]struct{}, len(ev.labelRead.issues))
	for _, iss := range ev.labelRead.issues {
		returned[iss.ID] = struct{}{}
		if w, ok := state.LabelWatch[iss.ID]; ok {
			w.MissedReads, w.ReadAt, w.readFirst = 0, ev.labelRead.startedAt, false
			state.LabelWatch[iss.ID] = w
			changed = true
		}
		if o.observeLabelState(state, iss.ID, iss.Identifier, iss.State, now) {
			changed = true
		}
	}
	// An issue the read asked for and did not get is not proof of deletion
	// (an adapter leaves out deleted, transferred and malformed IDs alike),
	// but it goes to the back of the queue so it cannot starve the others,
	// and after labelMissedReadsLimit reads in a row it is no longer watched
	// (an owed edit is settled by its own attempts, labelGiveUp).
	for _, id := range ev.labelRead.ids {
		if _, ok := returned[id]; ok {
			continue
		}
		w, ok := state.LabelWatch[id]
		if !ok {
			continue
		}
		w.SeenAt = now
		w.MissedReads++
		changed = true
		if w.MissedReads >= labelMissedReadsLimit && w.Owed == "" {
			delete(state.LabelWatch, id)
			slog.Warn("label transition: issue no longer watched; the tracker did not return it",
				"identifier", w.Identifier, "reads", w.MissedReads)
			continue
		}
		state.LabelWatch[id] = w
	}
	if changed {
		o.saveLabelWatch(state)
	}
}

// applyOwedLabelTransitions starts the apply of the owed edits that are due
// and not in flight, oldest entry first, at most labelApplyParallel in
// flight. Event loop only.
func (o *Orchestrator) applyOwedLabelTransitions(state *State, now time.Time) {
	if !o.labelTransitionsOn() || o.tracker == nil || trackerReadsBlocked(*state, now) {
		return
	}
	inFlight := 0
	var due []string
	for id, w := range state.LabelWatch {
		switch {
		case w.Owed == "":
		case !w.applyingSince.IsZero() && now.Sub(w.applyingSince) < labelApplyStale:
			inFlight++
		case !now.Before(w.NextAttemptAt):
			due = append(due, id)
		}
	}
	slices.SortFunc(due, func(a, b string) int {
		if c := state.LabelWatch[a].OwedAt.Compare(state.LabelWatch[b].OwedAt); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, id := range due {
		if inFlight >= labelApplyParallel {
			return
		}
		inFlight++
		w := state.LabelWatch[id]
		w.applyingSince = now
		state.LabelWatch[id] = w
		o.startLabelApply(w)
	}
}

// startLabelApply writes one owed edit on a tracked goroutine, which never
// touches State: its outcome comes back as EventLabelTransitionSettled.
func (o *Orchestrator) startLabelApply(w LabelWatch) {
	add, remove, matched := o.cfg.Tracker.LabelTransitionsFor(w.Owed, w.Managed)
	tr := o.tracker
	goSafe(&o.discardWg, "label-transition", w.Identifier, func() {
		s := &labelSettle{issueID: w.IssueID, owed: w.Owed, owedAt: w.OwedAt, add: add, remove: remove}
		if !matched {
			s.outcome = labelDropped // no longer configured for this state
		} else {
			s.outcome, s.current, s.err = writeLabelTransition(tr, w, add, remove)
		}
		o.sendLabelEvent(OrchestratorEvent{Type: EventLabelTransitionSettled, IssueID: w.IssueID,
			Identifier: w.Identifier, labelSettle: s})
	}, o.withPanicFailure("label-transition", w.Identifier, nil))
}

// writeLabelTransition reads the issue's state and, while it is still the
// owed one, edits its labels. Off-loop.
func writeLabelTransition(tr tracker.Tracker, w LabelWatch, add, remove []string) (outcome, current string, err error) {
	le, ok := tr.(tracker.LabelEditor)
	if !ok {
		return labelFailed, "", fmt.Errorf("the %T tracker cannot edit labels", tr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), labelTrackerTimeout)
	defer cancel()
	issues, err := tr.FetchIssueStatesByIDs(ctx, []string{w.IssueID})
	if err != nil {
		return labelFailed, "", fmt.Errorf("read the issue's state: %w", err)
	}
	for _, iss := range issues {
		if iss.ID == w.IssueID {
			current = iss.State
		}
	}
	switch {
	case current == "":
		return labelFailed, "", errors.New("the tracker did not return the issue")
	case !strings.EqualFold(current, w.Owed):
		return labelSuperseded, current, nil
	}
	if err := le.EditIssueLabels(ctx, w.IssueID, add, remove); err != nil {
		return labelFailed, current, err
	}
	return labelApplied, current, nil
}

// sendLabelEvent delivers a read or apply outcome to the loop, bounded: a
// lost event leaves the work to a later tick (labelApplyStale).
func (o *Orchestrator) sendLabelEvent(ev OrchestratorEvent) {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case o.events <- ev:
	case <-o.loopExitedCh(): // nil before Run: never ready
	case <-timer.C:
		metrics.EventDropped() // CORE-045
		slog.Warn("label transition: outcome not delivered; a later tick retries it",
			"identifier", ev.Identifier, "event", ev.Type)
	}
}

// labelRetryDelay is the backoff after the n-th failed attempt, from base.
func labelRetryDelay(base time.Duration, n int) time.Duration {
	d := base
	for i := 1; i < n && d < labelRetryMax; i++ {
		d *= 2
	}
	return min(d, labelRetryMax)
}

// labelEditSummary renders "Done: -a -b +c" for the feed and the log.
func labelEditSummary(state string, add, remove []string) string {
	parts := []string{state + ":"}
	for _, r := range remove {
		parts = append(parts, "-"+r)
	}
	for _, a := range add {
		parts = append(parts, "+"+a)
	}
	return strings.Join(parts, " ")
}

// handleLabelTransitionSettled records one apply's outcome. Event loop only.
func (o *Orchestrator) handleLabelTransitionSettled(state *State, ev OrchestratorEvent, now time.Time) {
	s := ev.labelSettle
	if s == nil {
		return
	}
	w, ok := state.LabelWatch[s.issueID]
	if !ok || w.Owed != s.owed || !w.OwedAt.Equal(s.owedAt) {
		return // superseded by a newer entry, or already settled
	}
	w.applyingSince = time.Time{}
	summary := labelEditSummary(s.owed, s.add, s.remove)
	switch s.outcome {
	case labelApplied:
		w.Owed, w.OwedAt, w.Attempts, w.NextAttemptAt, w.LastError = "", time.Time{}, 0, time.Time{}, ""
		w.AppliedState, w.AppliedAt = s.owed, now
		state.LabelWatch[s.issueID] = w
		slog.Info("label transition: applied", "identifier", w.Identifier, "labels", summary)
		if o.logBuf != nil {
			o.logBuf.Add(w.Identifier, makeBufLine("INFO", "labels: "+summary+" (label transition)"))
		}
		o.emitFeed(state, FeedLabelTransition, w.Identifier, labelFeedPayload(labelApplied, summary, s))
	case labelSuperseded, labelDropped:
		w.Owed, w.OwedAt, w.Attempts, w.NextAttemptAt, w.LastError = "", time.Time{}, 0, time.Time{}, ""
		state.LabelWatch[s.issueID] = w
		slog.Info("label transition: not applied", "identifier", w.Identifier, "owed_state", s.owed,
			"outcome", s.outcome, "state", s.current)
		if s.outcome == labelSuperseded {
			o.observeLabelState(state, s.issueID, w.Identifier, s.current, now)
		}
	default:
		w.Attempts++
		w.NextAttemptAt = now.Add(labelRetryDelay(cmp.Or(o.labelRetryEvery, labelRetryBase), w.Attempts))
		msg := "label transition " + summary + " failed"
		if s.err != nil {
			msg += ": " + s.err.Error()
		}
		w.LastError = sanitizeFailureMessage(msg)
		state.LabelWatch[s.issueID] = w
		slog.Warn("label transition: write failed; retrying", "identifier", w.Identifier, "labels", summary,
			"attempt", w.Attempts, "next_attempt_at", w.NextAttemptAt, "error", s.err)
		appendRecentFailure(state, FailureRecord{
			Kind: FailureKindTrackerWrite, Identifier: w.Identifier, Source: "label_transition", Message: msg,
		}, now)
		if w.Attempts == 1 {
			o.emitFeed(state, FeedLabelTransition, w.Identifier, labelFeedPayload(labelFailed, summary, s))
		}
		if w.Attempts >= labelMaxAttempts || now.Sub(w.OwedAt) > labelMaxOwedAge {
			o.abandonLabelTransition(state, s, w, msg, summary, now)
		}
	}
	o.saveLabelWatch(state)
	if o.OnStateChange != nil {
		o.OnStateChange()
	}
}

// labelFeedPayload is a label_transition feed event's payload: the
// outcome, the summary line, and the state and labels as fields (the
// evidence report reads them).
func labelFeedPayload(outcome, summary string, s *labelSettle) FeedPayload {
	return FeedPayload{Outcome: outcome, Reason: summary, State: s.owed,
		Added: slices.Clone(s.add), Removed: slices.Clone(s.remove)}
}

// abandonLabelTransition gives up a failing edit: the entry stops owing it
// (so the cap and the retention prune bound it again), and the give-up is
// logged as an error, recorded in RecentFailures and in the feed. A later
// entry into the state owes the edit again. Event loop only.
func (o *Orchestrator) abandonLabelTransition(state *State, s *labelSettle, w LabelWatch, msg, summary string, now time.Time) {
	attempts := w.Attempts
	w.Owed, w.OwedAt, w.NextAttemptAt = "", time.Time{}, time.Time{}
	w.Attempts = 0
	state.LabelWatch[s.issueID] = w
	slog.Error("label transition: abandoned after repeated failures", "identifier", w.Identifier,
		"labels", summary, "attempts", attempts, "error", s.err)
	appendRecentFailure(state, FailureRecord{
		Kind: FailureKindTrackerWrite, Identifier: w.Identifier, Source: "label_transition",
		Message: fmt.Sprintf("abandoned after %d attempts: %s", attempts, msg),
	}, now)
	o.emitFeed(state, FeedLabelTransition, w.Identifier, labelFeedPayload(labelAbandoned, summary, s))
}

// saveLabelWatch persists a clone of the ledger. Event loop.
func (o *Orchestrator) saveLabelWatch(state *State) {
	path := o.labelTransitionsFile
	if path == "" {
		return
	}
	data, err := json.Marshal(maps.Clone(state.LabelWatch))
	if err != nil {
		slog.Warn("orchestrator: failed to marshal label transitions", "error", err)
		return
	}
	o.persistLedger(ledgerLabelTransitions, path, data, 0o644)
}

// loadLabelWatchFromDisk restores the ledger at startup. A missing file is
// normal; a corrupt one is logged and ignored.
func (o *Orchestrator) loadLabelWatchFromDisk(state State) State {
	path := o.labelTransitionsFile
	if path == "" {
		return state
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("orchestrator: failed to read label transitions", "path", path, "error", err)
		}
		return state
	}
	var disk map[string]LabelWatch
	if err := json.Unmarshal(data, &disk); err != nil {
		slog.Warn("orchestrator: failed to parse label transitions", "path", path, "error", err)
		return state
	}
	if state.LabelWatch == nil {
		state.LabelWatch = make(map[string]LabelWatch, len(disk))
	}
	for id, w := range disk {
		if id == "" {
			continue
		}
		w.IssueID = id
		state.LabelWatch[id] = w
	}
	if n := len(state.LabelWatch); n > 0 {
		slog.Info("orchestrator: loaded label transitions", "path", path, "count", n)
	}
	return state
}
