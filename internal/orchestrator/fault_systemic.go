package orchestrator

import (
	"log/slog"
	"slices"
	"strings"
	"time"
)

// #390 — what an exogenous failure changes: its retry, and systemic faults.
//
// Retries: an exogenous failure uses no retry. The issue is retried at the
// same attempt after a backoff that grows with State.ExogenousRetries (the
// exogenous failures in a row), and the dispatch gate holds it while a
// systemic fault for the cause is open. maxExogenousRetries bounds the
// streak, so a signature that wrongly matches a run's own failure cannot
// retry forever: past it every further exogenous failure is handled as
// before (it uses a retry). A success or a failure that is not exogenous
// ends the streak.
//
// Systemic faults: systemicFaultThreshold exogenous failures with the same
// cause within systemicFaultWindow raise ONE alert (the systemic_fault feed
// event, a hub notification kind of the same name) and hold new
// dispatches for the cause:
//   - provider: the failing run's backend breaker (BackendHealth, the same
//     breaker a usage limit opens, Kind "outage") opens for
//     systemicFaultCooldown, so every admission path's gate holds that
//     backend (and backend_fallback may reroute); it closes the way any
//     breaker does, on its half-open probe's success;
//   - network, disk, forge, tracker: State.SystemicFaults holds every new
//     dispatch daemon-wide (gateDispatch, hold key "systemic:<cause>")
//     until Until, then admits ONE probe; the probe's success (or a
//     question) clears the fault, another exogenous failure of the cause
//     holds again for a fresh cooldown without a second alert.
//
// base_red and ci_infra are per pull request and never systemic. Event-loop
// state, session-scoped (not persisted): a restart learns the fault again.

const (
	systemicFaultThreshold = 3
	systemicFaultWindow    = 10 * time.Minute
	systemicFaultCooldown  = 5 * time.Minute
	// maxExogenousRetries bounds an issue's exogenous failures in a row
	// that use no retry.
	maxExogenousRetries = 20
	// systemicHoldPrefix starts a daemon-wide systemic hold's BackendHold key.
	systemicHoldPrefix = "systemic:"
	// BackendKindOutage is a breaker a systemic provider fault opened.
	BackendKindOutage = "outage"
	// backendSourceFault is that breaker's source.
	backendSourceFault = "exogenous_fault"
)

// Feed kinds (#390).
const (
	FeedSystemicFault        = "systemic_fault"
	FeedSystemicFaultCleared = "systemic_fault_cleared"
)

// IneligibleSystemicFault is the ineligible reason of an issue a
// daemon-wide systemic fault holds.
const IneligibleSystemicFault = "systemic_fault"

// SystemicFault is one cause's exogenous failures (#390): counted in a
// window, and open once the threshold is reached. A value type with no
// reference fields, so maps.Clone is a deep copy.
type SystemicFault struct {
	Cause string
	// BackendKey is the BackendHealth key a provider fault holds; "" for a
	// daemon-wide fault.
	BackendKey string
	// Count is the exogenous failures since WindowStart.
	Count       int
	WindowStart time.Time
	// Open: the alert was raised and dispatches for the cause are held.
	Open  bool
	Since time.Time
	// Until is when a daemon-wide fault admits its probe (a provider
	// fault's is its breaker's LimitedUntil).
	Until time.Time
	// Probing / ProbeIssue: past Until, the one issue admitted to probe.
	Probing    bool
	ProbeIssue string
	LastIssue  string
}

// systemicKey is the SystemicFaults key of a cause: per backend key for a
// provider fault with a known backend, else the cause.
func systemicKey(cause, backendKey string) string {
	if cause == FaultCauseProvider && backendKey != "" {
		return cause + "@" + backendKey
	}
	return cause
}

// systemicHoldKey is the hold key of a daemon-wide fault of cause.
func systemicHoldKey(cause string) string { return systemicHoldPrefix + cause }

// exogenousRetry decides whether an exogenous failure of identifier is
// retried without using a retry: true while the streak is under
// maxExogenousRetries, and it then counts the failure in. A failure that is
// not exogenous ends the streak. Event loop.
func exogenousRetry(state *State, identifier string, f Fault) (streak int, ok bool) {
	if !f.Exogenous() {
		delete(state.ExogenousRetries, identifier)
		return 0, false
	}
	streak = state.ExogenousRetries[identifier] + 1
	if streak > maxExogenousRetries {
		// Past the bound every further exogenous failure uses a retry, until
		// a success or another failure ends the streak.
		return streak, false
	}
	if state.ExogenousRetries == nil {
		state.ExogenousRetries = make(map[string]int)
	}
	state.ExogenousRetries[identifier] = streak
	return streak, true
}

// noteExogenousFailure counts one exogenous failure toward its cause's
// systemic fault, opening it (and raising its one alert) at the threshold.
// entry is the failed run (nil-safe). Event loop.
func (o *Orchestrator) noteExogenousFailure(state *State, f Fault, entry *RunEntry, identifier string, now time.Time) {
	if !f.Exogenous() || f.Cause == FaultCauseBaseRed || f.Cause == FaultCauseCIInfra {
		return
	}
	bhKey := ""
	if f.Cause == FaultCauseProvider && entry != nil && entry.Backend != "" {
		bhKey = BackendHealthKey(entry.Backend, entry.Pool, entry.WorkerHost)
	}
	key := systemicKey(f.Cause, bhKey)
	if state.SystemicFaults == nil {
		state.SystemicFaults = make(map[string]SystemicFault)
	}
	sf := state.SystemicFaults[key]
	if !sf.Open && (sf.WindowStart.IsZero() || now.Sub(sf.WindowStart) > systemicFaultWindow) {
		sf = SystemicFault{WindowStart: now}
	}
	sf.Cause, sf.BackendKey = f.Cause, bhKey
	sf.Count++
	sf.LastIssue = identifier
	alert := false
	if sf.Count >= systemicFaultThreshold {
		if !sf.Open {
			alert, sf.Open, sf.Since = true, true, now
		}
		sf.Probing, sf.ProbeIssue = false, ""
		if bhKey != "" {
			sf.Until = o.openBackendOutage(state, entry, identifier, now)
		} else {
			sf.Until = now.Add(systemicFaultCooldown)
		}
	}
	state.SystemicFaults[key] = sf
	if !alert {
		return
	}
	backend := ""
	if entry != nil {
		backend = entry.Backend
	}
	o.logger().Error("orchestrator: systemic fault: exogenous failures with one cause, holding new dispatches for it",
		"cause", f.Cause, "failures", sf.Count, "window", systemicFaultWindow.String(),
		"backend", backend, "held_until", sf.Until.UTC().Format(time.RFC3339))
	o.emitFeed(state, FeedSystemicFault, "", FeedPayload{
		Kind: f.Cause, Backend: backend, Count: sf.Count, Until: sf.Until, FaultClass: string(FaultExogenous), FaultCause: f.Cause,
	})
}

// openBackendOutage opens (or extends) the failing run's backend breaker
// for a systemic provider fault and returns its LimitedUntil. Event loop.
func (o *Orchestrator) openBackendOutage(state *State, entry *RunEntry, identifier string, now time.Time) time.Time {
	if state.BackendHealth == nil {
		state.BackendHealth = make(map[string]BackendHealthEntry)
	}
	key := BackendHealthKey(entry.Backend, entry.Pool, entry.WorkerHost)
	e := state.BackendHealth[key]
	until := now.Add(systemicFaultCooldown)
	if e.Status == BackendStatusLimited && e.LimitedUntil.After(until) {
		until = e.LimitedUntil // a longer limit already holds it
	} else {
		e.Kind, e.Source, e.LimitType, e.ResetKnown = BackendKindOutage, backendSourceFault, "", false
	}
	if e.Status != BackendStatusLimited && e.Status != BackendStatusProbing {
		e.Since = now
	}
	e.Backend, e.Pool, e.Host = entry.Backend, entry.Pool, entry.WorkerHost
	e.Status, e.LimitedUntil, e.ProbeIssue = BackendStatusLimited, until, ""
	e.Hits++
	e.LastIssue = identifier
	state.BackendHealth[key] = e
	o.saveBackendHealthToDisk(state)
	return until
}

// systemicHold is the daemon-wide systemic gate: whether an open fault
// refuses identifier now, and the hold to record. Past a fault's Until the
// first issue asking becomes its probe and is admitted. Event loop (it
// reserves the probe).
func systemicHold(state *State, identifier string, now time.Time) (BackendHold, bool) {
	if len(state.SystemicFaults) == 0 {
		return BackendHold{}, false
	}
	keys := make([]string, 0, len(state.SystemicFaults))
	for k := range state.SystemicFaults {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var hold BackendHold
	held := false
	for _, k := range keys {
		sf := state.SystemicFaults[k]
		if !sf.Open || sf.BackendKey != "" {
			continue
		}
		blocked := false
		switch {
		case !sf.Probing && now.Before(sf.Until):
			blocked = true
		case sf.ProbeIssue != "" && sf.ProbeIssue != identifier:
			blocked = true
		default: // past Until: this issue probes the cause
			if sf.ProbeIssue == "" {
				slog.Info("orchestrator: systemic fault probe dispatched", "cause", sf.Cause, "identifier", identifier)
			}
			sf.Probing, sf.ProbeIssue = true, identifier
			state.SystemicFaults[k] = sf
		}
		if blocked && (!held || sf.Until.Before(hold.Until)) {
			hold, held = BackendHold{Key: systemicHoldKey(sf.Cause), Until: sf.Until}, true
		}
	}
	return hold, held
}

// systemicHoldActive reports whether a recorded systemic hold still applies
// (clock-free, like backendHoldActive).
func systemicHoldActive(state State, identifier string, h BackendHold) bool {
	cause := strings.TrimPrefix(h.Key, systemicHoldPrefix)
	sf, ok := state.SystemicFaults[cause]
	if !ok || !sf.Open {
		return false
	}
	return !sf.Probing || (sf.ProbeIssue != "" && sf.ProbeIssue != identifier)
}

// advanceSystemicFaults runs once per tick: a daemon-wide fault past its
// Until half-opens, a probe reservation whose issue is neither running nor
// retrying is freed, a provider fault whose breaker closed is cleared, and
// a closed count whose window passed is dropped. Event loop.
func (o *Orchestrator) advanceSystemicFaults(state *State, now time.Time) {
	if len(state.SystemicFaults) == 0 {
		return
	}
	live := make(map[string]struct{}, len(state.Running)+len(state.RetryAttempts))
	for _, r := range state.Running {
		live[r.Issue.Identifier] = struct{}{}
	}
	for _, r := range state.RetryAttempts {
		live[r.Identifier] = struct{}{}
	}
	for key, sf := range state.SystemicFaults {
		switch {
		case !sf.Open:
			if now.Sub(sf.WindowStart) > systemicFaultWindow {
				delete(state.SystemicFaults, key)
			}
			continue
		case sf.BackendKey != "":
			if e, ok := state.BackendHealth[sf.BackendKey]; !ok || (e.Status != BackendStatusLimited && e.Status != BackendStatusProbing) {
				o.clearSystemicFault(state, key, "breaker closed")
			}
			continue
		case !sf.Probing && !now.Before(sf.Until):
			sf.Probing, sf.ProbeIssue = true, ""
		case sf.Probing && sf.ProbeIssue != "":
			if _, ok := live[sf.ProbeIssue]; !ok {
				sf.ProbeIssue = ""
			}
		}
		state.SystemicFaults[key] = sf
	}
}

// settleSystemicProbe clears every daemon-wide fault whose probe was
// identifier when its run succeeded or stopped to ask a question: the cause
// let a run through. Event loop.
func (o *Orchestrator) settleSystemicProbe(state *State, identifier string, reason TerminalReason) {
	if reason != TerminalSucceeded && reason != TerminalInputRequired {
		return
	}
	for key, sf := range state.SystemicFaults {
		if sf.Open && sf.BackendKey == "" && sf.Probing && sf.ProbeIssue == identifier {
			o.clearSystemicFault(state, key, "probe succeeded")
		}
	}
}

// clearSystemicFault ends an open fault and records it. Event loop.
func (o *Orchestrator) clearSystemicFault(state *State, key, why string) {
	sf, ok := state.SystemicFaults[key]
	if !ok {
		return
	}
	delete(state.SystemicFaults, key)
	if !sf.Open {
		return
	}
	o.logger().Info("orchestrator: systemic fault cleared, dispatch for it resumes", "cause", sf.Cause, "why", why)
	o.emitFeed(state, FeedSystemicFaultCleared, "", FeedPayload{Kind: sf.Cause, FaultClass: string(FaultExogenous), FaultCause: sf.Cause})
}
