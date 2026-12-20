package orchestrator

import (
	"cmp"
	"maps"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/prompt"
	"github.com/vnovick/itervox/internal/rules"
)

// profileTailInput is what profilePromptTail needs, already snapshotted by
// the caller (runWorker reads cfg under cfgMu before the turn loop).
type profileTailInput struct {
	Rules  rules.Set
	Memory memory.Selection
	// Playbook is the run's `## Playbook` block (#218), "" for none.
	Playbook string
	// TaskInstructions is the run's `## Task instructions` block (#251),
	// "" for none.
	TaskInstructions string
	// Skills is the run's `## Skills` block (packs §5.2, a pack profile on
	// a backend its pack lists as inlined), "" for none.
	Skills        string
	Template      string // the run's base template (WORKFLOW.md body or reviewer_prompt)
	ProfileName   string
	Profiles      map[string]config.AgentProfile
	Automation    *AutomationDispatch
	Issue         domain.Issue
	Attempt       *int
	RunVars       map[string]any
	ActionContext string
	Backend       string
}

// runBaseTemplate is the template a run of profile renders first:
// agent.reviewer_prompt for a reviewer (a configured reviewer profile, or a
// run dispatched as one) when one is set, else the WORKFLOW.md body. The
// worker, the run's prompt digest (profilePromptComponents) and the Rules
// page's preview (RunTemplates) share it. Callers hold cfgMu (the reviewer
// chain is runtime-mutable) or own cfg.
func runBaseTemplate(cfg *config.Config, profile string, reviewerRun bool) string {
	if (reviewerRun || isReviewerProfile(cfg, profile)) && cfg.Agent.ReviewerPrompt != "" {
		return cfg.Agent.ReviewerPrompt
	}
	return cfg.PromptTemplate
}

// RunTemplates are the templates a run of profileName (prof) renders,
// automation instructions aside: its base template (runBaseTemplate) and
// the profile's SOUL.md, INSTRUCTIONS.md and prompt. The Rules page asks
// them whether a run places the rules itself. The caller owns cfg; a
// running daemon's configuration goes through RunTemplatesFor.
func RunTemplates(cfg *config.Config, profileName string, prof config.AgentProfile) []string {
	return runTemplates(runBaseTemplate(cfg, profileName, false), prof, nil)
}

// RunTemplatesFor is RunTemplates over the daemon's configuration, read
// under cfgMu: safe from any goroutine.
func (o *Orchestrator) RunTemplatesFor(profileName string, prof config.AgentProfile) []string {
	o.cfgMu.RLock()
	defer o.cfgMu.RUnlock()
	return RunTemplates(o.cfg, profileName, prof)
}

// runTemplates are a run's templates that may print a binding themselves
// ({{ rules }}, {{ project }}, {{ related }}) and so leave out its
// automatic block: the run's base template, its profile's SOUL.md,
// INSTRUCTIONS.md and prompt, and the automation's instructions. One list
// for the three blocks, so they never disagree on where a template can
// place them.
func runTemplates(template string, profile config.AgentProfile, automation *AutomationDispatch) []string {
	templates := []string{template, profile.Soul, profile.Instructions, profile.Prompt}
	if automation != nil {
		templates = append(templates, automation.Instructions)
	}
	return templates
}

// profilePromptTail renders the profile-dependent tail of a worker prompt,
// each block preceded by a blank line: the #157 `## Rules` block (unless one
// of the run's templates places the rules itself), the #202 `## Memory`
// block, the profile's SOUL.md and
// INSTRUCTIONS.md, the #218 `## Playbook` block, the #251 `## Task
// instructions` block, the automation's
// instructions, the daemon action notice and the sub-agent roster. runWorker and ComposeEvalPrompt (#189) share it,
// so a live eval judges the prompt a dispatched worker actually receives.
func profilePromptTail(in profileTailInput) string {
	var b strings.Builder
	add := func(block string) {
		if block != "" {
			b.WriteString("\n\n")
			b.WriteString(block)
		}
	}
	// #157: the rules block, ahead of SOUL.md and INSTRUCTIONS.md, unless
	// one of the run's templates places the rules itself.
	var profile config.AgentProfile
	if in.ProfileName != "" {
		profile = in.Profiles[in.ProfileName]
	}
	add(rulesPromptBlock(in.Rules, runTemplates(in.Template, profile, in.Automation)...))
	// #202: the memory block, after the rules and ahead of SOUL.md.
	add(memoryPromptBlock(in.Memory))

	// Append the active profile's prompt (role context) whenever a named
	// profile is selected. The pre-removal `agent_mode == "teams"` gate
	// has been deleted (agent_mode is gone — see CHANGELOG); the
	// subagent roster context below also injects unconditionally so
	// multi-profile setups always tell the agent who its peers are.
	if in.ProfileName != "" {
		if profile, ok := in.Profiles[in.ProfileName]; ok {
			for _, block := range renderProfilePromptBlocks(profile, in.Issue, in.Attempt, in.RunVars) {
				add(block)
			}
		}
	}
	// #218: the task-type playbook, right after INSTRUCTIONS.md.
	add(in.Playbook)
	// #251: a New task's custom instructions, right after the playbook.
	add(in.TaskInstructions)
	// Packs §5.2: an inlined pack's skills, after the task instructions.
	add(in.Skills)
	if in.Automation != nil && in.Automation.Instructions != "" {
		bindings := automationTriggerBindings(in.Automation)
		maps.Copy(bindings, in.RunVars)
		add(prompt.RenderPromptOverlay(in.Automation.Instructions, in.Issue, in.Attempt, bindings))
	}
	add(in.ActionContext)
	// Sub-agent roster context whenever the inventory has more than one
	// profile — gives the active backend the names + descriptions of peer
	// agents it can spawn via its delegation tool. `buildSubAgentContext`
	// returns "" when there's nothing to say, so single-profile setups see
	// no change.
	add(buildSubAgentContext(in.Profiles, in.ProfileName, in.Backend))
	return b.String()
}

// EvalPromptInput describes one offline run for ComposeEvalPrompt.
type EvalPromptInput struct {
	// Config is the loaded WORKFLOW.md whose profiles, prompt template and
	// rules layers the run uses.
	Config *config.Config
	// ProfileName names the profile under evaluation (must exist in Config).
	ProfileName string
	// Backend is the backend the run targets ("claude" when empty); it scopes
	// the rules and names the sub-agent tool.
	Backend string
	// Issue is the scenario's issue, comments included.
	Issue domain.Issue
	// Automation, when non-nil, is the automation dispatch the run stands
	// in for: its instructions and trigger bindings render as they would for
	// a real automation run, and it narrows the profile's allowed actions.
	Automation *AutomationDispatch
	// StartedAt stamps the run's handoff path; zero means now.
	StartedAt time.Time
}

// EvalPrompt is a composed prompt plus the rule set and memory it embeds.
type EvalPrompt struct {
	Text  string
	Rules rules.Set
	// Memory is the memory selection the prompt carries (#202): what a
	// dispatched run of the profile on the scenario's issue would get.
	Memory memory.Selection
	// Digest is the prompt version a dispatched run of the profile under
	// the same config gets (#186): the same digest function over SOUL.md,
	// INSTRUCTIONS.md, the resolved rules, the memory (#202) and the prompt
	// template, so an
	// eval result names the version the Prompt versions section shows (#201).
	Digest string
}

// ComposeEvalPrompt renders the first-turn prompt a fresh local dispatch of
// in.ProfileName would receive (#189): the WORKFLOW.md body, the operator
// reply envelope, the run context, the evidence block, and the shared
// profilePromptTail (rules, memory, SOUL.md, INSTRUCTIONS.md, automation instructions,
// action notice, sub-agent roster). It runs no worker, touches no tracker
// and needs no Orchestrator; the eval live mode calls it so it judges the
// prompt the daemon would send rather than a hand-maintained copy.
//
// Sections that depend on a real workspace or tracker (prior handoffs, the
// open-PR context, stacked-PR and review-diff blocks) are omitted: the
// eval's sandbox supplies that state through its tool shims instead.
func ComposeEvalPrompt(in EvalPromptInput) (EvalPrompt, error) {
	cfg := in.Config
	if cfg == nil {
		cfg = &config.Config{}
	}
	profiles := cfg.Agent.Profiles
	profile := profiles[in.ProfileName]
	backend := cmp.Or(in.Backend, "claude")
	started := in.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	runTimestamp := handoffRunTimestamp(started)
	runHandoffRelPath := handoffPathFor(runTimestamp, in.ProfileName)
	// #218: the playbook a dispatched worker run of this profile would get
	// (no operator override: an eval has no issue history).
	var pb playbook.Choice
	if playbookApplies("", isReviewerProfile(cfg, in.ProfileName), in.Automation != nil) {
		pb, _ = resolvePlaybookFor(cfg, in.Issue, "")
	}
	evidencePath, evidenceBlock := "", ""
	verifyChecks := profile.Verify
	if in.Automation != nil || isReviewerProfile(cfg, in.ProfileName) {
		verifyChecks = nil
	}
	if required := runEvidenceChecks(profile.RequireEvidence, pb); len(required) > 0 || len(verifyChecks) > 0 {
		evidencePath = evidenceRelPathFor(in.ProfileName)
		evidenceBlock = buildRunEvidenceBlock(required, verifyChecks, evidencePath)
	}
	runVars := runBindings(runTimestamp, runHandoffRelPath, cfg.Workspace.BaseBranch, evidencePath, nil)
	ruleSet := resolveRulesFor(cfg, in.ProfileName, backend)
	runVars["rules"] = ruleSet.Binding()
	memSel, _ := resolveMemoryFor(cfg, in.ProfileName, in.Issue, ruleSet, nil)
	// The project brief a dispatched run of the scenario's project gets (no
	// goal chain: an eval reads no tracker).
	brief, _ := knowledgeBriefFor(cfg, in.Issue.ProjectSlug)
	var projectCtx knowledge.Block
	if brief != "" {
		projectCtx = knowledge.PromptBlock(brief, nil, cfg.Knowledge.TokenBudget)
	}
	runVars["project"] = projectBindings(in.Issue.ProjectSlug, projectCtx)

	rendered, err := prompt.RenderWith(cfg.PromptTemplate, in.Issue, nil, runVars)
	if err != nil {
		return EvalPrompt{}, err
	}
	if projectCtx.Text != "" && !projectPlacedByTemplates(cfg.PromptTemplate, profile, in.Automation) {
		rendered += "\n\n" + projectCtx.Text
	}
	rendered += "\n\n" + operatorReplyEnvelope
	rendered += "\n\n" + buildRunContextBlock(runTimestamp, runHandoffRelPath)
	if evidenceBlock != "" {
		rendered += "\n\n" + evidenceBlock
	}
	moveState := ""
	if in.Automation != nil && in.Automation.Trigger.Type == config.AutomationTriggerBlockersResolved {
		moveState = strings.TrimSpace(in.Automation.MoveToState)
	}
	actions := filterAllowedActionsForAutomation(profile.AllowedActions, in.Automation)
	rendered += profilePromptTail(profileTailInput{
		Rules:       ruleSet,
		Memory:      memSel,
		Playbook:    pb.Playbook.Block(),
		Skills:      packSkillsBlock(cfg.Packs, in.ProfileName, profile, backend),
		Template:    cfg.PromptTemplate,
		ProfileName: in.ProfileName,
		Profiles:    profiles,
		Automation:  in.Automation,
		Issue:       in.Issue,
		RunVars:     runVars,
		ActionContext: buildAgentActionContext(actions, agentactions.Scope{
			CreateIssueState:  strings.TrimSpace(profile.CreateIssueState),
			CreateIssueLabels: config.NormalizeCreateIssueLabels(profile.CreateIssueLabels),
			MoveIssueState:    moveState,
		}, false),
		Backend: backend,
	})
	pc := profilePromptComponents(cfg, in.ProfileName, backend, false, ruleSet, memSel, pb.Playbook.Block())
	pc.knowledge = brief
	digest, _ := pc.digest()
	return EvalPrompt{Text: rendered, Rules: ruleSet, Memory: memSel, Digest: digest}, nil
}
