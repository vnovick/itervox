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
// issue's exogenous failures that used no retry), and the dispatch gate holds
// it while a systemic fault for the cause holds dispatch. maxExogenousRetries
// caps that count per issue, so a signature that wrongly matches a run's own
// failure cannot retry forever: past it every further exogenous failure uses
// a retry as before. Only a success resets the count; a failure that is not
// exogenous does not (an agent cannot alternate failures to refill it).
//
// Systemic faults: exogenous failures with the same cause from
// systemicFaultThreshold DISTINCT issues within systemicFaultWindow raise
// ONE alert (the systemic_fault feed event, a hub notification kind of the
// same name). One issue failing again and again never counts as more than
// one. What is then held:
//   - provider (the failing run's backend known): that backend's breaker
//     (BackendHealth, the same breaker a usage limit opens, Kind "outage")
//     opens for systemicFaultCooldown, so every admission path's gate holds
//     that backend on that host (backend_fallback may reroute); it closes
//     the way any breaker does, on its half-open probe's success;
//   - any other cause: a DAEMON-WIDE hold (gateDispatch, hold key
//     "systemic:<cause>"), and only when threshold distinct issues failed
//     on TYPED evidence (Fault.Typed: a tracker call's transport failure, a
//     final result's 5xx). A text match classes the runs and raises the
//     alert, but never holds the whole daemon by itself. Past Until ONE
//     probe is admitted, never an issue that contributed to the fault; its
//     success (or a question) clears the fault, another typed failure of
//     the cause holds again without a second alert. A hold no outside issue
//     came to probe within a further cooldown ends by itself.
//
// base_red and ci_infra are per pull request and never systemic. Event-loop
// state, session-scoped (not persisted): a restart learns the fault again.

const (
	systemicFaultThreshold = 3
	systemicFaultWindow    = 10 * time.Minute
	systemicFaultCooldown  = 5 * time.Minute
	// maxExogenousRetries caps an issue's exogenous failures that use no
	// retry, until it succeeds.
	maxExogenousRetries = 20
	// maxSystemicContributors bounds a fault's contributor lists.
	maxSystemicContributors = 16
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

// SystemicFault is one cause's exogenous failures (#390): the distinct
// issues that failed in a window, alerted once the threshold is reached.
// Its slices are copied by copySystemicFaults (State.Clone).
type SystemicFault struct {
	Cause string
	// BackendKey is the BackendHealth key a provider fault holds; "" for a
	// daemon-wide fault.
	BackendKey string
	// Issues are the distinct issues that failed with the cause since
	// WindowStart; Typed those of them whose failure was typed evidence.
	Issues      []string
	Typed       []string
	WindowStart time.Time
	// Open: the alert was raised. Holding: a daemon-wide fault holds every
	// new dispatch (typed evidence only).
	Open    bool
	Holding bool
	Since   time.Time
	// Until is when a holding fault admits its probe (a provider fault's is
	// its breaker's LimitedUntil).
	Until time.Time
	// Probing / ProbingSince / ProbeIssue: past Until, the one issue
	// admitted to probe (never a contributor).
	Probing      bool
	ProbingSince time.Time
	ProbeIssue   string
}

// contributed reports whether identifier is one of the fault's issues.
func (sf SystemicFault) contributed(identifier string) bool {
	return slices.Contains(sf.Issues, identifier)
}

// addBounded appends v to list unless it is there or the list is full.
func addBounded(list []string, v string) []string {
	if slices.Contains(list, v) || len(list) >= maxSystemicContributors {
		return list
	}
	return append(slices.Clone(list), v)
}

// copySystemicFaults deep-copies State.SystemicFaults.
func copySystemicFaults(in map[string]SystemicFault) map[string]SystemicFault {
	if in == nil {
		return nil
	}
	out := make(map[string]SystemicFault, len(in))
	for k, v := range in {
		v.Issues, v.Typed = slices.Clone(v.Issues), slices.Clone(v.Typed)
		out[k] = v
	}
	return out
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
// retried without using a retry: true while the issue's count is under
// maxExogenousRetries, and it then counts the failure in. Event loop.
func exogenousRetry(state *State, identifier string, f Fault) (count int, ok bool) {
	if !f.Exogenous() {
		return state.ExogenousRetries[identifier], false
	}
	count = state.ExogenousRetries[identifier] + 1
	if count > maxExogenousRetries {
		return count, false // past the cap every exogenous failure uses a retry
	}
	if state.ExogenousRetries == nil {
		state.ExogenousRetries = make(map[string]int)
	}
	state.ExogenousRetries[identifier] = count
	return count, true
}

// noteExogenousFailure counts one exogenous failure of identifier toward its
// cause's systemic fault, raising the one alert, and the hold the evidence
// allows, once threshold distinct issues failed. entry is the failed run
// (nil-safe). Event loop.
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
	sf.Issues = addBounded(sf.Issues, identifier)
	if f.Typed {
		sf.Typed = addBounded(sf.Typed, identifier)
	}
	alert := false
	if len(sf.Issues) >= systemicFaultThreshold {
		if !sf.Open {
			alert, sf.Open, sf.Since = true, true, now
		}
		switch {
		case bhKey != "":
			sf.Until = o.openBackendOutage(state, entry, identifier, now)
		case len(sf.Typed) >= systemicFaultThreshold:
			sf.Holding, sf.Until = true, now.Add(systemicFaultCooldown)
			sf.Probing, sf.ProbingSince, sf.ProbeIssue = false, time.Time{}, ""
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
	held := "no dispatch held (the evidence is a text match)"
	if bhKey != "" || sf.Holding {
		held = "new dispatches for it are held"
	}
	o.logger().Error("orchestrator: systemic fault: exogenous failures with one cause on several issues",
		"cause", f.Cause, "issues", len(sf.Issues), "window", systemicFaultWindow.String(),
		"backend", backend, "held", held, "until", sf.Until.UTC().Format(time.RFC3339))
	p := FeedPayload{Kind: f.Cause, Backend: backend, Count: len(sf.Issues), FaultClass: string(FaultExogenous), FaultCause: f.Cause}
	if bhKey != "" || sf.Holding {
		p.Until = sf.Until
	}
	o.emitFeed(state, FeedSystemicFault, "", p)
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

// systemicHold is the daemon-wide systemic gate: whether a holding fault
// refuses identifier now, and the hold to record. Past a fault's Until the
// first issue asking that did not contribute to it becomes its probe and is
// admitted. Event loop (it reserves the probe).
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
		if !sf.Holding || sf.BackendKey != "" {
			continue
		}
		blocked := false
		switch {
		case !sf.Probing && now.Before(sf.Until):
			blocked = true
		case sf.contributed(identifier):
			blocked = true // a contributor never probes its own fault
		case sf.ProbeIssue != "" && sf.ProbeIssue != identifier:
			blocked = true
		default: // past Until: this issue probes the cause
			if sf.ProbeIssue == "" {
				slog.Info("orchestrator: systemic fault probe dispatched", "cause", sf.Cause, "identifier", identifier)
			}
			if !sf.Probing {
				sf.Probing, sf.ProbingSince = true, now
			}
			sf.ProbeIssue = identifier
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
	if !ok || !sf.Holding {
		return false
	}
	return !sf.Probing || sf.contributed(identifier) || (sf.ProbeIssue != "" && sf.ProbeIssue != identifier)
}

// advanceSystemicFaults runs once per tick: a holding fault past its Until
// half-opens, a probe reservation whose issue is neither running nor
// retrying is freed, a half-open hold no outside issue probed within a
// cooldown ends, a provider fault whose breaker closed is cleared, an alert
// with no hold is forgotten once its window passed, and a closed count
// whose window passed is dropped. Event loop.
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
		case !sf.Holding:
			if now.Sub(sf.Since) > systemicFaultWindow {
				delete(state.SystemicFaults, key) // an alert only: nothing to clear
			}
			continue
		case !sf.Probing && !now.Before(sf.Until):
			sf.Probing, sf.ProbingSince, sf.ProbeIssue = true, now, ""
		case sf.Probing && sf.ProbeIssue != "":
			if _, ok := live[sf.ProbeIssue]; !ok {
				sf.ProbeIssue = ""
			}
		case sf.Probing && now.Sub(sf.ProbingSince) > systemicFaultCooldown:
			o.clearSystemicFault(state, key, "no issue outside the fault came to probe it")
			continue
		}
		state.SystemicFaults[key] = sf
	}
}

// settleSystemicProbe clears every holding fault whose probe was identifier
// when its run succeeded or stopped to ask a question: the cause let a run
// through. Event loop.
func (o *Orchestrator) settleSystemicProbe(state *State, identifier string, reason TerminalReason) {
	if reason != TerminalSucceeded && reason != TerminalInputRequired {
		return
	}
	for key, sf := range state.SystemicFaults {
		if sf.Holding && sf.BackendKey == "" && sf.Probing && sf.ProbeIssue == identifier {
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
