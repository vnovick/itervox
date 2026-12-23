package orchestrator

import (
	"context"
	"log/slog"

	"github.com/vnovick/itervox/internal/metrics"
)

// The split hold (#388). A plan split holds its parent through tracker
// blockers: each sub-issue blocks it. When one of those writes failed, the
// sub-issue is in the plan file with the write pending, and nothing in the
// tracker holds the parent for it. State.SplitHolds closes that gap: the
// identifiers of the split parents whose plan still owes a hold write. The
// dispatch gate holds them (IneligibleSplitHoldPending) until the write
// lands. Event-loop state: cmd/itervox seeds it from the plan files before
// Run (SeedSplitHolds) and the plan service updates it through
// SetSplitHold → EventSplitHold. Not persisted: the plan files are the
// record.

// IneligibleSplitHoldPending is the ineligible reason for a split parent
// whose sub-issues do not all block it in the tracker yet.
const IneligibleSplitHoldPending = "split_hold_pending"

// EventSplitHold is sent by SetSplitHold.
const EventSplitHold EventType = "SplitHold"

// splitHoldUpdate is EventSplitHold's payload.
type splitHoldUpdate struct {
	identifier string
	held       bool
}

// SeedSplitHolds sets the split parents held at start, before Run starts;
// ignored once it has. cmd/itervox reads them from the plan files.
func (o *Orchestrator) SeedSplitHolds(identifiers []string) {
	if o.started.Load() {
		return
	}
	o.seedSplitHolds = append([]string(nil), identifiers...)
}

// seededSplitHolds turns the seed into the State map. Run start.
func (o *Orchestrator) seededSplitHolds() map[string]bool {
	if len(o.seedSplitHolds) == 0 {
		return nil
	}
	m := make(map[string]bool, len(o.seedSplitHolds))
	for _, id := range o.seedSplitHolds {
		if id != "" {
			m[id] = true
		}
	}
	o.seedSplitHolds = nil
	return m
}

// SetSplitHold records that the split parent identifier is held (its plan
// owes a hold write) or no longer is. Safe from any goroutine; blocks until
// the loop takes the event, the loop exits or ctx ends, and reports whether
// the loop took it (false before Run: the seed covers that time).
func (o *Orchestrator) SetSplitHold(ctx context.Context, identifier string, held bool) bool {
	if identifier == "" {
		return true
	}
	done := o.loopExitedCh()
	if done == nil {
		return false
	}
	ev := OrchestratorEvent{Type: EventSplitHold, Identifier: identifier,
		splitHold: &splitHoldUpdate{identifier: identifier, held: held}}
	select {
	case o.events <- ev:
		return true
	case <-done:
	case <-ctx.Done():
	}
	metrics.EventDropped()
	slog.Warn("orchestrator: split hold not recorded", "identifier", identifier, "held", held)
	return false
}

// applySplitHold handles EventSplitHold. Event loop only.
func applySplitHold(state *State, ev OrchestratorEvent) {
	u := ev.splitHold
	if u == nil || u.identifier == "" {
		return
	}
	if u.held {
		if state.SplitHolds == nil {
			state.SplitHolds = map[string]bool{}
		}
		state.SplitHolds[u.identifier] = true
		return
	}
	delete(state.SplitHolds, u.identifier)
}
