package orchestrator

import (
	"context"
	"log/slog"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
)

// PlannerContext is the project context a planner prompt carries
// (internal/issueplan), chosen the way a worker run of the issue would
// get it: the project context block (the approved brief and the issue's
// goal chain), the memory selection and the issue's playbook. Each part is
// "" when its feature is off or has nothing for the issue.
type PlannerContext struct {
	Project  string
	Memory   string
	Playbook string
	// MemoryIDs are the memory entries in Memory. The planner is not a run,
	// so their use is not recorded.
	MemoryIDs []string
}

// PlannerContextFor builds issue's PlannerContext for a planner run of
// profile, with rulesBlock the planner's own `## Rules` block (memory gets
// what the rules leave of the shared prompt budget). It reads the tracker
// (goal chain, through the knowledge cache) and local files, so it runs on
// the caller's goroutine, never the event loop; the playbook override is
// read from Snapshot().
func (o *Orchestrator) PlannerContextFor(ctx context.Context, issue domain.Issue, profile, rulesBlock string) PlannerContext {
	if o == nil || o.cfg == nil {
		return PlannerContext{}
	}
	var pc PlannerContext
	pc.Project = o.runProjectContext(ctx, issue).Text
	if o.cfg.Memory.Enabled {
		budget := o.cfg.Memory.MemoryBudget(memory.ApproxTokens(rulesBlock))
		sel, errs := memory.Resolve(o.cfg.WorkflowPath, memoryTarget(profile, issue), budget, o.memorySemantic.Lookup())
		for _, e := range errs {
			slog.Warn("planner: memory file ignored", "issue_identifier", issue.Identifier,
				"scope", e.Scope, "path", e.Path, "error", e.Message)
		}
		pc.Memory, pc.MemoryIDs = memoryPromptBlock(sel), sel.IDs()
	}
	override := o.Snapshot().PlaybookOverrides[issue.Identifier]
	choice, errs := resolvePlaybookFor(o.cfg, issue, override)
	for _, e := range errs {
		slog.Warn("planner: playbook ignored", "issue_identifier", issue.Identifier, "path", e.Path, "error", e.Message)
	}
	pc.Playbook = choice.Playbook.Block()
	return pc
}
