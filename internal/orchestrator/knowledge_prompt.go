package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/tracker"
)

// The project brief in a run's prompt: the approved brief read at dispatch
// (startRun, a digest component) and the goal chain the worker reads before
// its first prompt, as one delimited untrusted-data block (knowledge.go has
// the refresh side).

// knowledgeBriefFor is the approved brief of slug as a prompt carries it
// (knowledge.PromptBrief), "" when the feature is off or there is none.
func knowledgeBriefFor(cfg *config.Config, slug string) (string, error) {
	if cfg == nil || !cfg.Knowledge.Enabled || !knowledge.ValidSlug(slug) {
		return "", nil
	}
	brief, err := knowledge.Store{WorkflowPath: cfg.WorkflowPath}.Brief(slug)
	if err != nil || brief == "" {
		return "", err
	}
	return knowledge.PromptBrief(brief), nil
}

// resolveRunKnowledge reads the brief a dispatch carries. Event loop
// (startRun): a bounded local file read, like the rules and memory files.
func (o *Orchestrator) resolveRunKnowledge(entry *RunEntry) string {
	if o == nil || entry == nil {
		return ""
	}
	brief, err := knowledgeBriefFor(o.cfg, entry.Issue.ProjectSlug)
	if err != nil {
		slog.Warn("orchestrator: project brief ignored", "issue_identifier", entry.Issue.Identifier,
			"project", entry.Issue.ProjectSlug, "error", err)
	}
	return brief
}

// runProjectContext builds a worker run's project context block: the brief
// the run was dispatched with plus the issue's goal chain, read through the
// cache. Worker goroutine only (tracker reads, bounded).
func (o *Orchestrator) runProjectContext(ctx context.Context, issue domain.Issue) knowledge.Block {
	if !o.knowledgeOn() {
		return knowledge.Block{}
	}
	var brief string
	if h := runFrom(ctx); h != nil {
		brief = h.knowledgeBrief
	} else {
		brief, _ = knowledgeBriefFor(o.cfg, issue.ProjectSlug)
	}
	var links []domain.GoalLink
	if reader := o.knowledgeReader(); reader != nil {
		now := time.Now()
		gc, ok := o.knowledgeCache.chain(issue.ID, now)
		if !ok {
			rctx, cancel := context.WithTimeout(ctx, knowledgeTrackerReadTimeout)
			var err error
			gc, err = reader.FetchGoalChain(rctx, issue.ID)
			cancel()
			if err != nil {
				if !errors.Is(err, tracker.ErrProjectContextUnsupported) {
					slog.Warn("worker: goal chain read failed", "issue_identifier", issue.Identifier, "error", logging.RedactString(err.Error()))
				}
				gc = domain.GoalChain{}
			} else {
				o.knowledgeCache.putChain(issue.ID, gc, now)
			}
		}
		slug := cmp.Or(gc.ProjectSlug, issue.ProjectSlug)
		var pcp *domain.ProjectContext
		if pc, ok := o.knowledgeCache.project(slug, now, time.Duration(o.cfg.Knowledge.RefreshIntervalHours)*time.Hour); ok {
			pcp = &pc
		} else if knowledge.ValidSlug(slug) {
			rctx, cancel := context.WithTimeout(ctx, knowledgeTrackerReadTimeout)
			pc, err := reader.FetchProjectContext(rctx, slug)
			cancel()
			switch {
			case err == nil:
				pc.Slug = slug
				o.knowledgeCache.putProject(pc, now)
				pcp = &pc
			case !errors.Is(err, tracker.ErrProjectContextUnsupported):
				// The goal chain goes out without the project's initiatives
				// and project entry: say so, in the log and in the
				// operator-visible failure ring (not the brief's refresh
				// status, which reports refreshes).
				msg := logging.RedactString(err.Error())
				slog.Warn("worker: project context read failed", "issue_identifier", issue.Identifier,
					"project", slug, "error", msg)
				o.RecordFailure(FailureRecord{
					Kind: FailureKindTrackerPoll, Source: "knowledge", Identifier: issue.Identifier,
					Message: fmt.Sprintf("project context read for %s failed; the goal chain has no initiatives or project: %s", slug, msg),
				})
			}
		}
		links = knowledge.GoalLinks(gc, pcp)
	}
	return knowledge.PromptBlock(brief, links, o.cfg.Knowledge.TokenBudget)
}

// projectBindings is the Liquid `project` object: always bound (strict
// variables), empty strings when the run has no project context.
func projectBindings(slug string, b knowledge.Block) map[string]any {
	return map[string]any{"slug": slug, "context": b.Text, "brief": b.Brief, "goal_chain": b.GoalChain}
}

// projectPlacedByTemplates reports whether one of a run's templates prints
// the `project` binding itself (the run's base template, its profile's
// SOUL.md / INSTRUCTIONS.md / prompt, the automation's instructions), in
// which case the automatic block is left out — the way `{{ rules }}`
// suppresses the rules block.
func projectPlacedByTemplates(template string, profile config.AgentProfile, automation *AutomationDispatch) bool {
	templates := []string{template, profile.Soul, profile.Instructions, profile.Prompt}
	if automation != nil {
		templates = append(templates, automation.Instructions)
	}
	return knowledge.TemplatePlacesProject(templates...)
}
