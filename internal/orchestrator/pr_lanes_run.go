package orchestrator

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/config"
)

// pr_lanes_run.go — a PR lane's run from its start to its exit (#389), and
// the heads the lane sees on its pull request. Event-loop only, like every
// State.PRLanes write.

// notePRLaneRunStarted makes runID the run in flight of the lane key names
// (#389): the lane records it, the issue it runs for, and the head it starts
// on. startRun calls it for a run whose RunEntry names a lane, so the lane
// always learns the run's ID, whether the run started at once or from the
// automation queue.
func notePRLaneRunStarted(state *State, key, runID, issueID string, at time.Time) {
	if key == "" {
		return
	}
	l, ok := state.PRLanes[key]
	if !ok {
		return // the lane was pruned (its issue turned terminal) meanwhile
	}
	if at.IsZero() {
		at = time.Now()
	}
	l.RunID, l.RunIssueID, l.QueueID = runID, issueID, ""
	l.RunHead = l.LastHead
	if l.ranOn(l.LastHead) {
		l.RunsOnHead++
	} else {
		l.RunsOnHead = 1
	}
	l.LastRunHead, l.LastRunAt = l.LastHead, at
	l.Runs++
	l.UpdatedAt = at
	state.PRLanes[key] = l
	slog.Info("orchestrator: PR lane run started", "lane", l.Lane, "identifier", l.Identifier,
		"pr_url", l.PRURL, "run_id", runID, "head_sha", l.RunHead, "kinds", l.InFlightKinds)
}

// settlePRLaneExit is a run exit's PR lane bookkeeping (#389), for the
// run's own exit only (never reconcile's stop event that precedes it).
// notePRLaneExitHeads records the heads the exit reports on every lane of
// its pull request or issue. The exit of a lane's own run (laneKey, runID)
// then ends the lane's run: settlePRLaneRound decides its round from the
// heads its worker measured, and the events that arrived meanwhile start
// next. An exit that carries no head (stall detection's, which the
// worker's own exit follows) leaves the round open for that later exit.
func (o *Orchestrator) settlePRLaneExit(state *State, laneKey, runID string, exit *RunEntry, now time.Time) {
	o.notePRLaneExitHeads(state, runID, exit, now)
	if laneKey == "" {
		return
	}
	l, ok := state.PRLanes[laneKey]
	if !ok || l.RunID == "" || (runID != "" && l.RunID != runID) {
		return
	}
	ranID, kinds, runHead := l.RunID, l.InFlightKinds, l.RunHead
	l.RunID, l.RunIssueID, l.RunHead, l.InFlightKinds = "", "", "", nil
	if exit != nil && exit.HeadSHA != "" {
		o.settlePRLaneRound(state, &l, exit, kinds, runHead)
	} else {
		l.OpenRoundRunID, l.OpenRoundKinds, l.OpenRoundHead = ranID, kinds, runHead
	}
	if len(l.Pending) > 0 {
		l.FollowUp = true // the events that arrived during the run start now
	}
	l.UpdatedAt = now
	state.PRLanes[laneKey] = l
}

// notePRLaneExitHeads records the heads an itervox run's exit reports
// (#389) — the branch head its worker measured and the commits the run
// made — as heads seen on every lane of the exit's pull request, or of its
// issue (a run that did not look for its pull request names none). They
// are itervox's own: none reads as a person's push when an event names it
// later, whatever the exit's outcome. On the lanes of that pull request
// (or of the issue, when the exit names none), a head the lane never saw
// becomes LastHead and clears the needs-person items of the older heads; a
// head seen before never moves LastHead, and neither does a head of
// another of the issue's pull requests. A lane whose round runID left open
// (settlePRLaneExit) is settled now. Called for every exit of a run, a
// superseded one's too. Event loop only.
func (o *Orchestrator) notePRLaneExitHeads(state *State, runID string, exit *RunEntry, now time.Time) {
	if exit == nil || len(state.PRLanes) == 0 || (exit.HeadSHA == "" && len(exit.OwnHeads) == 0) {
		return
	}
	prURL := cmp.Or(exit.HeadPRURL, exit.PRURL)
	for _, key := range slices.Sorted(maps.Keys(state.PRLanes)) {
		l := state.PRLanes[key]
		samePR := prURL != "" && l.PRURL == prURL
		sameIssue := exit.Issue.ID != "" && (l.IssueID == exit.Issue.ID || l.RunIssueID == exit.Issue.ID)
		if !samePR && !sameIssue {
			continue
		}
		newHead := (samePR || prURL == "") && exit.HeadSHA != "" && !l.seen(exit.HeadSHA)
		for _, head := range exit.OwnHeads {
			l.remember(head)
		}
		l.remember(exit.HeadSHA)
		if newHead {
			l.LastHead = exit.HeadSHA
			o.clearNeedsPersonForPR(state, l.PRURL, exit.HeadSHA)
		}
		if runID != "" && l.OpenRoundRunID == runID && exit.HeadSHA != "" {
			kinds, head := l.OpenRoundKinds, l.OpenRoundHead
			l.OpenRoundRunID, l.OpenRoundKinds, l.OpenRoundHead = "", nil, ""
			o.settlePRLaneRound(state, &l, exit, kinds, head)
			l.UpdatedAt = now
		}
		state.PRLanes[key] = l
	}
}

// settlePRLaneRound decides the round of a lane's run from the heads its
// worker measured (#389): the run is a round when the pull request's head at
// its exit is not the head before its first turn (StartHeadSHA, or runHead,
// the head the lane knew, when the worker could not measure it), whatever
// the exit's outcome; it counts once for each of kinds. The heads the run
// made are the lane's own (LaneHeads): their pr_synchronized events, pending
// or later, never fire the lane. Heads about another pull request than the
// lane's decide nothing. Event loop only.
func (o *Orchestrator) settlePRLaneRound(state *State, l *PRLane, exit *RunEntry, kinds []string, runHead string) {
	if cmp.Or(exit.HeadPRURL, exit.PRURL) != l.PRURL {
		return
	}
	start := cmp.Or(exit.StartHeadSHA, runHead)
	own := slices.Clone(exit.OwnHeads)
	if exit.HeadSHA != start && !slices.Contains(own, exit.HeadSHA) {
		own = append(own, exit.HeadSHA)
	}
	for _, head := range own {
		l.rememberOwn(head)
	}
	// The run's own pushes, seen while it ran, do not fire the lane again
	// (notePRLaneEvent drops one that arrives later).
	l.Pending = slices.DeleteFunc(l.Pending, func(p PRLanePending) bool {
		mine := p.Dispatch.Trigger.Type == config.AutomationTriggerPRSynchronized && slices.Contains(own, p.Dispatch.Trigger.HeadSHA)
		if mine {
			state.AutomationDropsSelfReentryTotal++
		}
		return mine
	})
	if exit.HeadSHA == start {
		return // the run left the head it started on: no round
	}
	if l.Rounds == nil {
		l.Rounds = make(map[string]int, len(kinds))
	}
	for _, kind := range kinds {
		l.Rounds[kind]++
	}
	l.RoundsTotal++
	l.OwnHead = exit.HeadSHA
	slog.Info("orchestrator: PR lane round", "lane", l.Lane, "identifier", l.Identifier, "pr_url", l.PRURL,
		"start_head", start, "head_sha", exit.HeadSHA, "kinds", kinds, "rounds", l.Rounds, "outcome", exit.TerminalReason)
}

// observePRLaneHead records head, seen on the lane's pull request in an
// incoming PR event (#389). A head the lane saw before (from an event, or
// from an itervox run's exit: its measured head and its commits) changes
// nothing, LastHead included. A head the lane never saw is a new head: it
// clears the needs-person items raised for the pull request's older heads.
// It is also a person's push, which resets the lane's rounds, unless a run
// of the issue is live (the head is that run's own push), it is the head
// the lane's last round left, or the lane knew no head before.
func (o *Orchestrator) observePRLaneHead(state *State, l *PRLane, head string, runLive bool) {
	if head == "" || l.seen(head) {
		return
	}
	knew := len(l.Heads) > 0
	l.remember(head)
	l.LastHead = head
	if knew && !runLive && head != l.OwnHead {
		if l.RoundsTotal > 0 || len(l.Rounds) > 0 {
			slog.Info("orchestrator: PR lane rounds reset by a new head no run pushed",
				"lane", l.Lane, "identifier", l.Identifier, "pr_url", l.PRURL, "head_sha", head, "rounds", l.Rounds)
		}
		l.Rounds, l.RoundsTotal = nil, 0
		l.PersonPushes++
	}
	o.clearNeedsPersonForPR(state, l.PRURL, head)
}

// releasePRLaneGone frees a lane whose run in flight is gone without its
// exit having settled the lane (#389): the automation queue entry it waited
// in was dropped, or its run ended unseen (a restart: no run survives the
// daemon). The events that arrived meanwhile then start without the window.
// Reports whether it changed l.
func releasePRLaneGone(state *State, key string, l *PRLane) bool {
	gone := false
	if l.QueueID != "" {
		if e := state.AutomationQueue[l.QueueID]; e == nil || e.PRLane != key {
			l.QueueID, gone = "", true
		}
	}
	if l.RunID != "" && !prLaneRunLive(state, l) {
		l.RunID, l.RunIssueID, l.RunHead, gone = "", "", "", true
	}
	if gone {
		l.InFlightKinds = nil
		if len(l.Pending) > 0 {
			l.FollowUp = true
		}
	}
	return gone
}

// prLaneRunLive reports whether the lane's run is still its issue's: live,
// or stopped by reconcile or stall detection with its own exit still to
// come. The issue is the one the run started for (RunIssueID), never the
// issue of a later event: the pull request may have moved to another issue.
func prLaneRunLive(state *State, l *PRLane) bool {
	issueID := cmp.Or(l.RunIssueID, l.IssueID)
	if e := state.Running[issueID]; e != nil && e.RunID == l.RunID {
		return true
	}
	rec, ok := state.LatestRun[issueID]
	return ok && rec.ID == l.RunID && !rec.Exited
}

// prunePRLanes drops the lanes of the issues keep rejects (#389): their
// pull requests are done with the issue. Event loop only.
func prunePRLanes(state *State, keep func(ident string) bool) {
	for key, l := range state.PRLanes {
		if !keep(l.Identifier) {
			delete(state.PRLanes, key)
		}
	}
}

// clonePRLanes deep-copies the lanes (State.Clone).
func clonePRLanes(m map[string]PRLane) map[string]PRLane {
	if m == nil {
		return nil
	}
	out := make(map[string]PRLane, len(m))
	for k, l := range m {
		c := l
		c.Issue = copyDomainIssue(l.Issue)
		if l.Pending != nil {
			c.Pending = make([]PRLanePending, len(l.Pending))
			for i, p := range l.Pending {
				p.Dispatch = cloneAutomationDispatch(p.Dispatch)
				c.Pending[i] = p
			}
		}
		c.InFlightKinds = cloneSlice(l.InFlightKinds)
		c.OpenRoundKinds = cloneSlice(l.OpenRoundKinds)
		c.Rounds = maps.Clone(l.Rounds)
		c.Heads = cloneSlice(l.Heads)
		c.LaneHeads = cloneSlice(l.LaneHeads)
		out[k] = c
	}
	return out
}
