package main

import (
	"path/filepath"
	"sort"
	"time"

	"github.com/vnovick/itervox/internal/automationconfig"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/depsanalysis"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// snapshot_build.go — buildSnapFunc, extracted out of main.go (outbox
// Task 4 size-budget) so main.go stays under its 2000-line cap. See
// go-package-hygiene: split by responsibility, not alphabet — this file's
// sole concern is wiring the live orchestrator/tracker/config into the
// StateSnapshot closure server.New consumes.

// buildSnapFunc returns the StateSnapshot function wired to the live orchestrator,
// tracker, and config. Extracted from run() to keep that function scannable.
func buildSnapFunc(orch *orchestrator.Orchestrator, tr tracker.Tracker, cfg *config.Config, appSessionID string, logBuf *logbuffer.Buffer, workflowPath string, depsSvc *depsAnalyzerService, ob *outbox.Outbox) func() server.StateSnapshot {
	// projectName is computed once at construction time (not per snapshot) —
	// neither the tracker slug nor the workflow path change within a daemon
	// run (config reload restarts the process, so this closure is recreated).
	projectName := resolveProjectName(cfg, workflowPath)
	// depsSidecar is mtime-cached; Latest() reads the sidecar only when the
	// file has changed since the last successful load. v0.2.0 todolist6.
	depsSidecar := depsanalysis.NewSidecarCache(depsanalysis.SidecarPath(filepath.Dir(workflowPath)))
	syncSrc := newSyncStatusSource(cfg, tr, ob, orch)     // #117
	lessons := newProposedLessonCounter(cfg.WorkflowPath) // #203: the Memory nav count
	return func() server.StateSnapshot {
		s := orch.Snapshot()
		now := time.Now()

		running := make([]server.RunningRow, 0, len(s.Running))
		for _, r := range s.Running {
			// #240: redacted like every other log surface, before the cut
			// (a cut secret no longer matches its pattern).
			msg := clip(logging.RedactString(r.LastMessage), 121)
			var lastEvAt string
			if r.LastEventAt != nil {
				lastEvAt = r.LastEventAt.Format(time.RFC3339)
			}
			// Subagent markers retained in this issue's log ring: an O(1)
			// read of the counter logbuffer maintains on Add (CORE-035), not
			// a copy-and-scan of up to 500 lines per running issue per
			// snapshot.
			var subCount int
			if logBuf != nil {
				subCount = logBuf.SubagentCount(r.Issue.Identifier)
			}
			// T-6: prefer the live counter (incremented from the HTTP handler
			// goroutine) over RunEntry.CommentCount because the latter is only
			// updated when the run terminates. If both are zero we omit the
			// field via omitempty.
			liveComments := r.CommentCount
			if c := orch.CommentCountFor(r.Issue.Identifier); c > liveComments {
				liveComments = c
			}
			running = append(running, server.RunningRow{
				Identifier:       r.Issue.Identifier,
				State:            r.Issue.State,
				TurnCount:        r.TurnCount,
				Tokens:           r.TotalTokens,
				InputTokens:      r.InputTokens,
				OutputTokens:     r.OutputTokens,
				LastEvent:        msg,
				LastEventAt:      lastEvAt,
				SessionID:        r.SessionID,
				WorkerHost:       r.WorkerHost,
				Backend:          r.Backend,
				Kind:             r.Kind,
				AutomationID:     r.AutomationID,
				TriggerType:      r.TriggerType,
				CommentCount:     liveComments,
				ElapsedMs:        now.Sub(r.StartedAt).Milliseconds(),
				StartedAt:        r.StartedAt,
				SubagentCount:    subCount,
				OutOfScope:       isOutOfScope(s.OutOfScope, r.Issue.Identifier), // #182
				RulesHash:        r.RulesHash,
				RuleIDs:          r.RuleIDs,
				Title:            r.Issue.Title, // #240
				Profile:          r.ProfileName, // #240
				CostUSDEstimated: r.CostUSD,     // #240
				Isolation:        r.Isolation,   // #258
			})
		}
		sort.Slice(running, func(i, j int) bool {
			return running[i].StartedAt.Before(running[j].StartedAt)
		})

		retrying := sortedRetryRows(s.RetryAttempts)
		paused := sortedPausedIdentifiers(s.PausedIdentifiers)

		var rateLimits *server.RateLimitInfo
		var activeProjectFilter []string
		if rl, ok := tr.(tracker.RateLimiter); ok {
			if snap := rl.RateLimitSnapshot(); snap != nil {
				rateLimits = &server.RateLimitInfo{
					RequestsLimit:       snap.RequestsLimit,
					RequestsRemaining:   snap.RequestsRemaining,
					RequestsReset:       snap.Reset,
					ComplexityLimit:     snap.ComplexityLimit,
					ComplexityRemaining: snap.ComplexityRemaining,
				}
			}
		}
		if tpm, ok := tr.(tracker.ProjectManager); ok {
			activeProjectFilter = tpm.GetProjectFilter()
		}
		// When no runtime filter is set but WORKFLOW.md has project_slug,
		// surface it so the TUI picker shows it as checked.
		if activeProjectFilter == nil && cfg.Tracker.ProjectSlug != "" {
			activeProjectFilter = []string{cfg.Tracker.ProjectSlug}
		}
		scopeView := trackerScopeView(tr) // #182
		profiles := orch.ProfilesCfg()
		autoClearWorkspace := orch.AutoClearWorkspaceCfg()
		depsAnalysisMode := orch.DepsAnalysisModeCfg()
		activeStates, terminalStates, completionState := orch.TrackerStatesCfg()

		var availableProfiles []string
		for name, profile := range profiles {
			if config.ProfileEnabled(profile) {
				availableProfiles = append(availableProfiles, name)
			}
		}
		sort.Strings(availableProfiles)

		var profileDefs map[string]server.ProfileDef
		if len(profiles) > 0 {
			profileDefs = make(map[string]server.ProfileDef, len(profiles))
			for n, p := range profiles {
				profileDefs[n] = profileDefFromConfig(p)
			}
		}

		history := historyRows(orch.RunHistory(), orch.PROutcomes())

		sshHostAddrs, sshHostDescs := orch.SSHHostsCfg()
		sshHostInfos := make([]server.SSHHostInfo, 0, len(sshHostAddrs))
		for _, h := range sshHostAddrs {
			sshHostInfos = append(sshHostInfos, server.SSHHostInfo{
				Host:        h,
				Description: sshHostDescs[h],
			})
		}

		// unified-dependency-graph Task 7: the dashboard graph now derives
		// solely from State.InferredDeps (event-loop reconciled, with
		// provenance flags) — dependencyGraphRows no longer reads the sidecar
		// directly. depsSidecar is still consulted below for
		// DepsLastAnalyzedAt (a separate "when did the analyzer last run"
		// concern, unrelated to graph edge derivation).
		sidecar := depsSidecar.Latest()
		dependencyGraphNodes, dependencyGraphEdges := dependencyGraphRows(s)
		var depsLastAnalyzedAt *time.Time
		if sidecar != nil && !sidecar.GeneratedAt.IsZero() {
			t := sidecar.GeneratedAt
			depsLastAnalyzedAt = &t
		}
		// DepsAnalyzeJob (#46-1) — the analyzer JobManager's current job,
		// running or terminal, independent of which HTTP request (if any)
		// started it. nil when no job has ever run this process lifetime
		// (JobManager.Latest reports false — see depsAnalyzerService.CurrentJob).
		var depsAnalyzeJob *server.DepsAnalyzeJobRow
		if row, ok := depsSvc.CurrentJob(); ok {
			depsAnalyzeJob = &row
		}
		snap := server.StateSnapshot{
			GeneratedAt:                  now,
			Counts:                       server.Counts{Running: len(running), Retrying: len(retrying), Paused: len(paused)},
			Running:                      running,
			History:                      history,
			Retrying:                     retrying,
			Paused:                       paused,
			PauseReasons:                 pauseReasonsMap(s), // M6-close BH-M6-3
			PauseNotes:                   pauseNotesMap(s),   // #375
			MaxConcurrentAgents:          orch.MaxWorkers(),
			MaxRetries:                   orch.MaxRetriesCfg(),
			FailedState:                  orch.FailedStateCfg(),
			MaxSwitchesPerIssuePerWindow: orch.MaxSwitchesPerIssuePerWindowCfg(),
			SwitchWindowHours:            orch.SwitchWindowHoursCfg(),
			RateLimits:                   rateLimits,
			TrackerKind:                  cfg.Tracker.Kind,
			DemoMode:                     demoSession != nil,
			ProjectName:                  projectName,
			ActiveProjectFilter:          activeProjectFilter,
			TrackerScope:                 scopeView.label,
			ScopeAssignee:                scopeView.assignee,
			ScopeAssigneeName:            scopeView.assigneeName,
			ScopeLabels:                  scopeView.labels,
			FilterConditions:             scopeView.conditions, // #198
			AvailableProfiles:            availableProfiles,
			ProfileDefs:                  profileDefs,
			ActiveStates:                 activeStates,
			TerminalStates:               terminalStates,
			CompletionState:              completionState,
			WorkingState:                 cfg.Tracker.WorkingState, // CORE-070; no runtime setter, not cfgMu-guarded
			BacklogStates:                cfg.Tracker.BacklogStates,
			PollIntervalMs:               cfg.Polling.IntervalMs,
			AutoClearWorkspace:           autoClearWorkspace,
			DepsAnalysisMode:             depsAnalysisMode,
			CurrentAppSessionID:          appSessionID,
			SSHHosts:                     sshHostInfos,
			DispatchStrategy:             orch.DispatchStrategyCfg(),
			DefaultBackend:               configuredBackend(cfg.Agent.Command, cfg.Agent.Backend),
			InlineInput:                  orch.InlineInputCfg(),
			Automations:                  automationconfig.DefinitionsFromConfigs(orch.AutomationsCfg()),
			AutomationQueue:              automationQueueRows(s),
			AutomationQueueBackpressure:  automationQueueBackpressureRow(s.AutomationQueueBackpressure),
			DispatchPressure:             dispatchPressureRow(s.DispatchPressure),
			// gaps_11 G-11 — the snapshot value is a struct-copy of the
			// event-loop counter (State is copied by value in storeSnap), so
			// reading it here never touches live State.
			AutomationDropsSelfReentryTotal: s.AutomationDropsSelfReentryTotal,
			DependencyAudit:                 dependencyAuditRows(s.DependencyAudit),
			// DepsRefreshingCount surfaces the in-flight batch size (not the
			// bool latch) so the dashboard can render "refreshing N" — a
			// zero-row states-only batch renders no suffix at all rather than
			// a confusing "refreshing 0" (LiveOpsStrip.tsx depsChipLabel).
			DepsRefreshingCount:       s.DepsRefreshBatchSize,
			DepsRefreshLastDurationMs: s.DepsRefreshLastDurationMs,
			DepsRefreshDegradedCount:  degradedDependencyAuditCount(s.DependencyAudit),
			DependencyGraphNodes:      dependencyGraphNodes,
			DependencyGraphEdges:      dependencyGraphEdges,
			DependencyCycles:          dependencyCycleRows(s),
			DependencyAttention:       dependencyAttentionRows(s),
			DepsAnalyzerProfile:       orch.DepsAnalyzerProfileCfg(),
			DepsLastAnalyzedAt:        depsLastAnalyzedAt,
			DepsAnalyzeJob:            depsAnalyzeJob,
			AvailableModels:           convertModelsForSnapshot(orch.AvailableModelsCfg()), // CORE-160: runtime-mutable
			SupportedAgentActions:     config.SupportedAgentActions(),
			ReviewerProfile:           func() string { p, _ := orch.ReviewerCfg(); return p }(),
			AutoReview:                func() bool { _, a := orch.ReviewerCfg(); return a }(),
			CandidateSeen:             snapshotCandidateSeenRows(s.CandidateSeen),
			// outbox Task 4 — ob.Snapshot() is the outbox's own global
			// enqueue-order copy (empty when cfg.Tracker.Outbox is false;
			// the handle is still constructed but nothing is ever
			// enqueued into it — see the ob construction comment above).
			// OutboxSyncing is the sorted join-key list the web matches
			// against /api/v1/issues rows by Identifier.
			OutboxEntries: outboxEntryRows(ob.Snapshot()),
			OutboxSyncing: outboxSyncingRows(s.OutboxSyncing),
			// CORE-044 — most recent tracker failure (poll or failed-state move).
			LastTrackerError: trackerErrorRow(s),
			// #117 — pull lag and pending writes, from the store's and the
			// outbox's own accessors (never orchestrator.State).
			SyncStatus: syncSrc.row(now),
			// #187 — the off-loop tracker poll: in flight, slow, degraded.
			TrackerPoll: trackerPollRow(s, now),
			// CORE-046 — the RecentFailures ring (always an array).
			RecentFailures: recentFailureRows(s),
			// CORE-175 — operator acks of worker failures + the capability
			// that makes the dashboard offer the action.
			FailureAcks:  failureAckRows(s),
			Capabilities: []string{server.CapabilityFailureAck, server.CapabilityDispatchPause, server.CapabilityHalt, server.CapabilityRunContext, server.CapabilityChangeReview, server.CapabilityReviewContinue, server.CapabilityIssueEvidence, server.CapabilityIssuePlan},
			// #213 — the daemon-wide dispatch pause and the feed head.
			DispatchPaused: dispatchPauseRow(s.DispatchPaused),
			FeedSeq:        s.FeedSeq,
			// CORE-091 — daemon-session token / estimated-cost totals.
			Totals: totalsRow(s),
			// CORE-055 — agent backend breakers and auto-switch provenance.
			BackendHealth: backendHealthRows(s, knownBackends(cfg, profiles)),
			AutoSwitches:  autoSwitchRows(s),
			// #203 — proposed lessons waiting in the Memory page's queue.
			ProposedLessons: lessons.Count(),
			// Review and continue: reviews waiting for their next run.
			QueuedReviews: queuedReviewRows(s.ReviewContinuations),
		}
		// Stale threshold for the dashboard badge: pick the longest
		// MaxAgeMinutes across all enabled input_required automations. If no
		// rule configures one, fall back to 24h so abandoned entries still
		// surface visually even when no automation guards against them.
		staleAfter := longestInputRequiredMaxAge(orch.AutomationsCfg(), 24*time.Hour)
		snap.InputRequired = sortedInputRequiredRows(s.InputRequiredIssues, s.PendingInputResumes, staleAfter, now)
		snap.NeedsPerson = needsPersonRows(s.NeedsPerson) // #389
		snap.PRLanes = prLaneRows(s.PRLanes)              // #389
		snap.NeedsYou = server.BuildNeedsYouLane(snap.InputRequired, snap.NeedsPerson, issueTitles(snap.Running, snap.History), snap.ProjectName)
		// Surface in-flight WORKFLOW.md reload failures (T-26). nil when valid.
		snap.ConfigInvalid = loadConfigInvalid()
		snap.PolicyChanged = loadPolicyAlert()
		return snap
	}
}

// isOutOfScope reports whether identifier is in the orchestrator's
// out-of-scope set (#182).
func isOutOfScope(set map[string]struct{}, identifier string) bool {
	_, ok := set[identifier]
	return ok
}

// historyPromptParts maps a run's per-component prompt digests (#186); nil
// when none were recorded.
func historyPromptParts(p orchestrator.PromptParts) *server.HistoryPromptParts {
	if p == (orchestrator.PromptParts{}) {
		return nil
	}
	return &server.HistoryPromptParts{Soul: p.Soul, Instructions: p.Instructions, Rules: p.Rules, Memory: p.Memory, Playbook: p.Playbook, Task: p.Task, Knowledge: p.Knowledge, Related: p.Related, Pack: p.Pack, Skills: p.Skills, Template: p.Template}
}

// historySteers maps a run's delivered operator messages (#186).
func historySteers(steers []orchestrator.RunSteer) []server.HistorySteer {
	if len(steers) == 0 {
		return nil
	}
	out := make([]server.HistorySteer, len(steers))
	for i, s := range steers {
		out[i] = server.HistorySteer{Text: s.Text, At: s.At, Delivery: s.Delivery}
	}
	return out
}

// historyRows maps the run history to its API rows, with each run's PR
// outcome from the outcome ledger (cost and outcome visibility).
func historyRows(completedRuns []orchestrator.CompletedRun, prs []orchestrator.PROutcome) []server.HistoryRow {
	outcomes := make(map[string]string, len(prs))
	for _, pr := range prs {
		outcomes[pr.PRURL] = pr.State
	}
	history := make([]server.HistoryRow, 0, len(completedRuns))
	for _, r := range completedRuns {
		history = append(history, server.HistoryRow{
			Identifier:   r.Identifier,
			Title:        r.Title,
			StartedAt:    r.StartedAt,
			FinishedAt:   r.FinishedAt,
			ElapsedMs:    r.ElapsedMs,
			TurnCount:    r.TurnCount,
			TotalTokens:  r.TotalTokens,
			InputTokens:  r.InputTokens,
			OutputTokens: r.OutputTokens,
			Status:       r.Status,
			WorkerHost:   r.WorkerHost,
			Backend:      r.Backend,
			Kind:         r.Kind,
			SessionID:    r.SessionID,
			AppSessionID: r.AppSessionID,
			AutomationID: r.AutomationID,
			TriggerType:  r.TriggerType,
			CommentCount: r.CommentCount,
			RulesHash:    r.RulesHash,
			RuleIDs:      r.RuleIDs,
			MemoryIDs:    r.MemoryIDs,  // #202
			RelatedIDs:   r.RelatedIDs, // related work (manager.md §3)
			ProfileName:  r.ProfileName,
			// #186: prompt version, run ID and steering history.
			RunID:        r.RunID,
			PromptDigest: r.PromptDigest,
			PromptParts:  historyPromptParts(r.PromptParts),
			Playbook:     r.Playbook, // #218
			// packs §8
			Pack:                    r.Pack,
			PackLockHash:            r.PackLockHash,
			PackOverridePermissions: r.PackOverridePermissions,
			Steers:                  historySteers(r.Steers),
			SteersDropped:           r.SteersDropped,
			PolicyChanged:           r.PolicyChanged, // approval integrity
			// Review and continue: the run took an operator review.
			ContinuedFromReview: r.ContinuedFromReview,
			ReviewComments:      r.ReviewComments,
			Resources:           r.Resources, // system visibility
			// Cost and outcome visibility.
			CacheReadTokens:  r.CacheReadTokens,
			CacheWriteTokens: r.CacheWriteTokens,
			Attempt:          r.Attempt,
			PRURL:            r.PRURL,
			PROutcome:        outcomes[r.PRURL],
			FaultClass:       string(r.FaultClass), // #390
			FaultCause:       r.FaultCause,
		})
	}
	return history
}
