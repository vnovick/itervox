package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/sysmon"
)

// TestOptionalTimeFieldsOmitWhenAbsent locks the v0.2.0 audit P1-5 contract:
// every `*time.Time,omitempty` field must be dropped from the JSON output
// when its pointer is nil, not emitted as "0001-01-01T00:00:00Z". A future
// regression that swaps the pointer back to a value type would re-introduce
// the year-0001 leak and fail here.
//
// Required time fields (QueuedAt / FiredAt — no omitempty) intentionally
// fall outside this contract: a missing required value emitting year-0001
// is a separate concern, surfaced by validation at the consumer.
func TestOptionalTimeFieldsOmitWhenAbsent(t *testing.T) {
	cases := map[string][]string{
		"AutomationQueueRow":             {"lastFiredAt", "lastAttemptAt"},
		"AutomationQueueBackpressureRow": {"lastRejectedAt"},
		"DependencyAuditRow":             {"firstBlockedAt", "unblockedAt", "lastAuditedAt"},
	}
	values := map[string]any{
		"AutomationQueueRow":             AutomationQueueRow{},
		"AutomationQueueBackpressureRow": AutomationQueueBackpressureRow{},
		"DependencyAuditRow":             DependencyAuditRow{},
	}
	for name, optionalKeys := range cases {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(values[name])
			require.NoError(t, err)
			serialized := string(data)
			for _, key := range optionalKeys {
				assert.False(t, strings.Contains(serialized, `"`+key+`":`),
					"%s should omit %q on zero value (got %s)", name, key, serialized)
			}
		})
	}
}

// TestStateSnapshotSerializesSelfReentryDropCounter locks the gaps_11 G-11
// wire contract: the counter serializes under the camelCase key the Zod
// schema expects, and omitempty drops it while the daemon has never
// suppressed a self-reentrant dispatch (so old-snapshot consumers see no
// field rather than a noisy zero).
func TestStateSnapshotSerializesSelfReentryDropCounter(t *testing.T) {
	data, err := json.Marshal(StateSnapshot{AutomationDropsSelfReentryTotal: 4})
	require.NoError(t, err)
	assert.Contains(t, string(data), `"automationDropsSelfReentryTotal":4`)

	zero, err := json.Marshal(StateSnapshot{})
	require.NoError(t, err)
	assert.NotContains(t, string(zero), "automationDropsSelfReentryTotal")
}

// TestGenerateDTOFixturesForZodParity emits a canonical JSON fixture per
// snapshot DTO under web/src/types/fixtures/. The Vitest suite reads these
// fixtures and asserts each one parses against its Zod counterpart. The
// pairing closes the v0.2.0 audit P1-14 gap: a Go-side field change without
// the matching Zod update will surface here on the next `make verify`
// instead of silently breaking the dashboard SSE parse boundary at runtime.
//
// Fixtures are regenerated every run; a stale fixture on disk that no longer
// matches the current DTO shape would let drift slip through unnoticed.
func TestGenerateDTOFixturesForZodParity(t *testing.T) {
	dir := fixturesDir(t)
	require.NoError(t, os.MkdirAll(dir, 0o755))

	at := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)
	lastFailedAt := at.Add(10 * time.Second)
	resetAt := at.Add(10 * time.Minute)
	tptr := func(t time.Time) *time.Time { return &t }

	fixtures := map[string]any{
		"AutomationQueueRow.json": AutomationQueueRow{
			ID:                "queue-id-1",
			AutomationID:      "auto-impl",
			TriggerType:       "cron",
			Identifier:        "ENG-1",
			Title:             "Sample automation queued entry",
			IssueState:        "Todo",
			Profile:           "implementer",
			Backend:           "claude",
			Status:            "queued",
			Reason:            "queue_full",
			ReasonDetail:      "100/100 slots used",
			QueuedAt:          at,
			FiredAt:           at.Add(5 * time.Minute),
			LastFiredAt:       tptr(at.Add(4 * time.Minute)),
			LastAttemptAt:     tptr(at.Add(3 * time.Minute)),
			AttemptCount:      2,
			Cron:              "0 9 * * 1-5",
			Timezone:          "UTC",
			PRURL:             "https://github.com/example/repo/pull/42",
			InputContext:      "needs clarification on scope",
			ErrorMessage:      "tracker timeout",
			SwitchedToProfile: "implementer-fallback",
			SwitchedToBackend: "codex",
			MoveToState:       "Todo",
		},
		"AutomationQueueBackpressureRow.json": AutomationQueueBackpressureRow{
			Length:             5,
			MaxLength:          100,
			Saturated:          false,
			PausedProducers:    false,
			RejectedSinceBoot:  3,
			LastRejectedAt:     tptr(at),
			LastRejectedReason: "queue_full",
		},
		"DependencyAuditRow.json": DependencyAuditRow{
			Identifier:            "ENG-9",
			IssueState:            "Backlog",
			Status:                "blocked",
			Sources:               []string{"tracker_relation", "issue_text"},
			BlockedBy:             []BlockerRefRow{{ID: "blocker-1", Identifier: "ENG-5", State: "In Progress", URL: "https://linear.app/x/issue/ENG-5"}},
			UnresolvedBlockers:    []BlockerRefRow{{ID: "blocker-1", Identifier: "ENG-5", State: "In Progress"}},
			ResolvedBlockers:      []BlockerRefRow{{ID: "blocker-2", Identifier: "ENG-3", State: "Done"}},
			WasBlocked:            true,
			FirstBlockedAt:        tptr(at.Add(-2 * time.Hour)),
			UnblockedAt:           tptr(at.Add(-1 * time.Hour)),
			LastAuditedAt:         tptr(at),
			LastTransitionVersion: 7,
			LastTransitionReason:  "blockers_resolved",
		},
		"DependencyGraphNodeRow.json": DependencyGraphNodeRow{
			ID:         "node-1",
			Identifier: "ENG-1",
			Title:      "Dependent task",
			State:      "Todo",
			Status:     "blocked",
			Running:    false,
			Queued:     true,
			Terminal:   false,
			UpdatedAt:  at.Format(time.RFC3339),
			URL:        "https://linear.app/x/issue/ENG-1",
		},
		"DependencyGraphEdgeRow.json": DependencyGraphEdgeRow{
			ID:               "edge-1",
			SourceIdentifier: "ENG-5",
			TargetIdentifier: "ENG-1",
			SourceState:      "In Progress",
			TargetState:      "Todo",
			Resolved:         false,
			SourceKnown:      true,
			Origin:           "tracker",
			Gating:           true,
		},
		"DependencyCycleRow.json": DependencyCycleRow{
			Members:    []string{"ENG-1", "ENG-2"},
			Kind:       "tracker",
			DetectedAt: at,
		},
		"DependencyAttentionRow.json": DependencyAttentionRow{
			Identifier:   "ENG-1",
			Blockers:     []string{"ENG-2"},
			BlockedSince: at.Add(-3 * time.Hour),
			Kind:         "cycle",
		},
		"IssueStatusChangeRow.json": IssueStatusChangeRow{
			FromState:    "Todo",
			ToState:      "In Progress",
			Source:       "automation",
			AutomationID: "auto-impl",
			TriggerType:  "blockers_resolved",
			ProfileName:  "implementer",
			Backend:      "claude",
			WorkerHost:   "local",
			At:           at,
		},
		"OutboxEntryRow.json": OutboxEntryRow{
			ID:            "entry-1",
			Kind:          "update_state",
			Identifier:    "ENG-1",
			TargetState:   "Done",
			Attempts:      2,
			LastError:     "tracker: 500 internal server error",
			Degraded:      false,
			EnqueuedAt:    at,
			NextAttemptAt: at.Add(20 * time.Second),
			LastFailedAt:  &lastFailedAt,
		},
		// CORE-091 — totals with a Claude cost and a Codex run (cost-unknown),
		// and a daemon that has seen no Claude cost yet (null, never omitted).
		"Totals.json": TotalsRow{
			InputTokens: 12000, OutputTokens: 3400, CostUSDEstimated: fptr(0.4213),
			CostCoverage: TotalsCoverageRow{ClaudeRuns: 3, CodexRuns: 1},
		},
		"TotalsCostUnknown.json": TotalsRow{InputTokens: 500, OutputTokens: 40, CostCoverage: TotalsCoverageRow{CodexRuns: 1}},
		// Runs per backend and the backends that reported a cost: OpenCode did,
		// Cursor did not (left out of the estimate).
		"TotalsByBackend.json": TotalsRow{
			InputTokens: 900, OutputTokens: 90, CostUSDEstimated: fptr(0.31),
			CostCoverage: TotalsCoverageRow{
				ClaudeRuns: 1, RunsByBackend: map[string]int{"claude": 1, "opencode": 2, "cursor": 1},
				CostBackends: []string{"claude", "opencode"},
			},
		},
		// CORE-175 — one acknowledgement row.
		"FailureAckRow.json": FailureAckRow{Identifier: "ENG-1", UpTo: at},
		// System visibility: a live run's sample, a finished run's summary,
		// the snapshot's system block and an activity report.
		"RunUsage.json": sysmon.RunUsage{RunID: "run-1", Identifier: "ENG-1", Live: true, CPUPercent: 82.5, CPUSeconds: 41.2,
			RSSBytes: 734003200, PeakRSSBytes: 912261120, Processes: 6, PeakProcesses: 9, DiskReadBytes: 1 << 20,
			DiskWriteBytes: 3 << 20, DiskIOKnown: true, NetConnections: 2, Samples: 30, StartedAt: at, SampledAt: at,
			TopCommands: []sysmon.ChildCommand{{PID: 4242, Name: "node", Args: "cli.js --print", CPUPercent: 61.2, RSSBytes: 512 << 20}}},
		"RunSummary.json": sysmon.RunSummary{CPUSeconds: 120.5, PeakCPUPercent: 180, LastRSSBytes: 1 << 29, PeakRSSBytes: 1 << 30,
			PeakProcesses: 12, DiskReadBytes: 1 << 20, DiskWriteBytes: 2 << 20, Commands: 41, FilesWritten: 12, Connections: 3,
			ActivityMode: sysmon.ModeSampled, Samples: 300},
		"SystemStatus.json": sysmon.SystemStatus{Platform: "linux", ActivityMode: sysmon.ModeSampled,
			ActivityModeReason: "precise mode unavailable: tracefs is not mounted at /sys/kernel/tracing",
			Machine: sysmon.MachineStatus{Load1: 1.5, Load5: 1.2, Load15: 0.9, LoadKnown: true, CPUCount: 8,
				MemTotalBytes: 16 << 30, MemAvailableBytes: 6 << 30, MemPressure: sysmon.PressureOK,
				Disk:          &sysmon.DiskStatus{Path: "/home/me/.itervox/workspaces/app", FreeBytes: 4 << 30, TotalBytes: 500 << 30},
				DiskWarnBytes: 5 << 30, DiskLow: true, SampledAt: at},
			Runs: sysmon.RunsTotal{Runs: 2, CPUPercent: 120.5, RSSBytes: 1 << 30, Processes: 11}},
		"ActivityReport.json": sysmon.ActivityReport{Identifier: "ENG-1", RunID: "run-1", Live: true, Mode: sysmon.ModeSampled,
			Platform: "linux", Supports: sysmon.ActivitySupport{Commands: true, Files: true, Connections: true},
			Notes:     []string{"Sampled every 2s from /proc: short-lived processes, files and connections between two samples may be missed."},
			Workspace: "/ws/ENG-1", StartedAt: at, UpdatedAt: at,
			Commands:    []sysmon.CommandRecord{{Name: "git", Args: "status --short", PID: 4300, Count: 3, FirstAt: at, LastAt: at}},
			Files:       []sysmon.FileRecord{{Path: "/ws/ENG-1/main.go", Write: true, Command: "node", Count: 2, FirstAt: at, LastAt: at}, {Path: "/home/me/.npmrc", Write: true, OutsideWorkspace: true, Count: 1, FirstAt: at, LastAt: at}},
			Connections: []sysmon.ConnRecord{{Protocol: "tcp", Remote: "140.82.112.3:443", State: "ESTABLISHED", Command: "git", Count: 1, FirstAt: at, LastAt: at}},
			Runs:        []sysmon.ActivityRunRef{{RunID: "run-1", StartedAt: at, Live: true}}},
		"FailureRow.json": FailureRow{
			Kind:       "outbox",
			Identifier: "ENG-1",
			Source:     "comment",
			Message:    "outbox comment delivery failed, will retry: linear: 502",
			OccurredAt: at,
			RecordedAt: lastFailedAt,
			Count:      3,
		},
		// CORE-055 — a limited breaker (published reset), a healthy row
		// (limitedUntil null, never omitted) and an auto-switch row.
		"BackendHealthRow.json": BackendHealthRow{
			Backend:        "claude",
			Host:           "build-1",
			Status:         BackendHealthLimited,
			Kind:           "quota",
			LimitType:      "five_hour",
			LimitedUntil:   &resetAt,
			RetryAt:        &resetAt,
			Since:          tptr(at),
			ProbeIssue:     "",
			HeldIssues:     2,
			ReroutedIssues: 1,
		},
		"BackendHealthRowHealthy.json": BackendHealthRow{Backend: "codex", Status: BackendHealthHealthy},
		"AutoSwitchRow.json": AutoSwitchRow{
			Identifier:  "ENG-3",
			Source:      "backend_fallback",
			FromBackend: "claude",
			FromProfile: "coder",
			ToBackend:   "codex",
			ToProfile:   "coder-codex",
			Reason:      "backend_fallback: claude limited until 2026-05-25T12:10:00Z",
			SwitchedAt:  tptr(at),
		},
		"TrackerErrorRow.json": TrackerErrorRow{
			At:                  at,
			Op:                  "poll",
			Kind:                "rate_limited",
			Message:             "tracker: linear rate limited",
			ResetAt:             &resetAt,
			ConsecutiveFailures: 2,
		},
		// #117 — a stale store sync with a classified error and pending
		// writes, and a fresh direct-mode one with nothing optional set.
		"SyncStatusRow.json": SyncStatusRow{
			Mode:                SyncModeStore,
			LastPullAt:          tptr(at),
			LagMs:               func() *int64 { v := int64(12 * 60 * 1000); return &v }(),
			LagWarnAfterMs:      300000,
			Stale:               true,
			SyncIntervalMs:      60000,
			CursorAt:            tptr(at.Add(-time.Minute)),
			ConsecutiveFailures: 4,
			LastError:           &SyncErrorRow{At: lastFailedAt, Kind: "network", Message: "tracker unreachable (network error)"},
			PendingWrites:       3,
			PendingUrgent:       1,
			PendingBatched:      1,
			PendingRetrying:     1,
			PendingDegraded:     0,
			PendingRateLimited:  1,
			OldestPendingAt:     tptr(at.Add(-2 * time.Minute)),
			NextPushAt:          tptr(resetAt),
			PushIntervalMs:      10000,
		},
		"SyncStatusRowDirect.json": SyncStatusRow{Mode: SyncModeDirect, LagWarnAfterMs: 300000, SyncIntervalMs: 30000},
		// #187 — a slow in-flight poll under an open tracker breaker, and an
		// idle healthy one with nothing optional set.
		"TrackerPollRow.json": TrackerPollRow{
			InFlight:                     true,
			StartedAt:                    tptr(at.Add(-50 * time.Second)),
			RunningForMs:                 50000,
			LastFinishedAt:               tptr(at.Add(-2 * time.Minute)),
			LastDurationMs:               1200,
			SlowAfterMs:                  45000,
			Slow:                         true,
			Degraded:                     true,
			BreakerOpenUntil:             tptr(at.Add(time.Minute)),
			ConsecutiveTransportFailures: 3,
		},
		"TrackerPollRowIdle.json": TrackerPollRow{SlowAfterMs: 45000},
		// The evidence report as an admin sees it: every section filled.
		"EvidenceReport.json": evidenceForScope(EvidenceReport{
			Identifier: "ENG-1", Title: "Fix the parser", GeneratedAt: at,
			Runs: []EvidenceRun{{
				RunID: "run-1", Kind: "worker", Profile: "coder", Backend: "claude", ProfileModel: "claude-sonnet-4-5",
				Status: "succeeded", StartedAt: at, FinishedAt: tptr(at.Add(time.Minute)), ElapsedMs: 60000, TurnCount: 3,
				PromptDigest: strings.Repeat("a", 64), PromptParts: &HistoryPromptParts{Soul: "s", Template: "t"},
				RulesHash: "rh", RuleIDs: []string{"r1"}, MemoryIDs: []string{"m1"}, Playbook: "bugfix",
				Steers:     []EvidenceSteer{{At: at, Delivery: "live", Text: "check the tests"}},
				BranchName: "eng-1", PRURL: "https://github.com/o/r/pull/1",
				Checks: &EvidenceRunChecks{
					Evidence: &EvidenceGate{Required: []string{"tests", "ci"}, Failed: []string{"ci"}, CheckedAt: at},
					Signed:   &EvidenceGate{Required: []string{"lint"}, Passed: true, CheckedAt: at, AttestRunID: "20260525T120000Z_coder"},
				},
			}, {RunID: "run-2", Kind: "reviewer", Status: "running", Live: true, StartedAt: at, RetryAttempt: 1, ReviewVerdict: ""},
				// #390: a run that failed for a reason outside it.
				{RunID: "run-0", Kind: "worker", Profile: "coder", Status: "failed", StartedAt: at, FinishedAt: tptr(at),
					FaultClass: "exogenous", FaultCause: "provider"}},
			Retry: &EvidenceRetry{Attempt: 2, DueAt: at},
			Reviews: EvidenceReviews{
				Verdicts: []EvidenceVerdict{{Profile: "reviewer", Verdict: "approve", Backend: "codex", RecordedAt: at, Reasons: 1, Comments: 2}},
				Outcome:  &EvidenceOutcome{Approvals: 1, Quorum: "any_block"},
			},
			SignedChecks: []EvidenceSignedRun{{AttestRunID: "20260525T120000Z_coder", Profile: "coder", Sealed: true, Verified: true,
				Checks: []EvidenceSignedCheck{{Name: "lint", Passed: true, Verified: true, StartedAt: at, DurationMs: 900}}}},
			GuardrailBlocks: []EvidenceGuardrailBlock{{At: at, Kind: "force_push"}},
			LabelTransitions: []EvidenceLabelTransition{{At: at, State: "Done", Outcome: "applied",
				Added: []string{"itervox-built"}, Removed: []string{"itervox-compatible"}}},
			PushLane: &EvidencePushLane{Lane: "human", PathsTotal: 3, PathsKept: 1, Truncated: true,
				WriterBackends: []string{"claude"}, RunID: "run-1", UpdatedAt: at},
			Approvals: []EvidenceApproval{{At: at, Kind: EvidenceApprovalGuardrail, Decision: EvidenceDecisionApproved,
				Via: "dashboard", RunID: "run-1", Push: true, Actor: "dashboard:tok_1"},
				{At: at, Kind: EvidenceApprovalGuardrail, Decision: EvidenceDecisionPending, PathsTotal: 4}},
			PullRequests: []EvidencePullRequest{{URL: "https://github.com/o/r/pull/1", Branch: "eng-1", State: "merged",
				RecordedAt: tptr(at), MergedAt: tptr(at.Add(time.Hour))}},
			Limits: EvidenceLimits{FeedSince: tptr(at), FeedMaxAgeHours: 168, HistoryRuns: 1, ReviewsSessionOnly: true},
		}, apitokens.ScopeAdmin, map[string]string{"tok_1": "ops"}),
		// …and an issue with nothing recorded, as a viewer sees it.
		"EvidenceReportEmpty.json": evidenceForScope(EvidenceReport{Identifier: "ENG-2", GeneratedAt: at},
			apitokens.ScopeViewer, nil),
	}

	for name, value := range fixtures {
		data, err := json.MarshalIndent(value, "", "  ")
		require.NoErrorf(t, err, "marshal %s", name)
		// Trailing newline keeps the file POSIX-friendly and diff-stable.
		data = append(data, '\n')
		path := filepath.Join(dir, name)
		require.NoErrorf(t, os.WriteFile(path, data, 0o644), "write %s", path)
	}
}

// fixturesDir resolves the canonical fixture directory relative to the
// repository root by walking up from this test file. Hard-coding "../../web"
// would break if the package is ever moved; runtime.Caller anchors to the
// actual file location.
func fixturesDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller failed")
	// internal/server/dto_fixtures_test.go → repo root → web/src/types/fixtures
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	return filepath.Join(repoRoot, "web", "src", "types", "fixtures")
}

func fptr(f float64) *float64 { return &f }
