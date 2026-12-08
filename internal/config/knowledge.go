package config

import "strings"

// Project knowledge (the project brief) defaults.
const (
	// DefaultKnowledgeTokenBudget is the most tokens a run's project context
	// block (goal chain + approved brief) may take.
	DefaultKnowledgeTokenBudget = 1500
	// DefaultKnowledgeRefreshIntervalHours is how often a project's sources
	// are re-read and compared with its brief.
	DefaultKnowledgeRefreshIntervalHours = 24
	// DefaultKnowledgeDraftTokenBudget bounds a brief-drafting call.
	DefaultKnowledgeDraftTokenBudget = 12000
	// DefaultKnowledgeDraftTimeoutMs bounds a brief-drafting call.
	DefaultKnowledgeDraftTimeoutMs = 120_000
	// KnowledgeDraftProfileTemplate as knowledge.draft_profile drafts every
	// brief from the deterministic template, never calling an agent.
	KnowledgeDraftProfileTemplate = "template"
)

// KnowledgeConfig is the knowledge: section (the project brief): a
// per-project brief compiled from the tracker's project overview, documents,
// initiatives and milestones, approved by a person, plus each issue's goal
// chain, given to runs as an untrusted-data block. Load-time config (not in
// the cfgMu allowlist); the brief files are read again for every run.
type KnowledgeConfig struct {
	// Enabled turns the feature on: tracker reads, drafting proposals and
	// the run-time block. Default false (it spends tracker requests and
	// drafting tokens, and adds tracker text to prompts).
	Enabled bool
	// TokenBudget is the most tokens the run-time block may take. Default
	// 1500.
	TokenBudget int
	// RefreshIntervalHours is how often each project's sources are re-read
	// (and at most how often it is drafted). Default 24.
	RefreshIntervalHours int
	// AutoApproveTemplate writes a brief drafted by the deterministic
	// template without an approval step. An agent-drafted brief always
	// waits. Default false.
	AutoApproveTemplate bool
	// DraftProfile names the profile whose backend drafts a brief in a
	// short, budgeted, sandboxed call. Empty: agent.reviewer_profile when
	// set; "template" or no usable profile: the deterministic template.
	DraftProfile string
	// DraftTokenBudget / DraftTimeoutMs bound the drafting call; past either
	// the template is used.
	DraftTokenBudget int
	DraftTimeoutMs   int
}

// parseKnowledgeConfig reads the knowledge: section.
func parseKnowledgeConfig(m map[string]any) KnowledgeConfig {
	return KnowledgeConfig{
		Enabled:              boolField(m, "enabled", false),
		TokenBudget:          positiveIntField(m, "token_budget", DefaultKnowledgeTokenBudget),
		RefreshIntervalHours: positiveIntField(m, "refresh_interval_hours", DefaultKnowledgeRefreshIntervalHours),
		AutoApproveTemplate:  boolField(m, "auto_approve_template", false),
		DraftProfile:         strings.TrimSpace(strField(m, "draft_profile", "")),
		DraftTokenBudget:     positiveIntField(m, "draft_token_budget", DefaultKnowledgeDraftTokenBudget),
		DraftTimeoutMs:       positiveIntField(m, "draft_timeout_ms", DefaultKnowledgeDraftTimeoutMs),
	}
}
