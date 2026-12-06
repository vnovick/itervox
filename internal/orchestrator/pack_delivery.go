package orchestrator

import (
	"context"
	"log/slog"
	"slices"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// preparePackDelivery delivers what a run of profileName needs from the
// pack its profile comes from (docs/design/packs.md §5.2, §5.3): the
// profile's skills as worktree files (or, for an inlined backend, a check
// that the installed files still match the lock-checked bytes the prompt's
// `## Skills` block points at) and the pack's MCP servers by the backend's
// route. It returns the run's context (with any agent environment the
// delivery adds), the arguments to append to the agent command for every
// turn, and a cleanup the worker defers — non-nil even on error. A
// profile from no pack gets nothing. Worker goroutine only; cfg.Packs is
// load-time.
func (o *Orchestrator) preparePackDelivery(ctx context.Context, identifier, profileName string, prof config.AgentProfile, backend, wsPath, workerHost string) (context.Context, []string, func(), error) {
	var undo []func()
	cleanup := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if o == nil || o.cfg == nil {
		return ctx, nil, cleanup, nil
	}
	rp, ok := runPack(o.cfg.Packs, prof)
	if !ok {
		return ctx, nil, cleanup, nil
	}
	report := func(msg string) { o.reportPackCleanup(identifier, msg) }
	if skills := runPackSkills(rp, profileName); len(skills) > 0 {
		if packSkillsInlined(rp, backend) {
			if err := checkInlinedSkills(rp, skills); err != nil {
				return ctx, nil, cleanup, err
			}
		} else if wsPath != "" {
			done, err := deliverPackSkills(ctx, wsPath, rp.Short, skills, report)
			undo = append(undo, done)
			if err != nil {
				return ctx, nil, cleanup, err
			}
		}
	}
	d, done, err := preparePackMCP(ctx, rp, backend, wsPath, workerHost, report)
	undo = append(undo, done)
	if err != nil {
		return ctx, nil, cleanup, err
	}
	if len(d.env) > 0 {
		env := agent.RunEnvFrom(ctx)
		env.Vars = append(slices.Clone(env.Vars), d.env...)
		ctx = agent.WithRunEnv(ctx, env)
	}
	return ctx, d.args, cleanup, nil
}

// reportPackCleanup records what a run's pack cleanup could not undo: the
// daemon log, the issue's log and RecentFailures. Worker goroutine.
func (o *Orchestrator) reportPackCleanup(identifier, msg string) {
	slog.Warn("worker: pack cleanup incomplete", "issue_identifier", identifier, "error", msg)
	if o.logBuf != nil {
		o.logBuf.Add(identifier, makeBufLine("WARN", msg))
	}
	o.RecordFailure(FailureRecord{Kind: FailureKindPackDelivery, Identifier: identifier, Source: "pack-cleanup", Message: msg})
}
