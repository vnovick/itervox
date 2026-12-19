package config

// Related work (docs/design/manager.md §3) defaults.
const (
	// DefaultRelatedMaxItems is the most items a run's related-work block
	// lists: a ceiling, not a target.
	DefaultRelatedMaxItems = 5
	// MaxRelatedMaxItems caps related.max_items.
	MaxRelatedMaxItems = 20
	// DefaultRelatedTokenBudget is the most tokens the block may take.
	DefaultRelatedTokenBudget = 400
	// DefaultRelatedMaxAgeDays leaves out terminal issues last active longer
	// ago, unless they are declared links.
	DefaultRelatedMaxAgeDays = 90
	// MaxRelatedMaxAgeDays caps related.max_age_days (100 years), well below
	// the days a time.Duration can hold (about 106751): past that the age
	// limit would wrap into a negative or tiny duration.
	MaxRelatedMaxAgeDays = 36500
)

// RelatedConfig is the related: section (docs/design/manager.md §3): a short
// `## Related work` block in every run, listing the other issues that matter
// to the run's issue (declared links, shared files, text similarity), picked
// without a model call from data Itervox already holds. Titles and links
// only. Load-time config (not in the cfgMu allowlist).
type RelatedConfig struct {
	// Enabled turns the block, the index behind it and the dashboard's
	// Related section on. Default false.
	Enabled bool
	// MaxItems is the most items a block lists (1–20). Default 5.
	MaxItems int
	// TokenBudget is the most tokens the block may take. Default 400.
	TokenBudget int
	// MaxAgeDays leaves out terminal issues last active more than this many
	// days ago, unless they are declared links (1–36500). Default 90.
	MaxAgeDays int
}

// parseRelatedConfig reads the related: section. Non-positive values fall
// back to the defaults; max_items above MaxRelatedMaxItems and max_age_days
// above MaxRelatedMaxAgeDays are capped there.
func parseRelatedConfig(m map[string]any) RelatedConfig {
	return RelatedConfig{
		Enabled:     boolField(m, "enabled", false),
		MaxItems:    min(positiveIntField(m, "max_items", DefaultRelatedMaxItems), MaxRelatedMaxItems),
		TokenBudget: positiveIntField(m, "token_budget", DefaultRelatedTokenBudget),
		MaxAgeDays:  min(positiveIntField(m, "max_age_days", DefaultRelatedMaxAgeDays), MaxRelatedMaxAgeDays),
	}
}
