package orchestrator

import (
	"context"
	"errors"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/logging"
)

// #390 — exogenous fault detection.
//
// Every failed or stalled run gets a fault class: exogenous (with a cause),
// run (the agent's own work was judged and failed) or unknown. The class is
// evidence based and fails closed: a failure is exogenous only on positive
// evidence, never by elimination.
//
// Evidence, strongest first (classifyFault):
//   - a typed error from existing detection: a transport failure of the
//     worker's own tracker read (trackerCallError, tested with the
//     TrackerBreaker's isTrackerTransportError), or a final
//     result whose API status is a 5xx (agent.LimitSignal, source result);
//   - the run's terminal error line (the last non-empty line of the exit's
//     error, redacted, bounded) matched against the configured signatures
//     (agent.{disk,provider,forge,network}_error_patterns), then the
//     transport patterns (agent.transport_error_patterns → network);
//   - the verify gate's rerun on the merge base (base_red, verify_base.go)
//     and the PR watcher's read of the base branch head (base_red /
//     ci_infra, internal/prwatch), each decided where it is measured.
//
// Nothing else makes a failure exogenous. An open breaker or a low-disk
// pause on its own is not evidence about one run's failure: an agent's own
// bug fails the same way while the disk is low. The classifier reads the
// error line and typed values only, never agent output beyond that line,
// and only the class and cause are stored (CompletedRun, the run_failed
// feed event), never the line.

// FaultClass is a failed run's fault class.
type FaultClass string

// Fault classes.
const (
	FaultExogenous FaultClass = "exogenous"
	FaultRun       FaultClass = "run"
	FaultUnknown   FaultClass = "unknown"
)

// Exogenous fault causes.
const (
	FaultCauseProvider = "provider"
	FaultCauseNetwork  = "network"
	FaultCauseDisk     = "disk"
	FaultCauseForge    = "forge"
	FaultCauseTracker  = "tracker"
	FaultCauseCIInfra  = "ci_infra"
	FaultCauseBaseRed  = "base_red"
)

// Fault is one run's classification. The zero value is "not classified"
// (a run that did not fail).
type Fault struct {
	Class FaultClass
	Cause string // set only for FaultExogenous
	// Typed: the evidence is a typed value from existing detection (a
	// tracker call's transport failure, a final result's 5xx status), not
	// a text match. Only typed evidence may open a daemon-wide systemic
	// hold (fault_systemic.go). Not stored on the run.
	Typed bool
}

// Exogenous reports whether the fault came from outside the run.
func (f Fault) Exogenous() bool { return f.Class == FaultExogenous && f.Cause != "" }

// faultLineMaxBytes bounds the terminal error line the classifier reads.
const faultLineMaxBytes = 512

// faultErrorLine is the terminal error line of msg: the whole message
// redacted first (a secret can span lines), then its last non-empty line,
// bounded to faultLineMaxBytes.
func faultErrorLine(msg string) string {
	red := logging.RedactString(msg)
	lines := strings.Split(red, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return boundUTF8(l, faultLineMaxBytes)
		}
	}
	return ""
}

// faultSignatures are the configured signatures, by cause.
type faultSignatures struct {
	provider, network, disk, forge, transport []string
}

// faultSignatures reads the signatures. The fault pattern lists are
// load-time config; agent.transport_error_patterns is read under cfgMu like
// its other readers.
func (o *Orchestrator) faultSignatures() faultSignatures {
	o.cfgMu.RLock()
	transport := append([]string(nil), o.cfg.Agent.TransportErrorPatterns...)
	o.cfgMu.RUnlock()
	return faultSignatures{
		provider: o.cfg.Agent.ProviderErrorPatterns, network: o.cfg.Agent.NetworkErrorPatterns,
		disk: o.cfg.Agent.DiskErrorPatterns, forge: o.cfg.Agent.ForgeErrorPatterns, transport: transport,
	}
}

// trackerCallError marks a worker failure that came from the worker's own
// tracker read (the state refresh between turns). Only such an error is
// tested as a tracker transport failure: the generic test also matches a
// turn timeout (context.DeadlineExceeded) and any network error, which in a
// worker's exit can be the agent's own.
type trackerCallError struct{ err error }

func (e trackerCallError) Error() string { return e.err.Error() }
func (e trackerCallError) Unwrap() error { return e.err }

// errRunGateFailed marks a failure the run's own work was judged by (the
// after_run_required gate): class run when no signature names an outside
// fault.
var errRunGateFailed = errors.New("orchestrator: the run's work failed its gate")

// afterRunGateError is the after_run_required gate's failure: its message is
// the gate's, and it is errRunGateFailed as well as the hook's error.
type afterRunGateError struct{ err error }

func (e afterRunGateError) Error() string   { return "worker: after_run gate failed: " + e.err.Error() }
func (e afterRunGateError) Unwrap() []error { return []error{e.err, errRunGateFailed} }

// classifyFault classes one failed exit from its error and typed limit
// signal. Pure: reads only its arguments.
func classifyFault(err error, limit *agent.LimitSignal, sigs faultSignatures) Fault {
	if err == nil || errors.Is(err, context.Canceled) {
		return Fault{Class: FaultUnknown}
	}
	if tc := (trackerCallError{}); errors.As(err, &tc) && isTrackerTransportError(tc.err) {
		return Fault{Class: FaultExogenous, Cause: FaultCauseTracker, Typed: true}
	}
	if limit != nil && limit.Kind == agent.LimitKindThrottle && limit.Source == agent.LimitSourceResult && limit.HTTPStatus >= 500 {
		return Fault{Class: FaultExogenous, Cause: FaultCauseProvider, Typed: true}
	}
	line := faultErrorLine(err.Error())
	for _, c := range []struct {
		cause    string
		patterns []string
	}{
		{FaultCauseDisk, sigs.disk},
		{FaultCauseProvider, sigs.provider},
		{FaultCauseForge, sigs.forge},
		{FaultCauseNetwork, sigs.network},
		{FaultCauseNetwork, sigs.transport},
	} {
		if IsTransportFailure(line, c.patterns) { // any pattern a case-insensitive substring
			return Fault{Class: FaultExogenous, Cause: c.cause}
		}
	}
	if errors.Is(err, errRunGateFailed) {
		return Fault{Class: FaultRun}
	}
	return Fault{Class: FaultUnknown}
}

// classifyExit classes a worker exit for its record. Only a failure is
// classified: a TerminalFailed or TerminalRateLimited exit that was not the
// orchestrator's own cancellation, and a stall (no error line: unknown). An
// exit the worker already classed (the verify gate's base rerun) keeps its
// class. Event loop.
func (o *Orchestrator) classifyExit(ev OrchestratorEvent) Fault {
	if ev.RunEntry == nil {
		return Fault{}
	}
	if ev.RunEntry.FaultClass != "" {
		return Fault{Class: ev.RunEntry.FaultClass, Cause: ev.RunEntry.FaultCause}
	}
	switch ev.RunEntry.TerminalReason {
	case TerminalStalled:
		return Fault{Class: FaultUnknown}
	case TerminalFailed, TerminalRateLimited:
		if ev.Error != nil && errors.Is(ev.Error, context.Canceled) {
			return Fault{}
		}
		return classifyFault(ev.Error, ev.Limit, o.faultSignatures())
	}
	return Fault{}
}

// stampFault records f on the exit entry and the live entry (recordHistory
// reads whichever it is given).
func stampFault(f Fault, entries ...*RunEntry) {
	if f.Class == "" {
		return
	}
	for _, e := range entries {
		if e != nil {
			e.FaultClass, e.FaultCause, e.FaultTyped = f.Class, f.Cause, f.Typed
		}
	}
}

// runFault is the fault recorded on e (zero when none).
func runFault(e *RunEntry) Fault {
	if e == nil {
		return Fault{}
	}
	return Fault{Class: e.FaultClass, Cause: e.FaultCause, Typed: e.FaultTyped}
}
