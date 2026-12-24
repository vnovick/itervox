package orchestrator

import (
	"context"
	"errors"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/workspace"
)

// #377: the run context every hook a run starts can read — its issue
// (identifier, tracker id, URL), the workspace branch, the run's id (the
// one the dashboard and the API use, and that an agent with
// allowed_actions gets as ITERVOX_RUN_ID) and its profile. after_run also
// reads how the turn before it ended. workspace.RunHook sets them over any
// inherited value and strips an inherited one the run does not set.

// hookRunContext is the run's part of every hook's environment; nil when
// no hook is configured (the branch would cost a git call for nothing).
func (o *Orchestrator) hookRunContext(ctx context.Context, issue domain.Issue, runID, profile, wsPath, worktreeBranch string) []string {
	h := o.cfg.Hooks // read-only after startup
	if strings.TrimSpace(h.AfterCreate+h.BeforeRun+h.AfterRun+h.BeforeRemove) == "" {
		return nil
	}
	url := ""
	if issue.URL != nil {
		url = *issue.URL
	}
	env := workspace.IssueHookEnv(issue.Identifier, issue.ID, url, o.hookBranch(ctx, wsPath, worktreeBranch))
	return append(env, workspace.RunHookEnv(runID, profile)...)
}

// withHookThreadEnv gives every hook of the run the issue's Slack thread
// (#376), read as each hook starts; ctx unchanged when there is no source.
func (o *Orchestrator) withHookThreadEnv(ctx context.Context, identifier string) context.Context {
	fn := o.hookThreadEnv // set before Run
	if fn == nil || identifier == "" {
		return ctx
	}
	return workspace.WithLazyHookEnv(ctx, func() []string { return fn(identifier) })
}

// hookBranch is the workspace branch a hook is told about: the worktree's
// branch in worktree mode; in directory mode the branch the workspace is on,
// unless that is the default branch (the agent has not made its own yet).
func (o *Orchestrator) hookBranch(ctx context.Context, wsPath, worktreeBranch string) string {
	if o.cfg.Workspace.Worktree { // read-only after startup
		return worktreeBranch
	}
	if wsPath == "" {
		return ""
	}
	branch := workspace.GetCurrentBranch(ctx, wsPath)
	if workspace.IsDefaultBranch(branch) {
		return ""
	}
	return branch
}

// hookTurnOutcome is how a turn ended, as an after_run hook reads it.
func hookTurnOutcome(result agent.TurnResult, runErr error) string {
	switch {
	case errors.Is(runErr, context.Canceled):
		return workspace.OutcomeCancelled
	case errors.Is(runErr, context.DeadlineExceeded), errors.Is(runErr, agent.ErrReadTimeout):
		return workspace.OutcomeTimedOut
	case result.InputRequired && runErr == nil:
		return workspace.OutcomeInputRequired
	case result.Failed || runErr != nil:
		return workspace.OutcomeFailed
	}
	return workspace.OutcomeSucceeded
}
