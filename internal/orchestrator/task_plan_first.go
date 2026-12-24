package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/workspace"
)

// "Create and plan": a task created with TaskRequest.Plan waits for an
// approved plan before any worker run, without a label or a setting. The
// task spec's PlanFirst field is the record (persisted with the specs);
// State.PlanFirstTasks mirrors it for the plan gate (planRequired), seeded
// at Run start, set by CreateTask and cleared by SkipTaskPlan through
// EventTaskPlanFirst, and by startRun when the task's first worker run
// starts. The approval itself is State.PlanApprovals, as for a labelled
// issue.

// EventTaskPlanFirst is sent by CreateTask and SkipTaskPlan.
const EventTaskPlanFirst EventType = "TaskPlanFirst"

// planFirstUpdate is EventTaskPlanFirst's payload.
type planFirstUpdate struct {
	identifier string
	held       bool
}

// seededPlanFirstTasks are the tasks whose spec still waits for a plan.
// Run start.
func (o *Orchestrator) seededPlanFirstTasks() map[string]bool {
	b := &o.tasks
	b.mu.Lock()
	defer b.mu.Unlock()
	var m map[string]bool
	for id, s := range b.specs {
		if s.PlanFirst && id != "" {
			if m == nil {
				m = map[string]bool{}
			}
			m[id] = true
		}
	}
	return m
}

// sendTaskPlanFirst tells the loop that identifier waits (held) or no
// longer waits for a plan. It blocks until the loop takes the event, the
// loop exits or ctx ends, and reports whether the loop took it (false
// before Run: the seed covers that time).
func (o *Orchestrator) sendTaskPlanFirst(ctx context.Context, identifier string, held bool) bool {
	done := o.loopExitedCh()
	if done == nil {
		return false
	}
	ev := OrchestratorEvent{Type: EventTaskPlanFirst, Identifier: identifier,
		planFirst: &planFirstUpdate{identifier: identifier, held: held}}
	select {
	case o.events <- ev:
		return true
	case <-done:
	case <-ctx.Done():
	}
	metrics.EventDropped()
	slog.Warn("orchestrator: plan-first hold not recorded", "identifier", identifier, "held", held)
	return false
}

// applyTaskPlanFirst handles EventTaskPlanFirst. Event loop only.
func applyTaskPlanFirst(state *State, ev OrchestratorEvent) {
	u := ev.planFirst
	if u == nil || u.identifier == "" {
		return
	}
	if u.held {
		if state.PlanFirstTasks == nil {
			state.PlanFirstTasks = map[string]bool{}
		}
		state.PlanFirstTasks[u.identifier] = true
		return
	}
	delete(state.PlanFirstTasks, u.identifier)
}

// SkipTaskPlan lets a task created with "Create and plan" start without an
// approved plan: ErrTaskNotFound for an identifier that is not a task.
// Releasing a task that does not wait is not an error. A task waiting in a
// backlog state (tracker.backlog_states) is first moved to the first active
// state, recorded as the operator's move, so releasing it starts it; a move
// that fails changes nothing. Any goroutine.
func (o *Orchestrator) SkipTaskPlan(ctx context.Context, identifier string) error {
	if _, ok := o.TaskSpec(identifier); !ok {
		return ErrTaskNotFound
	}
	// Not cancelled with the request: once moved, the release must reach
	// the loop.
	ctx = context.WithoutCancel(ctx)
	if err := o.moveTaskOutOfBacklog(ctx, identifier); err != nil {
		return err
	}
	b := &o.tasks
	b.mu.Lock()
	s, ok := b.specs[identifier]
	if !ok {
		b.mu.Unlock()
		return ErrTaskNotFound
	}
	if s.PlanFirst {
		s.PlanFirst = false
		b.specs[identifier] = s
		o.saveTasksLocked()
	}
	b.mu.Unlock()
	hctx, cancel := context.WithTimeout(ctx, taskHoldWait)
	o.sendTaskPlanFirst(hctx, identifier, false)
	cancel()
	slog.Info("orchestrator: task released to start without a plan", "identifier", identifier)
	if o.OnStateChange != nil {
		o.OnStateChange()
	}
	return nil
}

// taskMoveWait bounds the tracker read and write that move a task out of
// its backlog state when it starts without a plan.
const taskMoveWait = 30 * time.Second

// moveTaskOutOfBacklog moves identifier's issue from a backlog state to
// the first active state, recorded as the operator's move: a task created
// with "Create and plan" waits there, and starting it without a plan
// should start it. Nothing to do for an issue in any other state, one the
// tracker no longer has, or without both kinds of state configured.
func (o *Orchestrator) moveTaskOutOfBacklog(ctx context.Context, identifier string) error {
	active := o.firstActiveState()
	if active == "" || o.firstBacklogState() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, taskMoveWait)
	defer cancel()
	issue, err := o.tracker.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return fmt.Errorf("orchestrator: read task %s: %w", identifier, err)
	}
	if issue == nil || !o.isBacklogState(issue.State) {
		return nil
	}
	if err := o.tracker.UpdateIssueState(ctx, issue.ID, active); err != nil {
		return fmt.Errorf("orchestrator: move task %s to %q: %w", identifier, active, err)
	}
	o.RecordIssueStatusChange(IssueStatusChange{Identifier: identifier, FromState: issue.State,
		ToState: active, Source: StatusSourceDashboard})
	slog.Info("orchestrator: task moved out of the backlog to start without a plan",
		"identifier", identifier, "from", issue.State, "to", active)
	return nil
}

// isBacklogState reports whether state is one of tracker.backlog_states
// (trimmed, in any letter case).
func (o *Orchestrator) isBacklogState(state string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	o.cfgMu.RLock()
	defer o.cfgMu.RUnlock()
	for _, s := range o.cfg.Tracker.BacklogStates {
		if strings.EqualFold(strings.TrimSpace(s), state) {
			return true
		}
	}
	return false
}

// TaskWaitsForPlan reports whether identifier's task waits for an approved
// plan before it starts (the issue detail, the plan service's hook).
func (o *Orchestrator) TaskWaitsForPlan(identifier string) bool {
	s, ok := o.TaskSpec(identifier)
	return ok && s.PlanFirst
}

// taskStartedWithoutPlanHold records that a plan-first task's first worker
// run started: it waits for nothing from here, whatever then happens to
// its plan (a discard, a redraft). Event loop (startRun).
func (o *Orchestrator) taskStartedWithoutPlanHold(state *State, identifier string) {
	delete(state.PlanFirstTasks, identifier)
	b := &o.tasks
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.specs[identifier]; ok && s.PlanFirst {
		s.PlanFirst = false
		b.specs[identifier] = s
		o.saveTasksLocked()
	}
}

// SetAttachmentStore sets the store of the files attached to tasks and
// plans (internal/attachments): CreateTask claims a task's uploads into it
// and every worker run gets the issue's files. Set before Run.
func (o *Orchestrator) SetAttachmentStore(s *attachments.Store) { o.attach = s }

// attachmentsExclude is the info/exclude line that keeps delivered files
// out of the agent's commits.
const attachmentsExclude = "/" + attachments.WorktreeDir + "/"

// deliverAttachments copies the issue's attached files (the task's and
// those of its plan conversation) into the run's workspace, through its
// root, and keeps them out of git. A failure is logged and the run goes on
// without them. Worker goroutine.
func (o *Orchestrator) deliverAttachments(ctx context.Context, identifier, wsPath, runLogID string) {
	if o.attach == nil || wsPath == "" {
		return
	}
	files, err := o.attach.Files(identifier)
	if err != nil || len(files) == 0 {
		if err != nil {
			slog.Warn("worker: attachments unreadable", "identifier", identifier, "error", err)
		}
		return
	}
	if err := workspace.ExcludePaths(ctx, wsPath, []string{attachmentsExclude}); err != nil {
		// Not fatal: the files are still useful; they only risk being
		// committed by an agent that adds everything.
		slog.Warn("worker: cannot keep attachments out of git", "identifier", identifier, "error", err)
	}
	got, err := o.attach.Deliver(wsPath, files)
	if err != nil {
		slog.Warn("worker: attachments not delivered", "identifier", identifier, "delivered", len(got), "error", err)
	}
	if len(got) > 0 && o.logBuf != nil {
		o.logBuf.Add(identifier, makeBufLineWithSession("INFO",
			"worker: "+plural(len(got), "attached file")+" in "+attachments.WorktreeDir+"/", runLogID))
	}
}

// plural is "1 attached file" / "3 attached files".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
