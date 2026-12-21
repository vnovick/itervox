package config

import (
	"log/slog"
	"os"
	"slices"
	"strings"
)

// Memory defaults (#202).
const (
	// DefaultMemoryTokenBudget is the most tokens a run's `## Memory` block
	// may take.
	DefaultMemoryTokenBudget = 2000
	// DefaultMemoryPromptShareTokens is the most tokens the rules block and
	// the memory block together add to a prompt (the V3 prompt budget):
	// memory gets what the rules leave, up to token_budget. Rules are never
	// cut.
	DefaultMemoryPromptShareTokens = 8000
	// DefaultMemoryEmbeddingsTimeoutMs bounds one embeddings request; past
	// it the selection falls back to BM25.
	DefaultMemoryEmbeddingsTimeoutMs = 2000
	// MaxMemoryEmbeddingsTimeoutMs caps memory.embeddings.timeout_ms: the
	// poll's warm-up runs inside the tracker-poll budget, and an optional
	// embeddings server must never hold a poll near its watchdog.
	MaxMemoryEmbeddingsTimeoutMs = 10_000
)

// Memory search modes (memory.search).
const (
	// MemorySearchBM25 ranks entries with BM25 over their text and tags
	// (pure Go, no setup). The default.
	MemorySearchBM25 = "bm25"
	// MemorySearchHybrid fuses BM25 with embedding similarity (reciprocal
	// rank fusion). Needs memory.embeddings.endpoint; without one it is
	// BM25.
	MemorySearchHybrid = "hybrid"
)

// MemorySearchModes lists the accepted memory.search values.
var MemorySearchModes = []string{MemorySearchBM25, MemorySearchHybrid}

// MemoryConfig is the memory: block (#202): managed memory injected into
// each run. Read once at startup (load-time config, not in the cfgMu
// allowlist); the memory files themselves are read again for every run.
type MemoryConfig struct {
	// Enabled turns the run-time memory block on or off. Off, runs get no
	// memory; the Memory page can still edit the files. Default true.
	Enabled bool
	// TokenBudget is the most tokens the memory block may take. Pinned
	// entries are always included; the rest fill what is left in rank
	// order. Default 2000.
	TokenBudget int
	// PromptShareTokens caps rules plus memory together: the memory budget
	// shrinks by the rules block's size so the two never exceed it (pinned
	// entries excepted). Default 8000.
	PromptShareTokens int
	// Search is how entries are ranked: "bm25" (default) or "hybrid"
	// (BM25 fused with embeddings from Embeddings.Endpoint).
	Search string
	// Embeddings is the optional embeddings server hybrid search uses.
	Embeddings MemoryEmbeddingsConfig
	// Lessons configures the lessons Itervox proposes (#203).
	Lessons LessonsConfig
}

// MemoryEmbeddingsConfig is memory.embeddings: an OpenAI-compatible
// `/v1/embeddings` endpoint (a local Ollama, llama.cpp or LM Studio server,
// for example). Load-time config, not in the cfgMu allowlist. Unused unless
// Endpoint is set and memory.search is "hybrid".
type MemoryEmbeddingsConfig struct {
	// Endpoint is the full embeddings URL, e.g.
	// http://127.0.0.1:11434/v1/embeddings. Empty: no embeddings.
	Endpoint string
	// Model is the model name sent with each request.
	Model string
	// Dimensions, when positive, is sent as the requested vector size
	// (servers that support it shorten their vectors). 0: the model's own.
	Dimensions int
	// TimeoutMs bounds one embeddings request. Default 2000.
	TimeoutMs int
	// APIKey is sent as a bearer token when set; in a settings file only as
	// a $VAR reference (resolved from the environment at load).
	APIKey string
	// APIKeyUnsetVar is the variable api_key names when that variable is
	// not set at load (APIKey is then empty, and an endpoint that needs a
	// key answers 401: memory stays on BM25). Derived, not a setting.
	APIKeyUnsetVar string
}

// HybridSearch reports whether runs rank memory with embeddings: memory is
// on, memory.search is "hybrid" and an endpoint is configured.
func (m MemoryConfig) HybridSearch() bool {
	return m.Enabled && m.HybridConfigured()
}

// HybridConfigured reports whether hybrid search is configured:
// memory.search is "hybrid" and an endpoint is set, memory on or not.
// Related work's text matching fuses embeddings on it
// (docs/design/manager.md §3.2).
func (m MemoryConfig) HybridConfigured() bool {
	return m.Search == MemorySearchHybrid && m.Embeddings.Endpoint != ""
}

// EmbeddingsKeyWarning is why hybrid memory search will likely fall back
// to BM25: memory.embeddings.api_key names an environment variable that is
// not set. "" when hybrid search is off or the key resolved. Logged at load
// and reported by itervox doctor.
func (m MemoryConfig) EmbeddingsKeyWarning() string {
	if !m.HybridSearch() || m.Embeddings.APIKeyUnsetVar == "" {
		return ""
	}
	return "memory.embeddings.api_key names $" + m.Embeddings.APIKeyUnsetVar +
		", which is not set: embeddings requests carry no key, and memory search falls back to BM25 if the server needs one"
}

// parseMemoryConfig reads the memory: block. Zero or negative budgets fall
// back to the defaults (use enabled: false to turn memory off).
func parseMemoryConfig(m map[string]any) MemoryConfig {
	mc := parseMemoryBlock(m)
	if w := mc.EmbeddingsKeyWarning(); w != "" {
		slog.Warn("config: " + w)
	}
	return mc
}

func parseMemoryBlock(m map[string]any) MemoryConfig {
	return MemoryConfig{
		Enabled:           boolField(m, "enabled", true),
		TokenBudget:       positiveIntField(m, "token_budget", DefaultMemoryTokenBudget),
		PromptShareTokens: positiveIntField(m, "prompt_share_tokens", DefaultMemoryPromptShareTokens),
		Search:            parseMemorySearch(m),
		Embeddings:        parseMemoryEmbeddings(nestedMap(m, "embeddings")),
		Lessons:           parseLessonsConfig(nestedMap(m, "lessons")),
	}
}

// parseMemorySearch reads memory.search; an unknown value is BM25 (logged).
func parseMemorySearch(m map[string]any) string {
	v := strings.ToLower(strings.TrimSpace(strField(m, "search", MemorySearchBM25)))
	if !slices.Contains(MemorySearchModes, v) {
		slog.Warn("config: memory.search is not bm25 or hybrid; using bm25", "value", v)
		return MemorySearchBM25
	}
	return v
}

// parseMemoryEmbeddings reads memory.embeddings. A non-positive timeout
// falls back to the default and one above MaxMemoryEmbeddingsTimeoutMs is
// capped there; a negative dimensions value is 0.
func parseMemoryEmbeddings(m map[string]any) MemoryEmbeddingsConfig {
	timeout := positiveIntField(m, "timeout_ms", DefaultMemoryEmbeddingsTimeoutMs)
	if timeout > MaxMemoryEmbeddingsTimeoutMs {
		slog.Warn("config: memory.embeddings.timeout_ms is above its maximum; capped",
			"value", timeout, "max", MaxMemoryEmbeddingsTimeoutMs)
		timeout = MaxMemoryEmbeddingsTimeoutMs
	}
	rawKey := strField(m, "api_key", "")
	unset := ""
	if ref := envVarRe.FindStringSubmatch(rawKey); ref != nil && os.Getenv(ref[1]) == "" {
		unset = ref[1]
	}
	return MemoryEmbeddingsConfig{
		Endpoint:       strings.TrimSpace(strField(m, "endpoint", "")),
		Model:          strings.TrimSpace(strField(m, "model", "")),
		Dimensions:     max(0, intField(m, "dimensions", 0)),
		TimeoutMs:      timeout,
		APIKey:         resolveSecret(rawKey),
		APIKeyUnsetVar: unset,
	}
}

// MemoryBudget is the token budget of a run's memory block once its rules
// block (rulesTokens) has taken its share: TokenBudget, lowered so rules
// plus memory stay within PromptShareTokens, never below zero.
func (m MemoryConfig) MemoryBudget(rulesTokens int) int {
	return max(0, min(m.TokenBudget, m.PromptShareTokens-rulesTokens))
}

// Lesson defaults (#203).
const (
	// DefaultLessonMaxPerIssue is how many lessons one issue may propose
	// within DefaultLessonRateWindowHours.
	DefaultLessonMaxPerIssue = 3
	// DefaultLessonRateWindowHours is the per-issue rate-limit window.
	DefaultLessonRateWindowHours = 24
	// DefaultLessonDraftTokenBudget is the most tokens (input plus output)
	// a lesson-drafting call may use before it is stopped and the template
	// is used instead.
	DefaultLessonDraftTokenBudget = 6000
	// DefaultLessonDraftTimeoutMs bounds a lesson-drafting call.
	DefaultLessonDraftTimeoutMs = 60_000
	// DefaultLessonStaleAfterRuns is how many runs an approved lesson may go
	// unused before the Memory page lists it as not helping.
	DefaultLessonStaleAfterRuns = 20
	// LessonProfileTemplate as memory.lessons.profile drafts every lesson
	// from the template, never calling an agent.
	LessonProfileTemplate = "template"
	// DefaultLessonEnforceThreshold is how many times a lesson must be seen
	// before Itervox suggests enforcing it (#217).
	DefaultLessonEnforceThreshold = 3
	// DefaultLessonRecipeMinFailedRuns is how many failed or stalled runs
	// before a success make it a hard-won success worth a recipe (#217).
	DefaultLessonRecipeMinFailedRuns = 2
	// DefaultLessonRecipeMinTurns is the turn count that makes a successful
	// run a hard-won success worth a recipe (#217).
	DefaultLessonRecipeMinTurns = 40
)

// LessonsConfig is the memory.lessons: block (#203): lessons Itervox
// proposes from corrections and failed-then-succeeded runs. Load-time
// config, not in the cfgMu allowlist.
type LessonsConfig struct {
	// Enabled turns lesson proposals on (they also need memory.enabled).
	// Default true.
	Enabled bool
	// Profile names the agent profile whose backend drafts a lesson's text
	// in a short, budgeted call. Empty: the reviewer profile
	// (agent.reviewer_profile), when one is set. "template", or no profile
	// to use: the lesson is filled in from a template.
	Profile string
	// Scope is the memory file a proposal is written to: "private"
	// (default; the project file when private memory is off) or "project".
	Scope string
	// AutoApprovePrivate / AutoApproveProject make a proposal landing in
	// that scope active at once instead of waiting for review. Both default
	// false; `auto_approve: true` sets both.
	AutoApprovePrivate bool
	AutoApproveProject bool
	// MaxPerIssue / RateWindowHours rate-limit proposals per issue.
	MaxPerIssue     int
	RateWindowHours int
	// DraftTokenBudget / DraftTimeoutMs bound the drafting call: past either
	// the call is stopped and the template is used.
	DraftTokenBudget int
	DraftTimeoutMs   int
	// StaleAfterRuns is how many later runs an approved lesson may go
	// unused before it is listed as not helping.
	StaleAfterRuns int
	// EnforceThreshold is how many times a lesson must be seen (its
	// evidence count) before Itervox suggests the strongest enforcement it
	// can draft (#217). Default 3.
	EnforceThreshold int
	// EnforceIssueState is the tracker state an accepted enforcement
	// suggestion's "Enforce:" issue is created in (#217). Empty: the first
	// backlog state, else the first active state.
	EnforceIssueState string
	// RecipeMinFailedRuns / RecipeMinTurns make a successful run hard-won
	// (#217): at least this many failed or stalled runs before it, or at
	// least this many turns (a steer delivered to it also counts). A
	// hard-won success proposes a recipe lesson. Defaults 2 and 40.
	RecipeMinFailedRuns int
	RecipeMinTurns      int
}

// AutoApprove reports whether a proposal written to scope ("private" or
// "project") is approved at once.
func (l LessonsConfig) AutoApprove(scope string) bool {
	if scope == "project" {
		return l.AutoApproveProject
	}
	return l.AutoApprovePrivate
}

// parseLessonsConfig reads memory.lessons. auto_approve is a bool (both
// scopes) or a map with private / project keys. An unknown scope falls back
// to private; non-positive limits fall back to the defaults.
func parseLessonsConfig(m map[string]any) LessonsConfig {
	l := LessonsConfig{
		Enabled:          boolField(m, "enabled", true),
		Profile:          strField(m, "profile", ""),
		Scope:            strField(m, "scope", "private"),
		MaxPerIssue:      positiveIntField(m, "max_per_issue", DefaultLessonMaxPerIssue),
		RateWindowHours:  positiveIntField(m, "rate_window_hours", DefaultLessonRateWindowHours),
		DraftTokenBudget: positiveIntField(m, "draft_token_budget", DefaultLessonDraftTokenBudget),
		DraftTimeoutMs:   positiveIntField(m, "draft_timeout_ms", DefaultLessonDraftTimeoutMs),
		StaleAfterRuns:   positiveIntField(m, "stale_after_runs", DefaultLessonStaleAfterRuns),
		// #217
		EnforceThreshold:    positiveIntField(m, "enforce_threshold", DefaultLessonEnforceThreshold),
		EnforceIssueState:   strField(m, "enforce_issue_state", ""),
		RecipeMinFailedRuns: positiveIntField(m, "recipe_min_failed_runs", DefaultLessonRecipeMinFailedRuns),
		RecipeMinTurns:      positiveIntField(m, "recipe_min_turns", DefaultLessonRecipeMinTurns),
	}
	if l.Scope != "private" && l.Scope != "project" {
		slog.Warn(`config: memory.lessons.scope is not "private" or "project"; using private`, "value", l.Scope)
		l.Scope = "private"
	}
	if all, ok := m["auto_approve"].(bool); ok {
		l.AutoApprovePrivate = boolField(m, "auto_approve", all)
		l.AutoApproveProject = all
	} else {
		per := nestedMap(m, "auto_approve")
		l.AutoApprovePrivate = boolField(per, "private", false)
		l.AutoApproveProject = boolField(per, "project", false)
	}
	return l
}
