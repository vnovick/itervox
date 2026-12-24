package main

import (
	"cmp"
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/schedule"
	"github.com/vnovick/itervox/internal/tracker"
)

type compiledAutomation struct {
	cfg            config.AutomationConfig
	expr           schedule.Expression
	location       *time.Location
	identifierRe   *regexp.Regexp
	inputContextRe *regexp.Regexp
}

type observedAutomationIssue struct {
	State     string
	InBacklog bool
}

type observedAutomationComment struct {
	LatestCommentID  string
	CommentCreatedAt string
}

type automationPollState struct {
	issues          map[string]observedAutomationIssue
	trackerComments map[string]map[string]observedAutomationComment
	// states and polledAt describe the last successful poll (#155): the
	// state set it fetched and when. An issue it did not list that now sits
	// in one of those states moved there from a state the poll does not
	// fetch (see enteredFromUnpolledState). Zero polledAt: no poll yet.
	states   []string
	polledAt time.Time
	// scope is the tracker's project filter during that poll
	// (automationPollScope). An issue the previous poll did not list may
	// only have been outside the filter then, so a scope change disables
	// enteredFromUnpolledState for the next poll.
	scope string
}

type compiledAutomationSet struct {
	cron             []compiledAutomation
	polledEvents     []compiledAutomation
	inputRequired    []orchestrator.InputRequiredAutomation
	runFailed        []orchestrator.RunFailedAutomation
	prOpened         []orchestrator.PROpenedAutomation
	prMerged         []orchestrator.PRMergedAutomation
	prEvents         []orchestrator.PREventAutomation
	trackerComments  []orchestrator.TrackerCommentAutomation
	rateLimited      []orchestrator.RateLimitedAutomation
	blockersResolved []orchestrator.BlockersResolvedAutomation
}

func startAutomations(ctx context.Context, cfg *config.Config, tr tracker.Tracker, orch *orchestrator.Orchestrator) {
	// Register the startup compiled sets so the event loop can dispatch
	// input-required and run-failed automations from tick 0, even before the
	// goroutine's first re-compile.
	startupCompiled := compileAutomations(cfg)
	orch.SetInputRequiredAutomations(startupCompiled.inputRequired)
	orch.SetRunFailedAutomations(startupCompiled.runFailed)
	orch.SetPROpenedAutomations(startupCompiled.prOpened)
	orch.SetPRMergedAutomations(startupCompiled.prMerged)
	orch.SetPREventAutomations(startupCompiled.prEvents) // #173
	orch.SetTrackerCommentAutomations(startupCompiled.trackerComments)
	orch.SetRateLimitedAutomations(startupCompiled.rateLimited)
	orch.SetBlockersResolvedAutomations(startupCompiled.blockersResolved)

	// Summarise what survived compilation so users can see at a glance that
	// their configured automations registered (or that some were dropped
	// for unknown/disabled profiles, bad regex, etc. — those emit their own
	// slog.Warn lines above).
	logAutomationCompileSummary(len(cfg.Automations), startupCompiled)

	// Always run the goroutine: hot-add (empty → non-empty via SetAutomations
	// from the API) must take effect without a daemon restart. The loop
	// re-reads cfg.Automations from the orchestrator each tick, so it picks up
	// changes from orch.SetAutomationsCfg without any channel plumbing.
	go func() {
		defer failFastOnPanic("automation-scheduler")
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		// #155: the event poll lists issues from the tracker, so it runs on
		// its own cadence (polling.automation_interval_ms, stretched while
		// the request budget is low), not on the 15s cron tick.
		cadence := newAutomationPollCadence(cfg.Polling.AutomationIntervalMs)
		var polledEvents []compiledAutomation

		lastFired := make(map[string]string)
		pollState := automationPollState{
			issues:          make(map[string]observedAutomationIssue),
			trackerComments: make(map[string]map[string]observedAutomationComment),
		}
		// Start initialized: Orchestrator.Run already replays persisted
		// input-required entries against the startup rules registered above,
		// so this loop only replays rules hot-added later. Uninitialized, its
		// first pass re-fired every entry it saw whenever it landed after the
		// loop's first snapshot — a second responder run for the same blocked
		// question once the first had released its claim.
		inputRequiredState := inputRequiredReplayState{
			initialized: true,
			issues:      make(map[string]inputRequiredReplayIssueState),
		}
		runOnce := func(now time.Time) {
			// Build a per-tick cfg view with runtime-mutable fields read
			// through orchestrator getters. compileAutomations reads profiles
			// for both the automation profile and rate_limited switch_to_profile,
			// so reading cfg.Agent.Profiles directly here would race profile
			// edits from HTTP handlers.
			tickCfg := automationCompileConfigView(cfg, orch)
			compiled := compileAutomations(&tickCfg)

			// Re-register helper-agent rules every tick. Setters are cheap
			// (slice copy + mutex) and idempotent when rules are unchanged.
			orch.SetInputRequiredAutomations(compiled.inputRequired)
			orch.SetRunFailedAutomations(compiled.runFailed)
			orch.SetPROpenedAutomations(compiled.prOpened)
			orch.SetPRMergedAutomations(compiled.prMerged)
			orch.SetPREventAutomations(compiled.prEvents)
			orch.SetTrackerCommentAutomations(compiled.trackerComments)
			orch.SetRateLimitedAutomations(compiled.rateLimited)
			orch.SetBlockersResolvedAutomations(compiled.blockersResolved)
			polledEvents = compiled.polledEvents
			inputRequiredState = replayInputRequiredAutomations(ctx, tr, orch, compiled.inputRequired, inputRequiredState, now)

			// Drop lastFired entries for automations no longer present so a
			// same-ID rule re-added under new semantics isn't blocked by stale
			// minute markers.
			if len(lastFired) > 0 {
				present := make(map[string]struct{}, len(compiled.cron))
				for _, entry := range compiled.cron {
					present[entry.cfg.ID] = struct{}{}
				}
				for id := range lastFired {
					if _, ok := present[id]; !ok {
						delete(lastFired, id)
					}
				}
			}

			// Snapshot cfgMu-guarded tracker states once per tick so downstream
			// helpers read a consistent view without racing concurrent HTTP
			// updates via orch.SetTrackerStatesCfg.
			activeStates, _, _ := orch.TrackerStatesCfg()
			for _, entry := range compiled.cron {
				if !entry.cfg.Enabled {
					continue
				}
				localNow := now.In(entry.location)
				minuteKey := localNow.Format("2006-01-02T15:04")
				if lastFired[entry.cfg.ID] == minuteKey {
					continue
				}
				if !entry.expr.Matches(localNow) {
					continue
				}
				lastFired[entry.cfg.ID] = minuteKey
				execCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				runCronAutomation(execCtx, cfg, tr, orch, entry, activeStates, now)
				cancel()
			}
		}
		// runPoll runs the event poll over the rules the last tick compiled
		// and returns the wait before the next one. With no event-polled
		// rule nothing is fetched; the next check is one interval away, so a
		// hot-added rule starts polling within it.
		runPoll := func(now time.Time) time.Duration {
			if len(polledEvents) > 0 {
				activeStates, _, _ := orch.TrackerStatesCfg()
				execCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				pollState = pollAutomationEvents(execCtx, cfg, tr, orch, polledEvents, pollState, activeStates, now)
				cancel()
			}
			return cadence.nextDelay(tr)
		}

		start := time.Now()
		runOnce(start)
		pollTimer := time.NewTimer(runPoll(start))
		defer pollTimer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				runOnce(now)
			case now := <-pollTimer.C:
				pollTimer.Reset(runPoll(now))
			}
		}
	}()
}

func automationCompileConfigView(cfg *config.Config, orch *orchestrator.Orchestrator) config.Config {
	tickCfg := *cfg
	tickCfg.Automations = orch.AutomationsCfg()
	tickCfg.Agent.Profiles = orch.ProfilesCfg()
	return tickCfg
}

func automationProducersPaused(snap orchestrator.State) bool {
	return snap.AutomationQueueBackpressure.PausedProducers
}

// automationProducersPausedLive reads the live paused-producers flag without
// deep-copying the entire snapshot. Use this in pre-fetch gates where the
// only field consumed is PausedProducers; reach for the full snapshot only
// when other fields are also needed downstream. v0.2.0 audit P2-1.
func automationProducersPausedLive(orch *orchestrator.Orchestrator) bool {
	if orch == nil {
		return false
	}
	return orch.IsAutomationProducersPaused()
}

func compileAutomations(cfg *config.Config) compiledAutomationSet {
	var compiled compiledAutomationSet
	if len(cfg.Automations) == 0 {
		return compiled
	}
	compiled.cron = make([]compiledAutomation, 0, len(cfg.Automations))
	compiled.polledEvents = make([]compiledAutomation, 0, len(cfg.Automations))
	compiled.inputRequired = make([]orchestrator.InputRequiredAutomation, 0, len(cfg.Automations))
	compiled.runFailed = make([]orchestrator.RunFailedAutomation, 0, len(cfg.Automations))
	compiled.prOpened = make([]orchestrator.PROpenedAutomation, 0, len(cfg.Automations))
	compiled.rateLimited = make([]orchestrator.RateLimitedAutomation, 0, len(cfg.Automations))
	compiled.blockersResolved = make([]orchestrator.BlockersResolvedAutomation, 0, len(cfg.Automations))
	for _, entry := range cfg.Automations {
		if !entry.Enabled {
			continue
		}
		profile, ok := cfg.Agent.Profiles[entry.Profile]
		if !ok {
			slog.Warn("automation: skipping rule with unknown profile", "automation", entry.ID, "profile", entry.Profile)
			continue
		}
		if !config.ProfileEnabled(profile) {
			slog.Warn("automation: skipping rule with disabled profile", "automation", entry.ID, "profile", entry.Profile)
			continue
		}
		var identifierRe *regexp.Regexp
		if entry.Filter.IdentifierRegex != "" {
			re, err := regexp.Compile(entry.Filter.IdentifierRegex)
			if err != nil {
				slog.Warn("automation: invalid identifier regex", "automation", entry.ID, "regex", entry.Filter.IdentifierRegex, "error", err)
				continue
			}
			identifierRe = re
		}
		switch entry.Trigger.Type {
		case config.AutomationTriggerCron:
			expr, err := schedule.Parse(entry.Trigger.Cron)
			if err != nil {
				slog.Warn("automation: invalid cron expression", "automation", entry.ID, "cron", entry.Trigger.Cron, "error", err)
				continue
			}
			location := time.Local
			if entry.Trigger.Timezone != "" {
				loc, err := time.LoadLocation(entry.Trigger.Timezone)
				if err != nil {
					slog.Warn("automation: invalid timezone", "automation", entry.ID, "timezone", entry.Trigger.Timezone, "error", err)
					continue
				}
				location = loc
			}
			compiled.cron = append(compiled.cron, compiledAutomation{
				cfg:          entry,
				expr:         expr,
				location:     location,
				identifierRe: identifierRe,
			})
		case config.AutomationTriggerInputRequired:
			var inputContextRe *regexp.Regexp
			if entry.Filter.InputContextRegex != "" {
				re, err := regexp.Compile(entry.Filter.InputContextRegex)
				if err != nil {
					slog.Warn("automation: invalid input context regex", "automation", entry.ID, "regex", entry.Filter.InputContextRegex, "error", err)
					continue
				}
				inputContextRe = re
			}
			compiled.inputRequired = append(compiled.inputRequired, orchestrator.InputRequiredAutomation{
				ID:                entry.ID,
				ProfileName:       entry.Profile,
				Instructions:      entry.Instructions,
				MatchMode:         entry.Filter.MatchMode,
				States:            entry.Filter.States,
				LabelsAny:         entry.Filter.LabelsAny,
				Groups:            entry.Filter.Groups,
				IdentifierRegex:   identifierRe,
				InputContextRegex: inputContextRe,
				AutoResume:        entry.Policy.AutoResume,
				MaxAge:            time.Duration(entry.Filter.MaxAgeMinutes) * time.Minute,
			})
		case config.AutomationTriggerTrackerComment,
			config.AutomationTriggerIssueEnteredState,
			config.AutomationTriggerIssueMovedBacklog:
			compiled.polledEvents = append(compiled.polledEvents, compiledAutomation{
				cfg:            entry,
				identifierRe:   identifierRe,
				inputContextRe: inputContextReFor(entry),
			})
			// P0-B — additionally register tracker_comment_added rules in the
			// body-filter registry so the poll-comment dispatch helper can
			// pre-filter on body_contains / body_regex before any agent runs.
			if entry.Trigger.Type == config.AutomationTriggerTrackerComment {
				var bodyRe *regexp.Regexp
				if entry.Filter.BodyRegex != "" {
					re, err := regexp.Compile(entry.Filter.BodyRegex)
					if err != nil {
						slog.Warn("automation: invalid body_regex", "automation", entry.ID, "regex", entry.Filter.BodyRegex, "error", err)
					} else {
						bodyRe = re
					}
				}
				compiled.trackerComments = append(compiled.trackerComments, orchestrator.TrackerCommentAutomation{
					ID:              entry.ID,
					ProfileName:     entry.Profile,
					Instructions:    entry.Instructions,
					MatchMode:       entry.Filter.MatchMode,
					States:          entry.Filter.States,
					LabelsAny:       entry.Filter.LabelsAny,
					Groups:          entry.Filter.Groups,
					IdentifierRegex: identifierRe,
					BodyContainsAny: entry.Filter.BodyContains,
					BodyRegex:       bodyRe,
				})
			}
		case config.AutomationTriggerRunFailed:
			compiled.runFailed = append(compiled.runFailed, orchestrator.RunFailedAutomation{
				ID:              entry.ID,
				ProfileName:     entry.Profile,
				Instructions:    entry.Instructions,
				MatchMode:       entry.Filter.MatchMode,
				States:          entry.Filter.States,
				LabelsAny:       entry.Filter.LabelsAny,
				Groups:          entry.Filter.Groups,
				IdentifierRegex: identifierRe,
			})
		case config.AutomationTriggerPROpened:
			compiled.prOpened = append(compiled.prOpened, orchestrator.PROpenedAutomation{
				ID:              entry.ID,
				ProfileName:     entry.Profile,
				Instructions:    entry.Instructions,
				MatchMode:       entry.Filter.MatchMode,
				States:          entry.Filter.States,
				LabelsAny:       entry.Filter.LabelsAny,
				Groups:          entry.Filter.Groups,
				IdentifierRegex: identifierRe,
			})
		case config.AutomationTriggerPRMerged:
			// P1 — pr_merged sibling of pr_opened. Wired here so
			// SetPRMergedAutomations receives the compiled rules below.
			compiled.prMerged = append(compiled.prMerged, orchestrator.PRMergedAutomation{
				ID:              entry.ID,
				ProfileName:     entry.Profile,
				Instructions:    entry.Instructions,
				MatchMode:       entry.Filter.MatchMode,
				States:          entry.Filter.States,
				LabelsAny:       entry.Filter.LabelsAny,
				Groups:          entry.Filter.Groups,
				IdentifierRegex: identifierRe,
			})
		case config.AutomationTriggerPRCheckCompleted, config.AutomationTriggerPRSynchronized,
			config.AutomationTriggerPRReviewSubmitted, config.AutomationTriggerPRMergeableChanged:
			// #173 — fed by the PR-event watcher (startPREvents).
			compiled.prEvents = append(compiled.prEvents, orchestrator.PREventAutomation{
				ID:               entry.ID,
				TriggerType:      entry.Trigger.Type,
				ProfileName:      entry.Profile,
				Instructions:     entry.Instructions,
				MatchMode:        entry.Filter.MatchMode,
				States:           entry.Filter.States,
				LabelsAny:        entry.Filter.LabelsAny,
				Groups:           entry.Filter.Groups,
				IdentifierRegex:  identifierRe,
				CheckNames:       entry.Filter.CheckNames,
				Conclusions:      entry.Filter.Conclusions,
				ReviewStates:     entry.Filter.ReviewStates,
				ReviewAuthors:    entry.Filter.ReviewAuthors,
				MergeableStates:  entry.Filter.MergeableStates,
				RunOnBaseFailure: entry.Filter.RunOnBaseFailure,
			})
		case config.AutomationTriggerRateLimited:
			switchProfile, ok := cfg.Agent.Profiles[entry.Policy.SwitchToProfile]
			if !ok {
				slog.Warn("automation: skipping rate_limited rule with unknown switch_to_profile",
					"automation", entry.ID, "switch_to_profile", entry.Policy.SwitchToProfile)
				continue
			}
			if !config.ProfileEnabled(switchProfile) {
				slog.Warn("automation: skipping rate_limited rule with disabled switch_to_profile",
					"automation", entry.ID, "switch_to_profile", entry.Policy.SwitchToProfile)
				continue
			}
			cooldown := time.Duration(entry.Policy.CooldownMinutes) * time.Minute
			if cooldown == 0 {
				cooldown = 30 * time.Minute // sane default per plan
			}
			compiled.rateLimited = append(compiled.rateLimited, orchestrator.RateLimitedAutomation{
				ID:              entry.ID,
				ProfileName:     entry.Profile,
				Instructions:    entry.Instructions,
				MatchMode:       entry.Filter.MatchMode,
				States:          entry.Filter.States,
				LabelsAny:       entry.Filter.LabelsAny,
				Groups:          entry.Filter.Groups,
				IdentifierRegex: identifierRe,
				AutoResume:      entry.Policy.AutoResume,
				SwitchToProfile: entry.Policy.SwitchToProfile,
				SwitchToBackend: entry.Policy.SwitchToBackend,
				Cooldown:        cooldown,
			})
		case config.AutomationTriggerBlockersResolved:
			compiled.blockersResolved = append(compiled.blockersResolved, orchestrator.BlockersResolvedAutomation{
				ID:              entry.ID,
				ProfileName:     entry.Profile,
				Instructions:    entry.Instructions,
				MatchMode:       entry.Filter.MatchMode,
				States:          entry.Filter.States,
				LabelsAny:       entry.Filter.LabelsAny,
				Groups:          entry.Filter.Groups,
				IdentifierRegex: identifierRe,
				MoveToState:     entry.Policy.MoveToState,
			})
		default:
			slog.Warn("automation: unsupported trigger type", "automation", entry.ID, "type", entry.Trigger.Type)
		}
	}
	return compiled
}

func runCronAutomation(
	ctx context.Context,
	cfg *config.Config,
	tr tracker.Tracker,
	orch *orchestrator.Orchestrator,
	entry compiledAutomation,
	activeStates []string,
	now time.Time,
) {
	// v0.2.0 audit P2-1 — gate on the live paused-producers bool before
	// paying for Snapshot()'s deep copy; only fetch the full snapshot if we
	// actually proceed.
	if automationProducersPausedLive(orch) {
		slog.Warn("automation: producers paused by automation queue backpressure", "automation", entry.cfg.ID)
		return
	}
	snap := orch.Snapshot()
	states := cronAutomationFetchStates(cfg, entry, activeStates)
	issues, err := tr.FetchIssuesByStates(ctx, states)
	if err != nil {
		slog.Warn("automation: fetch issues failed", "automation", entry.cfg.ID, "error", err)
		return
	}

	matches := make([]domain.Issue, 0, len(issues))
	for _, issue := range issues {
		if shouldSkipAutomatedIssue(snap, cfg, issue) {
			continue
		}
		if !automationEntryMatches(issue, entry, "") {
			continue
		}
		matches = append(matches, issue)
	}
	slices.SortFunc(matches, func(a, b domain.Issue) int {
		return cmp.Compare(a.Identifier, b.Identifier)
	})
	if len(matches) == 0 {
		return
	}

	dispatch := orchestrator.AutomationDispatch{
		AutomationID: entry.cfg.ID,
		ProfileName:  entry.cfg.Profile,
		Instructions: entry.cfg.Instructions,
		AutoResume:   entry.cfg.Policy.AutoResume,
		Trigger: orchestrator.AutomationTriggerContext{
			Type:         config.AutomationTriggerCron,
			FiredAt:      now,
			AutomationID: entry.cfg.ID,
			Cron:         entry.cfg.Trigger.Cron,
			Timezone:     entry.cfg.Trigger.Timezone,
		},
	}

	// #176: with filter.limit set, the event loop picks which `limit`
	// matches this tick serves, rotating from the rule's persisted cursor and
	// skipping issues already running or queued for this rule. Truncating
	// here picked the same first N every tick and starved the rest.
	if limit := entry.cfg.Filter.Limit; limit > 0 {
		orch.DispatchCronAutomationBatch(ctx, orchestrator.CronAutomationBatch{
			Dispatch:   dispatch,
			Candidates: matches,
			Limit:      limit,
		})
		return
	}

	count := 0
	for _, issue := range matches {
		d := dispatch
		d.Trigger.CurrentState = issue.State
		if orch.DispatchAutomation(ctx, issue, d) {
			count++
		}
	}
	if count > 0 {
		slog.Info("automation: accepted automation dispatch events", "automation", entry.cfg.ID, "count", count, "profile", entry.cfg.Profile)
	}
}

// automationEntryMatches applies the shared orchestrator.MatchesAutomationFilter
// (CORE-111) to a compiled automation entry.
func automationEntryMatches(issue domain.Issue, entry compiledAutomation, inputContext string) bool {
	f := entry.cfg.Filter
	return orchestrator.MatchesAutomationFilter(issue, f.MatchMode, f.States, f.LabelsAny, f.Groups,
		entry.identifierRe, entry.inputContextRe, inputContext)
}

// shouldSkipAutomatedIssue is the watcher-side pre-filter that mirrors the
// event-loop's TOCTOU re-check. Both call orchestrator.IneligibleReasonForAutomation
// so they cannot drift — adding a new dispatch guard here is a one-place edit
// in dispatch.go (T-35 unification).
func shouldSkipAutomatedIssue(state orchestrator.State, cfg *config.Config, issue domain.Issue) bool {
	reason := orchestrator.IneligibleReasonForAutomation(issue, state, cfg)
	return reason != "" && !orchestrator.IsQueueableAutomationReason(reason)
}

func inputContextReFor(entry config.AutomationConfig) *regexp.Regexp {
	if entry.Filter.InputContextRegex == "" {
		return nil
	}
	re, err := regexp.Compile(entry.Filter.InputContextRegex)
	if err != nil {
		slog.Warn("automation: invalid input context regex", "automation", entry.ID, "regex", entry.Filter.InputContextRegex, "error", err)
		return nil
	}
	return re
}

// cronAutomationFetchStates computes the tracker states to fetch for a cron
// automation. activeStates must be a snapshot obtained via
// orch.TrackerStatesCfg() — reading cfg.Tracker.ActiveStates directly races
// with HTTP-handler updates.
func cronAutomationFetchStates(cfg *config.Config, entry compiledAutomation, activeStates []string) []string {
	if entry.cfg.Filter.MatchMode != config.AutomationFilterMatchAny && len(entry.cfg.Filter.States) > 0 {
		return append([]string{}, entry.cfg.Filter.States...)
	}
	return deduplicateStates(cfg.Tracker.BacklogStates, activeStates, entry.cfg.Filter.States, "")
}

func pollAutomationEvents(
	ctx context.Context,
	cfg *config.Config,
	tr tracker.Tracker,
	orch *orchestrator.Orchestrator,
	entries []compiledAutomation,
	prev automationPollState,
	activeStates []string,
	now time.Time,
) automationPollState {
	// v0.2.0 audit P2-1 — gate on the live paused-producers bool before
	// paying for Snapshot()'s deep copy.
	if automationProducersPausedLive(orch) {
		slog.Warn("automation: poll-event producers paused by automation queue backpressure")
		return prev
	}
	snap := orch.Snapshot()
	states := automationPollStates(cfg, entries, activeStates)
	if len(states) == 0 {
		return prev
	}
	issues, err := tr.FetchIssuesByStates(ctx, states)
	if err != nil {
		slog.Warn("automation: poll-event fetch failed", "error", err)
		return prev
	}
	slices.SortFunc(issues, func(a, b domain.Issue) int {
		return cmp.Compare(a.Identifier, b.Identifier)
	})
	// A project-filter change (dashboard or TUI, applied without a reload)
	// makes issues visible that never moved: rebaseline instead of reading
	// their first sighting as a move from an unpolled state. The scope is
	// read after the fetch, so a change during it also rebaselines.
	scope := automationPollScope(tr)
	if scope != prev.scope {
		prev.polledAt = time.Time{}
	}

	next := automationPollState{
		issues:          make(map[string]observedAutomationIssue, len(issues)),
		trackerComments: make(map[string]map[string]observedAutomationComment, len(prev.trackerComments)),
		states:          states,
		polledAt:        now,
		scope:           scope,
	}

	detailCache := make(map[string]*domain.Issue)
	getDetail := func(issue domain.Issue) *domain.Issue {
		if detailed, ok := detailCache[issue.ID]; ok {
			return detailed
		}
		detailed, err := tr.FetchIssueDetail(ctx, issue.ID)
		if err != nil {
			slog.Warn("automation: fetch issue detail failed", "automation_issue", issue.Identifier, "error", err)
			detailCache[issue.ID] = nil
			return nil
		}
		detailCache[issue.ID] = detailed
		return detailed
	}

	for _, issue := range issues {
		next.issues[issue.ID] = observedAutomationIssue{
			State: issue.State,
			InBacklog: slices.ContainsFunc(cfg.Tracker.BacklogStates, func(s string) bool {
				return strings.EqualFold(s, issue.State)
			}),
		}
	}
	for _, entry := range entries {
		matches := make([]struct {
			issue   domain.Issue
			trigger orchestrator.AutomationTriggerContext
		}, 0)
		var prevComments map[string]observedAutomationComment
		var nextComments map[string]observedAutomationComment
		if entry.cfg.Trigger.Type == config.AutomationTriggerTrackerComment {
			prevComments = prev.trackerComments[entry.cfg.ID]
			nextComments = make(map[string]observedAutomationComment)
			next.trackerComments[entry.cfg.ID] = nextComments
		}
		for _, issue := range issues {
			if shouldSkipAutomatedIssue(snap, cfg, issue) {
				continue
			}
			prevIssue, seenBefore := prev.issues[issue.ID]
			if !seenBefore {
				// A state-change trigger also fires for an issue that
				// arrived from a state the poll does not fetch (#155); its
				// previous state is then unknown and left empty. A comment
				// trigger needs a comment baseline from an earlier poll.
				if entry.cfg.Trigger.Type == config.AutomationTriggerTrackerComment || !enteredFromUnpolledState(prev, issue) {
					continue
				}
			}
			switch entry.cfg.Trigger.Type {
			case config.AutomationTriggerIssueEnteredState:
				if strings.EqualFold(prevIssue.State, issue.State) || !strings.EqualFold(issue.State, entry.cfg.Trigger.State) {
					continue
				}
				if !automationEntryMatches(issue, entry, "") {
					continue
				}
				matches = append(matches, struct {
					issue   domain.Issue
					trigger orchestrator.AutomationTriggerContext
				}{
					issue: issue,
					trigger: orchestrator.AutomationTriggerContext{
						Type:          config.AutomationTriggerIssueEnteredState,
						FiredAt:       now,
						AutomationID:  entry.cfg.ID,
						TriggerState:  entry.cfg.Trigger.State,
						PreviousState: prevIssue.State,
						CurrentState:  issue.State,
					},
				})
			case config.AutomationTriggerIssueMovedBacklog:
				inBacklogNow := slices.ContainsFunc(cfg.Tracker.BacklogStates, func(s string) bool {
					return strings.EqualFold(s, issue.State)
				})
				if prevIssue.InBacklog || !inBacklogNow {
					continue
				}
				if !automationEntryMatches(issue, entry, "") {
					continue
				}
				matches = append(matches, struct {
					issue   domain.Issue
					trigger orchestrator.AutomationTriggerContext
				}{
					issue: issue,
					trigger: orchestrator.AutomationTriggerContext{
						Type:          config.AutomationTriggerIssueMovedBacklog,
						FiredAt:       now,
						AutomationID:  entry.cfg.ID,
						PreviousState: prevIssue.State,
						CurrentState:  issue.State,
					},
				})
			case config.AutomationTriggerTrackerComment:
				if !automationEntryMatches(issue, entry, "") {
					continue
				}
				detailed := getDetail(issue)
				if detailed == nil {
					continue
				}
				commentSnapshot := observedAutomationComment{}
				comment, ok := latestAutomationComment(detailed.Comments)
				if ok {
					commentSnapshot = observedAutomationCommentFromComment(comment)
				}
				nextComments[issue.ID] = commentSnapshot
				prevComment, seenBefore := prevComments[issue.ID]
				if !seenBefore {
					continue
				}
				if !hasNewAutomationComment(prevComment, commentSnapshot) {
					continue
				}
				if !ok {
					continue
				}
				if isAutomationManagedComment(comment) {
					continue
				}
				// P0-B — consult the body-filter registry (BodyContains /
				// BodyRegex) before dispatching. A configured filter that does
				// not match this comment body short-circuits the dispatch so
				// the merge-bot only wakes on its trigger phrase.
				if len(entry.cfg.Filter.BodyContains) > 0 || entry.cfg.Filter.BodyRegex != "" {
					ok := false
					for _, matched := range orch.FilterTrackerCommentAutomationsByBody(comment.Body) {
						if matched.ID == entry.cfg.ID {
							ok = true
							break
						}
					}
					if !ok {
						continue
					}
				}
				trigger := orchestrator.AutomationTriggerContext{
					Type:              config.AutomationTriggerTrackerComment,
					FiredAt:           now,
					AutomationID:      entry.cfg.ID,
					CurrentState:      issue.State,
					CommentID:         comment.ID,
					CommentBody:       comment.Body,
					CommentAuthorID:   comment.AuthorID,
					CommentAuthorName: comment.AuthorName,
				}
				if comment.CreatedAt != nil {
					trigger.CommentCreatedAt = comment.CreatedAt.Format(time.RFC3339)
				}
				matches = append(matches, struct {
					issue   domain.Issue
					trigger orchestrator.AutomationTriggerContext
				}{issue: issue, trigger: trigger})
			}
		}
		limit := entry.cfg.Filter.Limit
		if limit > 0 && len(matches) > limit {
			matches = matches[:limit]
		}
		dispatched := 0
		for _, match := range matches {
			if orch.DispatchAutomation(ctx, match.issue, orchestrator.AutomationDispatch{
				AutomationID: entry.cfg.ID,
				ProfileName:  entry.cfg.Profile,
				Instructions: entry.cfg.Instructions,
				AutoResume:   entry.cfg.Policy.AutoResume,
				Trigger:      match.trigger,
			}) {
				dispatched++
			}
		}
		// Parity with runCronAutomation: log accepted event handoffs distinctly
		// from actual worker starts or durable queue rows owned by orchestrator state.
		if dispatched > 0 {
			slog.Info("automation: accepted polled-event dispatch events", "automation", entry.cfg.ID, "count", dispatched, "profile", entry.cfg.Profile)
		}
		if dropped := len(matches) - dispatched; dropped > 0 {
			slog.Debug("automation: polled-event dispatches not accepted before context done", "automation", entry.cfg.ID, "dropped", dropped)
		}
	}

	return next
}

// automationPollStates computes the tracker states the event poll fetches
// (#155): only what the event-polled rules can fire on. activeStates must be
// a snapshot obtained via orch.TrackerStatesCfg() — reading
// cfg.Tracker.ActiveStates directly races with HTTP-handler updates.
//
//   - every rule's filter.states (a rule that names a state gets it, terminal
//     or not);
//   - issue_entered_state: its trigger.state, plus active_states, so the
//     common active → trigger move reports its previous state;
//   - issue_moved_to_backlog: backlog_states (where it fires) plus
//     active_states (the usual previous state);
//   - tracker_comment_added: active_states, unless filter.states bound the
//     match (match_mode all with states set): then only those states.
//
// terminal_states, completion_state and backlog_states are never added on
// their own. A move into a polled state from one the poll does not fetch is
// still seen (enteredFromUnpolledState). blockers_resolved is fired by the
// dependency audit and cron rules fetch at their own time, so neither is
// polled here; the other triggers are event-loop driven.
func automationPollStates(cfg *config.Config, entries []compiledAutomation, activeStates []string) []string {
	var named []string
	needActive, needBacklog := false, false
	for _, entry := range entries {
		f := entry.cfg.Filter
		named = append(named, f.States...)
		switch entry.cfg.Trigger.Type {
		case config.AutomationTriggerIssueEnteredState:
			named = append(named, entry.cfg.Trigger.State)
			needActive = true
		case config.AutomationTriggerIssueMovedBacklog:
			needActive, needBacklog = true, true
		case config.AutomationTriggerTrackerComment:
			if len(f.States) == 0 || f.MatchMode == config.AutomationFilterMatchAny {
				needActive = true
			}
		}
	}
	var states []string
	if needBacklog {
		states = append(states, cfg.Tracker.BacklogStates...)
	}
	if needActive {
		states = append(states, activeStates...)
	}
	states = append(states, named...)
	seen := make(map[string]struct{}, len(states))
	out := make([]string, 0, len(states))
	for _, state := range states {
		if state == "" {
			continue
		}
		if _, ok := seen[strings.ToLower(state)]; ok {
			continue
		}
		seen[strings.ToLower(state)] = struct{}{}
		out = append(out, state)
	}
	return out
}

// automationPollScope identifies the tracker's read scope (the runtime
// project filter, or the assignee scope, #182), the other input besides the
// state set that decides which issues the poll can see. Trackers without one have a single, fixed scope.
func automationPollScope(tr tracker.Tracker) string {
	// #182: an adapter with a combined scope describes all of it (project
	// filter, assignee, team, labels), so changing any part rebaselines.
	if sm, ok := tr.(tracker.ScopeManager); ok {
		return "scope:" + sm.ScopeKey()
	}
	// #198: a tracker filter (GitHub) — its key covers the whole filter,
	// so a filter change rebaselines instead of firing triggers.
	if fm, ok := tr.(tracker.FilterManager); ok {
		return "scope:" + fm.ScopeKey()
	}
	pm, ok := tr.(tracker.ProjectManager)
	if !ok {
		return ""
	}
	filter := pm.GetProjectFilter()
	if filter == nil {
		return "default"
	}
	sorted := slices.Clone(filter)
	slices.Sort(sorted)
	return "filter:" + strings.Join(sorted, "\x00")
}

// automationCreationMargin is how long before the previous poll an issue
// must have been created for enteredFromUnpolledState to count it as moved:
// it absorbs clock skew with the tracker and a listing that lags a create.
const automationCreationMargin = time.Minute

// enteredFromUnpolledState reports whether issue, absent from the previous
// poll, moved into its current state since then from a state the poll does
// not fetch (#155): the previous poll fetched the issue's current state, so
// the issue was elsewhere then, and it already existed (created before that
// poll), so it was not created in this state. Without a previous poll, a
// creation time, or with the state newly added to the poll (a hot-added
// rule), it reports false: a first sighting never fires.
func enteredFromUnpolledState(prev automationPollState, issue domain.Issue) bool {
	if prev.polledAt.IsZero() || issue.CreatedAt == nil {
		return false
	}
	if !slices.ContainsFunc(prev.states, func(s string) bool { return strings.EqualFold(s, issue.State) }) {
		return false
	}
	return issue.CreatedAt.Before(prev.polledAt.Add(-automationCreationMargin))
}

func latestAutomationComment(comments []domain.Comment) (domain.Comment, bool) {
	if len(comments) == 0 {
		return domain.Comment{}, false
	}
	return comments[len(comments)-1], true
}

func observedAutomationCommentFromComment(comment domain.Comment) observedAutomationComment {
	snapshot := observedAutomationComment{LatestCommentID: comment.ID}
	if comment.CreatedAt != nil {
		snapshot.CommentCreatedAt = comment.CreatedAt.Format(time.RFC3339)
	}
	return snapshot
}

func hasNewAutomationComment(prev, current observedAutomationComment) bool {
	if current.LatestCommentID == "" && current.CommentCreatedAt == "" {
		return false
	}
	if prev.LatestCommentID == "" && prev.CommentCreatedAt == "" {
		return true
	}
	if current.LatestCommentID != "" {
		return !strings.EqualFold(prev.LatestCommentID, current.LatestCommentID)
	}
	return current.CommentCreatedAt != prev.CommentCreatedAt
}

func isAutomationManagedComment(comment domain.Comment) bool {
	return tracker.IsManagedComment(comment) ||
		strings.HasPrefix(comment.Body, "🤖 **Agent needs your input**") ||
		strings.EqualFold(strings.TrimSpace(comment.AuthorName), "Itervox")
}

// logAutomationCompileSummary emits a single INFO line with the outcome of
// compileAutomations so users can verify that their configured automations
// actually registered. Per-rule skip reasons (unknown profile, disabled
// profile, invalid cron, invalid regex) are already emitted as WARN by
// compileAutomations itself; this summary makes the net registered/dropped
// counts visible without grepping.
func logAutomationCompileSummary(total int, compiled compiledAutomationSet) {
	if total == 0 {
		slog.Info("automations: no automations configured in WORKFLOW.md")
		return
	}
	registered := len(compiled.cron) + len(compiled.polledEvents) + len(compiled.inputRequired) + len(compiled.runFailed) + len(compiled.prOpened) + len(compiled.prEvents) + len(compiled.rateLimited) + len(compiled.blockersResolved)
	slog.Info("automations: compiled",
		"total_configured", total,
		"registered", registered,
		"dropped", total-registered,
		"cron", len(compiled.cron),
		"input_required", len(compiled.inputRequired),
		"polled_events", len(compiled.polledEvents),
		"run_failed", len(compiled.runFailed),
		"pr_opened", len(compiled.prOpened),
		"pr_events", len(compiled.prEvents),
		"rate_limited", len(compiled.rateLimited),
		"blockers_resolved", len(compiled.blockersResolved),
	)
}
