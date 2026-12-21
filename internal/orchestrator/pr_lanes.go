package orchestrator

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// PR lanes (#389): a group of automations that share a pull request
// (config pr_lanes). A lane automation's dispatch does not start a run of
// its own. claimPREventDedup still decides whether a PR event fires at
// all; then notePRLaneEvent records the dispatch as a pending event of its
// lane on that pull request (State.PRLanes, event-loop state). pumpPRLane
// starts the lane's run — ONE automation dispatch through admitAutomation,
// so every gate still applies — when the lane has no run in flight on the
// PR (none live, none waiting in the automation queue) and either the
// coalesce window has passed since its first pending event or the events
// arrived during the lane's previous run. That run carries every pending
// event (trigger.events), the lane's round, its rounds per kind and its
// earlier runs on the head.
//
// A lane's run is a round when its worker measured a different head on the
// PR's branch at its exit than before its first turn (run_pr_heads.go),
// whatever the exit's outcome; it is counted once for each kind among its
// events. A capped kind's events start nothing: each raises one
// needs-person item per (issue, PR, kind, head). Every head an itervox
// run's exit reports (the branch head and the commits the run made) is
// itervox's own and is remembered; a head the lane never saw that arrives
// while no run of the issue is live is a person's push: it resets the
// rounds. The run is linked to its lane through AutomationDispatch.PRLane,
// RunEntry.PRLane and its RunRecord, never a side map.

// prLaneMaxPending bounds a lane's pending events; past it the oldest are
// dropped and counted (PRLane.PendingDropped).
const prLaneMaxPending = 50

// prLaneMaxHeads bounds the heads a lane remembers, and separately the
// heads its own runs made (PRLane.Heads, PRLane.LaneHeads): two runs' worth
// of commits (maxRunOwnHeads each).
const prLaneMaxHeads = 2 * maxRunOwnHeads

// Kinds of the PR events (#389): what a round of a lane is counted by.
// pr_check_completed counts by its check's name, lower case.
const (
	prLaneKindReview   = "review"
	prLaneKindConflict = "conflict"
	prLaneKindPush     = "push"
)

// PRLaneEvent is one event a lane coalesced into its run, as
// trigger.events lists it: what fired and on which head, never a comment's
// or an agent's text.
type PRLaneEvent struct {
	Type            string    `json:"type"`
	Kind            string    `json:"kind"`
	AutomationID    string    `json:"automation_id,omitempty"`
	CheckName       string    `json:"check_name,omitempty"`
	CheckConclusion string    `json:"check_conclusion,omitempty"`
	HeadSHA         string    `json:"head_sha,omitempty"`
	ReviewState     string    `json:"review_state,omitempty"`
	ReviewAuthor    string    `json:"review_author,omitempty"`
	MergeableState  string    `json:"mergeable_state,omitempty"`
	FiredAt         time.Time `json:"fired_at"`
}

// PRLanePending is one event waiting for its lane's next run: the
// automation dispatch as it arrived, its kind, and when it arrived.
type PRLanePending struct {
	Dispatch  AutomationDispatch `json:"dispatch"`
	Kind      string             `json:"kind"`
	ArrivedAt time.Time          `json:"arrived_at"`
}

// PRLane is one PR lane's state on one pull request (State.PRLanes, keyed
// by prLaneKey). Event-loop state, persisted to pr_lanes.json.
type PRLane struct {
	// Lane is the lane's id; PRURL the pull request.
	Lane  string `json:"lane"`
	PRURL string `json:"pr_url"`
	// IssueID / Identifier name the issue that manages the pull request,
	// and Issue is that issue as the newest event carried it (prLaneIssue:
	// the whole issue, as the automation queue keeps it): the lane's run is
	// admitted with it.
	IssueID    string       `json:"issue_id,omitempty"`
	Identifier string       `json:"identifier"`
	Issue      domain.Issue `json:"issue"`
	// Pending are the events waiting for the lane's next run, oldest first
	// (at most prLaneMaxPending); PendingDropped counts the oldest the
	// bound dropped.
	Pending        []PRLanePending `json:"pending,omitempty"`
	PendingDropped int             `json:"pending_dropped,omitempty"`
	// FollowUp is set when events arrived while the lane had a run in
	// flight: they start as soon as that run ends, without the window.
	FollowUp bool `json:"follow_up,omitempty"`
	// RunID is the lane's live run, QueueID the automation queue entry its
	// next run waits in; at most one is set. While either is, nothing else
	// of the lane starts on the pull request. RunIssueID is the issue RunID
	// runs for, set when the run starts and never by a later event (the
	// pull request may move to another issue meanwhile): the run is live
	// while that issue's run is RunID.
	RunID      string `json:"run_id,omitempty"`
	RunIssueID string `json:"run_issue_id,omitempty"`
	QueueID    string `json:"queue_id,omitempty"`
	// InFlightKinds are the kinds of the in-flight run's events; RunHead is
	// the PR head the lane knew when that run started (the round's start
	// when the worker could not measure it).
	InFlightKinds []string `json:"in_flight_kinds,omitempty"`
	RunHead       string   `json:"run_head,omitempty"`
	// OpenRoundRunID is the lane's last run when the exit that ended it
	// could not tell whether it pushed (stall detection's exit carries no
	// heads; the worker's own exit follows): that later exit decides the
	// round, counted for OpenRoundKinds from OpenRoundHead when it carries
	// no start of its own.
	OpenRoundRunID string   `json:"open_round_run_id,omitempty"`
	OpenRoundKinds []string `json:"open_round_kinds,omitempty"`
	OpenRoundHead  string   `json:"open_round_head,omitempty"`
	// Rounds counts the lane's rounds on the pull request per kind since
	// the last person's push; RoundsTotal counts those rounds (a run counts
	// once however many kinds it had).
	Rounds      map[string]int `json:"rounds,omitempty"`
	RoundsTotal int            `json:"rounds_total,omitempty"`
	// LastHead is the newest head the lane saw (from an event or a run's
	// exit; a head seen before never moves it), OwnHead the head the lane's
	// last round left, Heads the heads seen (events, and every head an
	// itervox run's exit reported), and LaneHeads the heads the lane's own
	// runs made: a pr_synchronized event for one never fires the lane. Both
	// lists oldest first, at most prLaneMaxHeads each.
	LastHead  string   `json:"last_head,omitempty"`
	OwnHead   string   `json:"own_head,omitempty"`
	Heads     []string `json:"heads,omitempty"`
	LaneHeads []string `json:"lane_heads,omitempty"`
	// LastRunAt / LastRunHead are when the lane's last run started and on
	// which head; RunsOnHead counts the lane's runs started on that head.
	LastRunAt   time.Time `json:"last_run_at,omitzero"`
	LastRunHead string    `json:"last_run_head,omitempty"`
	RunsOnHead  int       `json:"runs_on_head,omitempty"`
	// LastPREventAt is when the last of the four PR events arrived
	// (once_per_head).
	LastPREventAt time.Time `json:"last_pr_event_at,omitzero"`
	// Counters over the lane's life on the pull request: runs started,
	// person's pushes seen, events a cap stopped, events once_per_head
	// skipped, and events of a run admission refused.
	Runs             int `json:"runs,omitempty"`
	PersonPushes     int `json:"person_pushes,omitempty"`
	CappedEvents     int `json:"capped_events,omitempty"`
	OncePerHeadSkips int `json:"once_per_head_skips,omitempty"`
	RefusedEvents    int `json:"refused_events,omitempty"`
	// UpdatedAt is when the lane last changed.
	UpdatedAt time.Time `json:"updated_at"`
}

// prLaneKey is the State.PRLanes key of a lane on a pull request.
func prLaneKey(laneID, prURL string) string { return laneID + "|" + prURL }

// inFlight reports whether the lane has a run live or waiting to start.
func (l PRLane) inFlight() bool { return l.RunID != "" || l.QueueID != "" }

// seen reports whether the lane saw head before.
func (l PRLane) seen(head string) bool {
	return slices.Contains(l.Heads, head) || slices.Contains(l.LaneHeads, head)
}

// remember adds head to the heads the lane saw.
func (l *PRLane) remember(head string) { l.Heads = appendBoundedHead(l.Heads, head) }

// rememberOwn adds head to the heads the lane's own runs made (and saw).
func (l *PRLane) rememberOwn(head string) {
	l.remember(head)
	l.LaneHeads = appendBoundedHead(l.LaneHeads, head)
}

// ownHead reports whether one of the lane's runs made head.
func (l PRLane) ownHead(head string) bool {
	return head != "" && (head == l.OwnHead || slices.Contains(l.LaneHeads, head))
}

// appendBoundedHead adds head to heads unless it is there (or empty),
// keeping the newest prLaneMaxHeads.
func appendBoundedHead(heads []string, head string) []string {
	if head == "" || slices.Contains(heads, head) {
		return heads
	}
	heads = append(heads, head)
	if n := len(heads) - prLaneMaxHeads; n > 0 {
		heads = slices.Delete(heads, 0, n)
	}
	return heads
}

// ranOn reports whether a lane run started on head.
func (l PRLane) ranOn(head string) bool { return !l.LastRunAt.IsZero() && l.LastRunHead == head }

// runsOn is how many of the lane's runs started on head.
func (l PRLane) runsOn(head string) int {
	if !l.ranOn(head) {
		return 0
	}
	return l.RunsOnHead
}

// prLaneIssue is the copy of issue a lane keeps for its run: the whole
// issue, as the automation queue keeps (and persists) a held dispatch's.
// The claim check refreshes only the tracker-owned fields of a state read
// (mergeFresh), so what is left out here would be missing from the run's
// entry, which startRun's memory, playbook and related-work choices read.
func prLaneIssue(issue domain.Issue) domain.Issue { return copyDomainIssue(issue) }

// prLaneEventKind is the kind an event counts rounds by (#389): a check's
// name (lower case), "review", "conflict", "push", or the trigger type of
// any other trigger.
func prLaneEventKind(t AutomationTriggerContext) string {
	switch t.Type {
	case config.AutomationTriggerPRCheckCompleted:
		if name := strings.ToLower(strings.TrimSpace(t.CheckName)); name != "" {
			return name
		}
	case config.AutomationTriggerPRReviewSubmitted:
		return prLaneKindReview
	case config.AutomationTriggerPRMergeableChanged:
		return prLaneKindConflict
	case config.AutomationTriggerPRSynchronized:
		return prLaneKindPush
	}
	return t.Type
}

// prLaneEventOf is the trigger.events entry of a pending event.
func prLaneEventOf(p PRLanePending) PRLaneEvent {
	t := p.Dispatch.Trigger
	return PRLaneEvent{
		Type: t.Type, Kind: p.Kind, AutomationID: p.Dispatch.AutomationID,
		CheckName: t.CheckName, CheckConclusion: t.CheckConclusion, HeadSHA: t.HeadSHA,
		ReviewState: t.ReviewState, ReviewAuthor: t.ReviewAuthor, MergeableState: t.MergeableState,
		FiredAt: t.FiredAt,
	}
}

// managedPRForIssue is the pull request the issue manages, the one a run
// recorded last when it has several; "" for none.
func managedPRForIssue(state State, identifier string) string {
	var best ManagedPR
	for _, pr := range state.ManagedPRs {
		if !strings.EqualFold(pr.Identifier, identifier) {
			continue
		}
		if best.PRURL == "" || pr.RecordedAt.After(best.RecordedAt) ||
			(pr.RecordedAt.Equal(best.RecordedAt) && pr.PRURL > best.PRURL) {
			best = pr
		}
	}
	return best.PRURL
}

// prLaneFor reports whether dispatch belongs to a PR lane (#389) and names
// the lane, its State.PRLanes key and the pull request: the trigger's PR
// for the four PR events (claimPREventDedup made sure the issue manages
// it), else the issue's managed PR. A dispatch of an automation in no
// lane, a test fire, a lane's own run and a dispatch with no pull request
// to name go on as before.
func (o *Orchestrator) prLaneFor(state State, issue domain.Issue, dispatch AutomationDispatch) (config.PRLaneConfig, string, string, bool) {
	if o.cfg == nil || len(o.cfg.PRLanes) == 0 || dispatch.PRLane != "" || dispatch.Trigger.Type == TestAutomationTriggerType {
		return config.PRLaneConfig{}, "", "", false
	}
	lane, ok := o.cfg.PRLaneOf(dispatch.AutomationID)
	if !ok {
		return config.PRLaneConfig{}, "", "", false
	}
	prURL := dispatch.Trigger.PRURL
	if !config.IsPREventTrigger(dispatch.Trigger.Type) {
		prURL = managedPRForIssue(state, issue.Identifier)
	}
	if prURL == "" {
		return config.PRLaneConfig{}, "", "", false
	}
	return lane, prLaneKey(lane.ID, prURL), prURL, true
}

// notePRLaneEvent records dispatch as a pending event of its lane on prURL
// and starts the lane's run when it may (#389). It reports true when the
// lane took the event, as the queue accepts a held dispatch (the lane's own
// push, dropped, counts as taken), and false for a trigger a lane does not
// take (config.IsPRLaneTrigger), which the caller dispatches as if the rule
// were in no lane. Event loop only.
func (o *Orchestrator) notePRLaneEvent(ctx context.Context, state *State, issue domain.Issue, dispatch AutomationDispatch,
	lane config.PRLaneConfig, key, prURL string, now time.Time) bool {
	if !config.IsPRLaneTrigger(dispatch.Trigger.Type) {
		// ValidatePRLanes refuses such a rule in a lane; should one get here
		// anyway (a rate_limited fallback, an input_required answer), the
		// lane does not take it and it is dispatched as if in no lane: its
		// producer counts it dispatched, and a lane could drop it.
		slog.Warn("orchestrator: PR lane does not take this trigger; dispatching it outside the lane",
			"lane", lane.ID, "identifier", issue.Identifier, "automation", dispatch.AutomationID, "trigger", dispatch.Trigger.Type)
		return false
	}
	if state.PRLanes == nil {
		state.PRLanes = make(map[string]PRLane)
	}
	l, known := state.PRLanes[key]
	if !known {
		l = PRLane{Lane: lane.ID, PRURL: prURL}
		// The head the run that recorded the pull request left is itervox's.
		if pr, ok := state.ManagedPRs[prURL]; ok && pr.OpenedHeadSHA != "" {
			l.remember(pr.OpenedHeadSHA)
			l.LastHead = pr.OpenedHeadSHA
		}
	}
	l.IssueID, l.Identifier, l.Issue = issue.ID, issue.Identifier, prLaneIssue(issue)
	kind := prLaneEventKind(dispatch.Trigger)
	if dispatch.Trigger.Type == config.AutomationTriggerPRSynchronized && l.ownHead(dispatch.Trigger.HeadSHA) {
		// The lane's own push (any head one of its runs made, whatever
		// that run's outcome) never fires the lane again, as a
		// pr_synchronized rule never fires on its own run's push
		// (recordManagedPR); settlePRLaneRound drops one that arrived
		// during the run.
		state.AutomationDropsSelfReentryTotal++
		state.PRLanes[key] = l
		slog.Info("orchestrator: PR lane event dropped: the push is the lane's own",
			"lane", lane.ID, "identifier", issue.Identifier, "pr_url", prURL, "head_sha", dispatch.Trigger.HeadSHA)
		return true
	}
	if config.IsPREventTrigger(dispatch.Trigger.Type) {
		l.LastPREventAt = now
		_, runLive := state.Running[issue.ID]
		if l.RunIssueID != "" && state.Running[l.RunIssueID] != nil {
			runLive = true // the lane's run, for the issue that had the PR when it started
		}
		o.observePRLaneHead(state, &l, dispatch.Trigger.HeadSHA, runLive)
	}
	if l.inFlight() {
		l.FollowUp = true
	}
	l.Pending = append(l.Pending, PRLanePending{Dispatch: dispatch, Kind: kind, ArrivedAt: now})
	if n := len(l.Pending) - prLaneMaxPending; n > 0 {
		l.Pending = slices.Delete(l.Pending, 0, n)
		l.PendingDropped += n
		slog.Warn("orchestrator: PR lane pending events over the bound, oldest dropped",
			"lane", lane.ID, "identifier", issue.Identifier, "pr_url", prURL, "dropped", n)
	}
	l.UpdatedAt = now
	state.PRLanes[key] = l
	slog.Info("orchestrator: PR lane event recorded",
		"lane", lane.ID, "identifier", issue.Identifier, "pr_url", prURL, "automation", dispatch.AutomationID,
		"trigger", dispatch.Trigger.Type, "kind", kind, "pending", len(l.Pending), "in_flight", l.inFlight())
	o.pumpPRLane(ctx, state, key, now)
	return true
}

// pumpPRLanes starts every lane run that may start now. The event loop
// calls it on each tick (the coalesce windows) and after the events that
// free admission (a run's exit among them). Event loop only.
func (o *Orchestrator) pumpPRLanes(ctx context.Context, state *State, now time.Time) {
	if len(state.PRLanes) == 0 {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(state.PRLanes)) {
		o.pumpPRLane(ctx, state, key, now)
	}
}

// pumpPRLane starts the lane's run on its pull request when it may (#389):
// nothing of the lane in flight on the PR, events pending, and the
// coalesce window over or the events arrived during the previous run. The
// run takes every pending event (the oldest one alone with coalesce off),
// less what the lane's gates drop (prLaneRun). Event loop only.
func (o *Orchestrator) pumpPRLane(ctx context.Context, state *State, key string, now time.Time) {
	l, ok := state.PRLanes[key]
	if !ok {
		return
	}
	lane, ok := o.cfg.PRLane(l.Lane)
	if !ok {
		return // the lane left the configuration: loadPRLanesFromDisk drops it
	}
	if releasePRLaneGone(state, key, &l) {
		state.PRLanes[key] = l
	}
	window := time.Duration(lane.CoalesceWindowSeconds) * time.Second
	if !lane.Coalesce {
		window = 0
	}
	for len(l.Pending) > 0 && !l.inFlight() {
		if !l.FollowUp && window > 0 && now.Sub(l.Pending[0].ArrivedAt) < window {
			break
		}
		n := len(l.Pending)
		if !lane.Coalesce {
			n = 1
		}
		take := slices.Clone(l.Pending[:n])
		l.Pending = slices.Delete(l.Pending, 0, n)
		dispatch, kinds, ok := o.prLaneRun(state, key, &l, lane, take, now)
		if !ok {
			continue
		}
		l.FollowUp = false
		l.UpdatedAt = now
		state.PRLanes[key] = l
		o.admitPRLaneRun(ctx, state, key, l.Issue, dispatch, kinds, now)
		l = state.PRLanes[key]
	}
	if len(l.Pending) == 0 {
		l.FollowUp = false
	}
	state.PRLanes[key] = l
}

// prLaneRun applies the lane's gates to the events a run would take and
// builds that run's dispatch. once_per_head skips a run that no PR event
// asks for on a head the lane already ran on, unless a PR event arrived
// after that run started. A capped kind's events are dropped, each kind
// raising one needs-person item for the head. ok is false when no event
// is left. Event loop only.
func (o *Orchestrator) prLaneRun(state *State, key string, l *PRLane, lane config.PRLaneConfig, take []PRLanePending, now time.Time) (AutomationDispatch, []string, bool) {
	head := l.LastHead
	prEvent := slices.ContainsFunc(take, func(p PRLanePending) bool { return config.IsPREventTrigger(p.Dispatch.Trigger.Type) })
	if lane.OncePerHead && !prEvent && l.ranOn(head) && !l.LastPREventAt.After(l.LastRunAt) {
		l.OncePerHeadSkips += len(take)
		slog.Info("orchestrator: PR lane run skipped: the lane already ran on this head (once_per_head)",
			"lane", lane.ID, "identifier", l.Identifier, "pr_url", l.PRURL, "head_sha", head, "events", len(take))
		return AutomationDispatch{}, nil, false
	}
	kept := make([]PRLanePending, 0, len(take))
	for _, p := range take {
		if limit := lane.MaxRounds.For(p.Kind); limit > 0 && l.Rounds[p.Kind] >= limit {
			l.CappedEvents++
			if o.raiseNeedsPerson(state, prLaneCapItem(*l, p.Kind, head, now)) {
				slog.Info("orchestrator: PR lane kind reached its round cap, a person needs to look",
					"lane", lane.ID, "identifier", l.Identifier, "pr_url", l.PRURL, "kind", p.Kind,
					"rounds", l.Rounds[p.Kind], "max_rounds", limit, "head_sha", head)
			}
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return AutomationDispatch{}, nil, false
	}
	return prLaneDispatch(*l, key, kept, head), prLaneKinds(kept), true
}

// prLaneDispatch is the lane's run: the earliest event's dispatch (its
// rule, profile and instructions) with every taken event in
// trigger.events, the round, the rounds per kind (with each of the run's
// kinds, 0 when it has no round yet) and the lane's earlier runs on head.
// trigger.pr_url names the lane's pull request when the earliest event did
// not carry it (a cron sweep).
func prLaneDispatch(l PRLane, key string, take []PRLanePending, head string) AutomationDispatch {
	d := cloneAutomationDispatch(take[0].Dispatch)
	d.PRLane = key
	events := make([]PRLaneEvent, 0, len(take))
	for _, p := range take {
		events = append(events, prLaneEventOf(p))
	}
	d.Trigger.Events = events
	d.Trigger.Round = l.RoundsTotal + 1
	// Every kind with a round, and every kind of the run's events (0 when
	// it has none yet), so {{ trigger.rounds_by_kind.<kind> }} of an event
	// the run carries is always defined (prompts render strict variables).
	d.Trigger.RoundsByKind = make(map[string]int, len(l.Rounds)+len(take))
	maps.Copy(d.Trigger.RoundsByKind, l.Rounds)
	for _, p := range take {
		if _, ok := d.Trigger.RoundsByKind[p.Kind]; !ok {
			d.Trigger.RoundsByKind[p.Kind] = 0
		}
	}
	d.Trigger.PreviousRunsOnHead = l.runsOn(head)
	if d.Trigger.PRURL == "" {
		d.Trigger.PRURL = l.PRURL
	}
	return d
}

// prLaneKinds are the distinct kinds of events, sorted.
func prLaneKinds(events []PRLanePending) []string {
	kinds := make([]string, 0, len(events))
	for _, p := range events {
		if !slices.Contains(kinds, p.Kind) {
			kinds = append(kinds, p.Kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

// admitPRLaneRun hands the lane's run to the automation admission path and
// records where it went: started (startRun made it the lane's run through
// notePRLaneRunStarted), queued (the automation queue entry the lane now
// waits on), or not admitted (its events are spent, as a refused
// automation dispatch's are). Event loop only.
func (o *Orchestrator) admitPRLaneRun(ctx context.Context, state *State, key string, issue domain.Issue, d AutomationDispatch, kinds []string, now time.Time) {
	l := state.PRLanes[key]
	l.InFlightKinds = kinds
	state.PRLanes[key] = l
	accepted := o.admitAutomation(ctx, state, issue, d, now)
	l = state.PRLanes[key]
	if l.RunID != "" {
		return
	}
	qid := automationQueueKey(issue, d)
	if e := state.AutomationQueue[qid]; accepted && e != nil && e.PRLane == key {
		l.QueueID = qid
		slog.Info("orchestrator: PR lane run queued", "lane", l.Lane, "identifier", issue.Identifier,
			"pr_url", l.PRURL, "reason", e.Reason, "events", len(d.Trigger.Events))
	} else {
		l.InFlightKinds = nil
		if !accepted {
			l.RefusedEvents += len(d.Trigger.Events)
		}
		slog.Info("orchestrator: PR lane run not started", "lane", l.Lane, "identifier", issue.Identifier,
			"pr_url", l.PRURL, "accepted", accepted, "events", len(d.Trigger.Events))
	}
	state.PRLanes[key] = l
}

// cloneAutomationDispatch copies d with its own trigger (cloneTrigger).
func cloneAutomationDispatch(d AutomationDispatch) AutomationDispatch {
	d.Trigger = cloneTrigger(d.Trigger)
	return d
}

// cloneTrigger copies t with its own reference fields, so a copy shares no
// slice or map with t.
func cloneTrigger(t AutomationTriggerContext) AutomationTriggerContext {
	t.ResolvedBlockers = copyBlockerRefs(t.ResolvedBlockers)
	t.PreviouslyBlockedBy = copyBlockerRefs(t.PreviouslyBlockedBy)
	t.Events = cloneSlice(t.Events)
	t.RoundsByKind = maps.Clone(t.RoundsByKind)
	return t
}
