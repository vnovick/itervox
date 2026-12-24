package orchestrator

// #390 — exogenous fault detection: the classifier, what an exogenous
// failure changes (retries, lessons, systemic faults) and, for every
// acceptance point, the negative case: a failure that matches no signature,
// or the agent's own failure, is handled exactly as before.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/tracker"
)

// overloadedText is the terminal error a Claude CLI prints for a 529.
const overloadedText = `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`

// agentFailureText is an agent's own failure: nothing outside the run.
const agentFailureText = "the tests still fail: expected 3, got 2"

// defaultFaultSignatures are the built-in signatures, as config.Load sets
// them (the test configs are built without Load).
func defaultFaultSignatures() faultSignatures {
	return faultSignatures{
		provider: config.DefaultProviderErrorPatterns, network: config.DefaultNetworkErrorPatterns,
		disk: config.DefaultDiskErrorPatterns, forge: config.DefaultForgeErrorPatterns,
		transport: []string{"stream disconnected", "connection reset", "i/o timeout"},
	}
}

func withFaultPatterns(cfg *config.Config) *config.Config {
	s := defaultFaultSignatures()
	cfg.Agent.ProviderErrorPatterns, cfg.Agent.NetworkErrorPatterns = s.provider, s.network
	cfg.Agent.DiskErrorPatterns, cfg.Agent.ForgeErrorPatterns = s.disk, s.forge
	cfg.Agent.TransportErrorPatterns = s.transport
	return cfg
}

func TestClassifyFault(t *testing.T) {
	exo := func(cause string) Fault { return Fault{Class: FaultExogenous, Cause: cause} }
	typed := func(cause string) Fault { return Fault{Class: FaultExogenous, Cause: cause, Typed: true} }
	unknown := Fault{Class: FaultUnknown}
	for _, tc := range []struct {
		name  string
		err   error
		limit *agent.LimitSignal
		want  Fault
	}{
		{"provider overloaded (Claude 529)", errors.New("turn 1: " + overloadedText), nil, exo(FaultCauseProvider)},
		{"provider 500 (Claude)", errors.New(`turn 2: API Error: 500 {"type":"api_error"}`), nil, exo(FaultCauseProvider)},
		{"provider 503 (Codex)", errors.New("stream error: unexpected status 503 Service Unavailable"), nil, exo(FaultCauseProvider)},
		{"disk full", errors.New("write /tmp/x: no space left on device"), nil, exo(FaultCauseDisk)},
		{"git remote unreachable", errors.New("fatal: Could not read from remote repository."), nil, exo(FaultCauseForge)},
		{"dns", errors.New("dial tcp: lookup api.example.com: Temporary failure in name resolution"), nil, exo(FaultCauseNetwork)},
		{"transport pattern (existing detection)", errors.New("codex: stream disconnected before completion"), nil, exo(FaultCauseNetwork)},
		{"the worker's tracker read failed (typed)", trackerCallError{err: &tracker.APIStatusError{Status: 502}}, nil, typed(FaultCauseTracker)},
		{"the worker's tracker read timed out (typed)", trackerCallError{err: fmt.Errorf("refresh: %w", context.DeadlineExceeded)}, nil, typed(FaultCauseTracker)},
		{"result 5xx (typed limit signal)", errors.New("turn 1: request failed"),
			&agent.LimitSignal{Kind: agent.LimitKindThrottle, Source: agent.LimitSourceResult, HTTPStatus: 503}, typed(FaultCauseProvider)},
		// A timeout or a network error in a worker's exit is not a tracker
		// fault unless it came from the worker's own tracker read.
		{"a hard turn timeout", turnFailureCause(1, "", context.DeadlineExceeded), nil, unknown},
		{"a turn timeout with failure text", turnFailureCause(2, "the agent was still working", context.DeadlineExceeded), nil, unknown},
		{"a wrapped net.OpError", fmt.Errorf("turn 1: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}), nil, unknown},
		{"a tracker status error not from the tracker read", fmt.Errorf("turn 1: %w", &tracker.APIStatusError{Status: 502}), nil, unknown},
		// Negative cases: the agent's own failure stays its own.
		{"agent's own failure", errors.New("turn 3: " + agentFailureText), nil, unknown},
		{"a bare 500 is not a provider fault", errors.New("turn 1: GET /api returned 500"), nil, unknown},
		{"connection refused is the agent's own server", errors.New("dial tcp 127.0.0.1:5432: connect: connection refused"), nil, unknown},
		{"only the terminal line is read", errors.New("turn 1: API Error: 529 overloaded_error\nretried\n" + agentFailureText), nil, unknown},
		{"tracker 4xx is an answer", trackerCallError{err: &tracker.APIStatusError{Status: 404}}, nil, unknown},
		{"an advisory api_retry throttle is not the final result", errors.New("turn 1: " + agentFailureText),
			&agent.LimitSignal{Kind: agent.LimitKindThrottle, Source: agent.LimitSourceAPIRetry, HTTPStatus: 529}, unknown},
		{"the after_run gate judged the work", afterRunGateError{err: errors.New("exit status 1")}, nil, Fault{Class: FaultRun}},
		{"a gate failing on a full disk is the disk", afterRunGateError{err: errors.New("npm: ENOSPC")}, nil, exo(FaultCauseDisk)},
		{"cancelled", context.Canceled, nil, unknown},
		{"no error", nil, nil, unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, classifyFault(tc.err, tc.limit, defaultFaultSignatures()))
		})
	}
}

// TestClassifyFaultReadsTheRedactedLineOnly: the line is redacted before it
// is matched (a secret never reaches a pattern), and only the last
// non-empty line, bounded, is read.
func TestClassifyFaultReadsTheRedactedLineOnly(t *testing.T) {
	line := faultErrorLine("first\n\nAuthorization: Bearer ghp_abcdefghijklmnopqrstuvwxyz0123456789\n\n")
	assert.NotContains(t, line, "ghp_abcdefghijklmnopqrstuvwxyz0123456789")
	assert.NotEmpty(t, line)
	assert.Equal(t, "last", faultErrorLine("first\n  last  \n\n"), "the last non-empty line, trimmed")
	assert.LessOrEqual(t, len(faultErrorLine(strings.Repeat("x", 4096))), faultLineMaxBytes)
	// A pattern that only matches the secret never classifies.
	sigs := faultSignatures{provider: []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789"}}
	assert.Equal(t, Fault{Class: FaultUnknown},
		classifyFault(errors.New("Bearer ghp_abcdefghijklmnopqrstuvwxyz0123456789"), nil, sigs))
}

// TestFaultSignaturesAreConfigurable: the configured lists are what the
// classifier matches; a replaced list drops the default.
func TestFaultSignaturesAreConfigurable(t *testing.T) {
	cfg := withFaultPatterns(automationBaseCfg())
	cfg.Agent.ProviderErrorPatterns = []string{"upstream model unavailable"}
	o := New(cfg, tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
	assert.Equal(t, Fault{Class: FaultExogenous, Cause: FaultCauseProvider},
		classifyFault(errors.New("turn 1: Upstream Model Unavailable"), nil, o.faultSignatures()))
	assert.Equal(t, Fault{Class: FaultUnknown},
		classifyFault(errors.New("turn 1: "+overloadedText), nil, o.faultSignatures()), "the default list was replaced")
}

// faultOrchestrator: retries 3, the default signatures, issues ENG-1..n.
func faultOrchestrator(t *testing.T, n int) (*Orchestrator, []domain.Issue) {
	t.Helper()
	cfg := withFaultPatterns(automationBaseCfg())
	cfg.Agent.Command = "claude"
	cfg.Agent.MaxRetries = 3
	cfg.Agent.MaxRetryBackoffMs = 300_000
	cfg.Agent.MaxConcurrentAgents = 10
	issues := make([]domain.Issue, 0, n)
	for i := 1; i <= n; i++ {
		issues = append(issues, breakerIssue(fmt.Sprint(i)))
	}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &recordingRunner{}, nil)
	t.Cleanup(func() { o.workersWg.Wait(5 * time.Second) })
	return o, issues
}

// failExit runs issue on backend at attempt and feeds its failed exit with
// err into the real event-loop handler.
func failExit(t *testing.T, o *Orchestrator, state State, issue domain.Issue, backend string, attempt int, err error) State {
	t.Helper()
	state.Running[issue.ID] = &RunEntry{Issue: issue, Backend: backend, RetryAttempt: &attempt, StartedAt: time.Now(),
		RunID: fmt.Sprintf("run-%s-%d", issue.Identifier, time.Now().UnixNano())}
	state.Claimed[issue.ID] = struct{}{}
	return o.handleEvent(t.Context(), state, OrchestratorEvent{
		Type: EventWorkerExited, IssueID: issue.ID,
		RunEntry: &RunEntry{Issue: issue, TerminalReason: TerminalFailed, RetryAttempt: &attempt},
		Error:    err,
	})
}

func lastHistory(t *testing.T, o *Orchestrator) CompletedRun {
	t.Helper()
	h := o.RunHistory()
	require.NotEmpty(t, h)
	return h[len(h)-1]
}

func feedOf(state State, kind string) []FeedEvent {
	var out []FeedEvent
	for _, ev := range state.Feed {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// TestProviderFailureFromFakeRunnerUsesNoRetry (acceptance 1): a run that
// fails with a provider 5xx (a fake runner's turn result) is recorded as
// exogenous: provider (history and run_failed feed event), does not use a
// retry, and is retried at the same attempt after the backoff.
func TestProviderFailureFromFakeRunnerUsesNoRetry(t *testing.T) {
	ev := runWorkerOnce(t, fixedResultRunner{result: agent.TurnResult{Failed: true, FailureText: overloadedText, InputTokens: 10}})
	require.Equal(t, TerminalFailed, ev.RunEntry.TerminalReason)

	o, issues := faultOrchestrator(t, 1)
	state := NewState(o.cfg)
	attempt := 2
	issue := issues[0]
	state.Running[issue.ID] = &RunEntry{Issue: issue, Backend: "claude", RetryAttempt: &attempt, StartedAt: time.Now(), RunID: "r1"}
	state.Claimed[issue.ID] = struct{}{}
	ev.IssueID, ev.RunID, ev.RunEntry.Issue, ev.RunEntry.RetryAttempt = issue.ID, "r1", issue, &attempt
	before := time.Now()
	state = o.handleEvent(t.Context(), state, ev)

	rec := lastHistory(t, o)
	assert.Equal(t, "failed", rec.Status)
	assert.Equal(t, FaultExogenous, rec.FaultClass)
	assert.Equal(t, FaultCauseProvider, rec.FaultCause)
	failed := feedOf(state, FeedRunFailed)
	require.Len(t, failed, 1)
	assert.Equal(t, "exogenous", failed[0].Payload.FaultClass)
	assert.Equal(t, FaultCauseProvider, failed[0].Payload.FaultCause)

	retry := state.RetryAttempts[issue.ID]
	require.NotNil(t, retry, "retried")
	assert.Equal(t, attempt, retry.Attempt, "no retry used: the same attempt")
	assert.WithinDuration(t, before.Add(time.Duration(BackoffMs(1, 300_000))*time.Millisecond), retry.DueAt, 2*time.Second,
		"after the backoff of the first exogenous failure")
	assert.Equal(t, 1, state.ExogenousRetries[issue.Identifier])

	// The retry fires after the backoff and runs the issue at that attempt.
	state = o.fireRetries(t.Context(), state, retry.DueAt.Add(time.Millisecond))
	require.Contains(t, state.Running, issue.ID, "retried after the backoff")
	require.NotNil(t, state.Running[issue.ID].RetryAttempt)
	assert.Equal(t, attempt, *state.Running[issue.ID].RetryAttempt)
}

// TestUnmatchedFailureIsUnknownAndHandledAsToday (acceptance 6): a failure
// that matches no signature is unknown and uses a retry with the usual
// backoff and error text, exactly as before.
func TestUnmatchedFailureIsUnknownAndHandledAsToday(t *testing.T) {
	ev := runWorkerOnce(t, fixedResultRunner{result: agent.TurnResult{Failed: true, FailureText: agentFailureText, InputTokens: 10}})
	o, issues := faultOrchestrator(t, 1)
	state := NewState(o.cfg)
	attempt := 2
	issue := issues[0]
	state.Running[issue.ID] = &RunEntry{Issue: issue, Backend: "claude", RetryAttempt: &attempt, StartedAt: time.Now(), RunID: "r1"}
	state.Claimed[issue.ID] = struct{}{}
	ev.IssueID, ev.RunID, ev.RunEntry.Issue, ev.RunEntry.RetryAttempt = issue.ID, "r1", issue, &attempt
	before := time.Now()
	state = o.handleEvent(t.Context(), state, ev)

	rec := lastHistory(t, o)
	assert.Equal(t, FaultUnknown, rec.FaultClass)
	assert.Empty(t, rec.FaultCause)
	retry := state.RetryAttempts[issue.ID]
	require.NotNil(t, retry)
	assert.Equal(t, attempt+1, retry.Attempt, "a retry is used")
	assert.WithinDuration(t, before.Add(time.Duration(BackoffMs(attempt+1, 300_000))*time.Millisecond), retry.DueAt, 2*time.Second)
	require.NotNil(t, retry.Error)
	assert.Equal(t, ev.Error.Error(), *retry.Error, "the retry carries the error as before")
	assert.Empty(t, state.ExogenousRetries)
	assert.Empty(t, state.SystemicFaults, "an unknown failure counts toward no systemic fault")
	assert.Equal(t, "", feedOf(state, FeedRunFailed)[0].Payload.FaultCause)

	// With its retries used up it reaches the failed path as before.
	o.cfg.Agent.MaxRetries = 1
	delete(state.RetryAttempts, issue.ID) // fired
	state = failExit(t, o, state, issue, "claude", 1, errors.New("turn 1: "+agentFailureText))
	assert.NotContains(t, state.RetryAttempts, issue.ID, "retries exhausted: no retry")
	assert.Equal(t, PauseReasonRetriesExhausted, state.PauseReasons[issue.Identifier])
}

// TestExogenousStreakIsBounded: past maxExogenousRetries exogenous
// failures on one issue every further one uses a retry; a failure that is
// not exogenous does not reset the count (an agent cannot alternate
// failures to refill it); only a success does.
func TestExogenousStreakIsBounded(t *testing.T) {
	o, issues := faultOrchestrator(t, 1)
	o.cfg.Agent.MaxRetries = 10
	issue := issues[0]
	state := NewState(o.cfg)
	state.ExogenousRetries = map[string]int{issue.Identifier: maxExogenousRetries - 1}
	state = failExit(t, o, state, issue, "", 1, errors.New("turn 1: "+overloadedText))
	assert.Equal(t, 1, state.RetryAttempts[issue.ID].Attempt, "under the cap: no retry used")
	delete(state.RetryAttempts, issue.ID) // fired
	state = failExit(t, o, state, issue, "", 1, errors.New("turn 1: "+agentFailureText))
	assert.Equal(t, maxExogenousRetries, state.ExogenousRetries[issue.Identifier], "another failure does not reset the count")
	delete(state.RetryAttempts, issue.ID)
	state = failExit(t, o, state, issue, "", 2, errors.New("turn 1: "+overloadedText))
	require.NotNil(t, state.RetryAttempts[issue.ID])
	assert.Equal(t, 3, state.RetryAttempts[issue.ID].Attempt, "the cap is reached: this one uses a retry")
	delete(state.RetryAttempts, issue.ID)
	state = failExit(t, o, state, issue, "", 3, errors.New("turn 1: "+overloadedText))
	assert.Equal(t, 4, state.RetryAttempts[issue.ID].Attempt, "and so does every further one")

	attempt := 0
	state.Running[issue.ID] = &RunEntry{Issue: issue, RetryAttempt: &attempt, StartedAt: time.Now(), RunID: "ok"}
	state = o.handleEvent(t.Context(), state, OrchestratorEvent{Type: EventWorkerExited, IssueID: issue.ID,
		RunEntry: &RunEntry{Issue: issue, TerminalReason: TerminalSucceeded, RetryAttempt: &attempt}})
	assert.NotContains(t, state.ExogenousRetries, issue.Identifier, "a success resets the count")
}

// TestExogenousFailureThenSuccessProposesNoLesson (acceptance 2): a failed
// run classed exogenous, followed by a success after a change, proposes no
// failed_then_succeeded lesson; the same pair with the agent's own failure
// still does.
func TestExogenousFailureThenSuccessProposesNoLesson(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		lesson bool
	}{
		{"exogenous failure", errors.New("turn 1: " + overloadedText), false},
		{"the agent's own failure", errors.New("turn 1: " + agentFailureText), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProvenanceFixture(t)
			t.Setenv(memory.UserMemoryEnv, filepath.Join(t.TempDir(), "memory.json"))
			f.cfg.Memory = lessonsOnCfg()
			withFaultPatterns(f.cfg)
			exit := func(entry *RunEntry, reason TerminalReason, err error) {
				attempt := 0
				f.state = f.o.handleEvent(t.Context(), f.state, OrchestratorEvent{
					Type: EventWorkerExited, IssueID: f.issue.ID, RunID: entry.RunID, Error: err,
					RunEntry: &RunEntry{Issue: f.issue, TerminalReason: reason, RetryAttempt: &attempt},
				})
			}
			failed := f.start(t)
			exit(failed, TerminalFailed, tc.err)
			fixed := f.start(t)
			// The change between them: a reviewer's blocking feedback.
			f.state.ReviewVerdicts["ENG-1"] = append(f.state.ReviewVerdicts["ENG-1"], ReviewVerdict{
				Profile: "reviewer", Verdict: ReviewVerdictBlock, RecordedAt: time.Now(), Reasons: []string{"run the migrations first"}})
			exit(fixed, TerminalSucceeded, nil)
			if !tc.lesson {
				noLessonDrafted(t, f.o, &f.state, "ENG-1", 0, "an exogenous failure teaches nothing")
				return
			}
			rep := awaitLessonEvent(t, f.o, &f.state)
			require.NoError(t, rep.Err)
			assert.Equal(t, memory.LessonProposed, rep.Outcome)
		})
	}
}

// TestFailedBeforeSuccessLeavesOutExogenousFailures: the lesson and recipe
// detector's failure list (failedBeforeSuccess) has no exogenous run.
func TestFailedBeforeSuccessLeavesOutExogenousFailures(t *testing.T) {
	hist := []CompletedRun{
		{Identifier: "ENG-1", Status: "failed", RunID: "a", FaultClass: FaultExogenous, FaultCause: FaultCauseNetwork},
		{Identifier: "ENG-1", Status: "stalled", RunID: "b", FaultClass: FaultUnknown},
		{Identifier: "ENG-1", Status: "failed", RunID: "c", FaultClass: FaultExogenous, FaultCause: FaultCauseProvider},
		{Identifier: "ENG-1", Status: "succeeded", RunID: "d"},
	}
	failed, _, ok := failedBeforeSuccess(hist, "ENG-1", "d")
	require.True(t, ok)
	require.Len(t, failed, 1)
	assert.Equal(t, "b", failed[0].RunID)
	_, _, ok = failedBeforeSuccess([]CompletedRun{hist[0], hist[2], hist[3]}, "ENG-1", "d")
	assert.False(t, ok, "only exogenous failures: nothing failed before the success")
}

// TestSystemicFaultRaisesOneAlertAndHoldsDispatch (acceptance 3): runs on
// three distinct issues failing with the same exogenous cause within the
// window raise one alert and hold new dispatches for that cause until it
// clears (a probe's success). A daemon-wide hold needs typed evidence, a
// contributor never probes, and one issue failing repeatedly, mixed causes,
// old failures or unknown failures raise nothing.
func TestSystemicFaultRaisesOneAlertAndHoldsDispatch(t *testing.T) {
	trackerDown := trackerCallError{err: &tracker.APIStatusError{Status: 503}}
	network := errors.New("fatal: unable to access: Could not resolve host: github.com")
	gate := func(o *Orchestrator, state *State, ident string, now time.Time) gateResult {
		return o.gateDispatch(state, gateRequest{identifier: ident,
			in: dispatchTargetInput{DefaultCommand: "claude", DefaultBackend: "claude"}}, now)
	}

	t.Run("three issues, typed evidence: one alert and a daemon-wide hold", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 6)
		state := NewState(o.cfg)
		for i := range 2 {
			state = failExit(t, o, state, issues[i], "claude", 0, trackerDown)
		}
		assert.Empty(t, feedOf(state, FeedSystemicFault), "two issues are not systemic")
		assert.False(t, gate(o, &state, "ENG-6", time.Now()).held)

		state = failExit(t, o, state, issues[2], "claude", 0, trackerDown)
		alerts := feedOf(state, FeedSystemicFault)
		require.Len(t, alerts, 1, "one alert")
		assert.Equal(t, FaultCauseTracker, alerts[0].Payload.FaultCause)
		assert.Equal(t, 3, alerts[0].Payload.Count)
		state = failExit(t, o, state, issues[3], "claude", 0, trackerDown)
		assert.Len(t, feedOf(state, FeedSystemicFault), 1, "a fourth failure raises no second alert")

		now := time.Now()
		res := gate(o, &state, "ENG-6", now)
		require.True(t, res.held, "a new dispatch is held")
		assert.Equal(t, systemicHoldKey(FaultCauseTracker), res.hold.Key)
		assert.Equal(t, IneligibleSystemicFault, IneligibleReason(issues[5], state, o.cfg))

		// Past the cooldown one probe is admitted, never a contributor.
		later := now.Add(systemicFaultCooldown + time.Second)
		o.advanceSystemicFaults(&state, later)
		assert.True(t, gate(o, &state, issues[0].Identifier, later).held, "a contributor never probes")
		assert.False(t, gate(o, &state, "ENG-5", later).held, "the probe")
		assert.True(t, gate(o, &state, "ENG-6", later).held, "one probe at a time")

		// The probe succeeds: the fault clears and dispatch resumes.
		attempt := 0
		state.Running[issues[4].ID] = &RunEntry{Issue: issues[4], Backend: "claude", RetryAttempt: &attempt, StartedAt: later, RunID: "probe"}
		state = o.handleEvent(t.Context(), state, OrchestratorEvent{Type: EventWorkerExited, IssueID: issues[4].ID,
			RunEntry: &RunEntry{Issue: issues[4], TerminalReason: TerminalSucceeded, RetryAttempt: &attempt}})
		assert.Len(t, feedOf(state, FeedSystemicFaultCleared), 1)
		assert.Empty(t, state.SystemicFaults)
		assert.False(t, gate(o, &state, "ENG-6", later).held, "cleared: dispatch resumes")
	})

	t.Run("a hold no outside issue probes ends by itself", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 3)
		state := NewState(o.cfg)
		for i := range 3 {
			state = failExit(t, o, state, issues[i], "claude", 0, trackerDown)
		}
		now := time.Now()
		o.advanceSystemicFaults(&state, now.Add(systemicFaultCooldown+time.Second))
		assert.True(t, gate(o, &state, issues[1].Identifier, now.Add(systemicFaultCooldown+2*time.Second)).held)
		o.advanceSystemicFaults(&state, now.Add(3*systemicFaultCooldown))
		assert.Empty(t, state.SystemicFaults)
		assert.False(t, gate(o, &state, issues[1].Identifier, now.Add(3*systemicFaultCooldown)).held)
	})

	t.Run("text matches alert but never hold the daemon", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 4)
		state := NewState(o.cfg)
		for i := range 3 {
			state = failExit(t, o, state, issues[i], "claude", 0, network)
		}
		require.Len(t, feedOf(state, FeedSystemicFault), 1, "the alert is raised")
		assert.True(t, feedOf(state, FeedSystemicFault)[0].Payload.Until.IsZero(), "with no hold")
		assert.False(t, gate(o, &state, "ENG-4", time.Now()).held, "no daemon-wide hold on a text match")
	})

	t.Run("one issue failing again and again is not systemic", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 2)
		state := NewState(o.cfg)
		for range 5 {
			delete(state.RetryAttempts, issues[0].ID)
			state = failExit(t, o, state, issues[0], "claude", 0, trackerDown)
		}
		assert.Empty(t, feedOf(state, FeedSystemicFault))
		assert.False(t, gate(o, &state, "ENG-2", time.Now()).held)
		assert.Equal(t, []string{"ENG-1"}, state.SystemicFaults[FaultCauseTracker].Issues)
	})

	t.Run("a provider fault holds its backend", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 4)
		state := NewState(o.cfg)
		for i := range 3 {
			state = failExit(t, o, state, issues[i], "claude", 0, errors.New("turn 1: "+overloadedText))
		}
		require.Len(t, feedOf(state, FeedSystemicFault), 1)
		e := state.BackendHealth[BackendHealthKey("claude", "", "")]
		assert.Equal(t, BackendStatusLimited, e.Status, "the backend's breaker opened")
		assert.Equal(t, BackendKindOutage, e.Kind)
		res := gate(o, &state, "ENG-4", time.Now())
		require.True(t, res.held)
		assert.Equal(t, "claude", res.hold.Key)
		assert.Equal(t, IneligibleBackendLimited, IneligibleReason(issues[3], state, o.cfg))
		// The breaker closes (its probe served): the fault is cleared.
		delete(state.BackendHealth, "claude")
		o.advanceSystemicFaults(&state, time.Now())
		assert.Empty(t, state.SystemicFaults)
		assert.Len(t, feedOf(state, FeedSystemicFaultCleared), 1)
	})

	t.Run("mixed causes, old failures and unknown failures are not systemic", func(t *testing.T) {
		o, issues := faultOrchestrator(t, 6)
		state := NewState(o.cfg)
		state = failExit(t, o, state, issues[0], "claude", 0, trackerDown)
		state = failExit(t, o, state, issues[1], "claude", 0, errors.New("no space left on device"))
		state = failExit(t, o, state, issues[2], "claude", 0, network)
		for i := 3; i < 6; i++ {
			state = failExit(t, o, state, issues[i], "claude", 0, errors.New("turn 1: "+agentFailureText))
		}
		assert.Empty(t, feedOf(state, FeedSystemicFault))
		assert.False(t, gate(o, &state, "ENG-9", time.Now()).held)

		// Two issues, then the window passes: the third starts a new count.
		sf := state.SystemicFaults[FaultCauseTracker]
		sf.Issues, sf.Typed = []string{"ENG-4", "ENG-5"}, []string{"ENG-4", "ENG-5"}
		sf.WindowStart = time.Now().Add(-systemicFaultWindow - time.Minute)
		state.SystemicFaults[FaultCauseTracker] = sf
		state = failExit(t, o, state, issues[5], "claude", 0, trackerDown)
		assert.Empty(t, feedOf(state, FeedSystemicFault), "failures outside the window do not add up")
		assert.Equal(t, []string{"ENG-6"}, state.SystemicFaults[FaultCauseTracker].Issues)
	})
}

// TestBaseRedHoldStartsNoInputRequiredAutomation: a verify hold that is
// blocked on its base starts no input_required helper; another hold does.
func TestBaseRedHoldStartsNoInputRequiredAutomation(t *testing.T) {
	for _, tc := range []struct {
		cause   string
		claimed bool
	}{{FaultCauseBaseRed, false}, {"", true}} {
		cfg := automationBaseCfg()
		cfg.Agent.Profiles = map[string]config.AgentProfile{"input-responder": {Command: "claude", Backend: "claude"}}
		o := newOrchestratorForTest(cfg)
		o.SetInputRequiredAutomations([]InputRequiredAutomation{{ID: "helper", ProfileName: "input-responder"}})
		state := NewState(cfg)
		issue := automationIssue("Todo")
		entry := &InputRequiredEntry{IssueID: issue.ID, Identifier: issue.Identifier, Context: "Signed checks failed",
			FaultCause: tc.cause, QueuedAt: time.Now()}
		o.dispatchMatchingInputRequiredAutomations(t.Context(), &state, issue, entry, time.Now(), nil)
		_, claimed := state.Claimed[issue.ID]
		assert.Equal(t, tc.claimed, claimed, "cause %q", tc.cause)
	}
}

// TestClassifyExit: a stall has no error line (unknown); a cancelled or
// successful exit gets no class; an exit the worker classed keeps it.
func TestClassifyExit(t *testing.T) {
	o, issues := faultOrchestrator(t, 1)
	ev := func(reason TerminalReason, err error, class FaultClass, cause string) OrchestratorEvent {
		return OrchestratorEvent{Error: err, RunEntry: &RunEntry{Issue: issues[0], TerminalReason: reason, FaultClass: class, FaultCause: cause}}
	}
	assert.Equal(t, Fault{Class: FaultUnknown}, o.classifyExit(ev(TerminalStalled, nil, "", "")))
	assert.Equal(t, Fault{}, o.classifyExit(ev(TerminalFailed, context.Canceled, "", "")))
	assert.Equal(t, Fault{}, o.classifyExit(ev(TerminalSucceeded, nil, "", "")))
	assert.Equal(t, Fault{Class: FaultExogenous, Cause: FaultCauseProvider},
		o.classifyExit(ev(TerminalFailed, errors.New("turn 1: "+overloadedText), "", "")), "a text match is not typed")
	assert.Equal(t, Fault{Class: FaultExogenous, Cause: FaultCauseBaseRed},
		o.classifyExit(ev(TerminalInputRequired, nil, FaultExogenous, FaultCauseBaseRed)))
}

// refreshFailTracker fails only the worker's between-turn state refresh.
type refreshFailTracker struct {
	*tracker.MemoryTracker
	err error
}

func (r refreshFailTracker) FetchIssueStatesByIDs(context.Context, []string) ([]domain.Issue, error) {
	return nil, r.err
}

// TestWorkerMarksItsTrackerReadFailure (#390): the worker's own tracker read
// failing is the one worker exit the classifier may call a tracker fault.
func TestWorkerMarksItsTrackerReadFailure(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 3
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	runner := fixedResultRunner{result: agent.TurnResult{InputTokens: 10, OutputTokens: 5}}
	o := New(cfg, refreshFailTracker{MemoryTracker: mt, err: &tracker.APIStatusError{Status: 503}}, runner, nil)
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "", true, nil, nil, nil)
	var exit OrchestratorEvent
	for exit.Type != EventWorkerExited {
		select {
		case exit = <-o.events:
		default:
			t.Fatal("no exit")
		}
	}
	require.Equal(t, TerminalFailed, exit.RunEntry.TerminalReason)
	var tc trackerCallError
	require.ErrorAs(t, exit.Error, &tc)
	assert.Equal(t, Fault{Class: FaultExogenous, Cause: FaultCauseTracker, Typed: true},
		classifyFault(exit.Error, exit.Limit, defaultFaultSignatures()))
}
