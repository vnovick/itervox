package config_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestMemoryConfigRoundTrip (#202): the memory: block parses its keys;
// absent, memory is on with a 2000-token budget inside an 8000-token
// rules-plus-memory share, and non-positive budgets fall back to those.
func TestMemoryConfigRoundTrip(t *testing.T) {
	lessons := defaultLessons()
	emb := config.MemoryEmbeddingsConfig{TimeoutMs: config.DefaultMemoryEmbeddingsTimeoutMs}
	cases := []struct {
		name  string
		extra string
		want  config.MemoryConfig
	}{
		{"absent uses defaults", "", config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000, Search: "bm25", Embeddings: emb, Lessons: lessons}},
		{"all set", "memory:\n  enabled: false\n  token_budget: 500\n  prompt_share_tokens: 3000\n",
			config.MemoryConfig{Enabled: false, TokenBudget: 500, PromptShareTokens: 3000, Search: "bm25", Embeddings: emb, Lessons: lessons}},
		{"non-positive falls back", "memory:\n  token_budget: 0\n  prompt_share_tokens: -1\n",
			config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000, Search: "bm25", Embeddings: emb, Lessons: lessons}},
		{"hybrid search with embeddings", "memory:\n  search: Hybrid\n  embeddings:\n    endpoint: http://127.0.0.1:11434/v1/embeddings\n    model: nomic\n    dimensions: 256\n    timeout_ms: 500\n    api_key: $ITERVOX_TEST_EMBED_KEY\n",
			config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000, Search: "hybrid", Embeddings: config.MemoryEmbeddingsConfig{
				Endpoint: "http://127.0.0.1:11434/v1/embeddings", Model: "nomic", Dimensions: 256, TimeoutMs: 500, APIKey: "k-from-env"}, Lessons: lessons}},
		{"unknown search and bad numbers fall back", "memory:\n  search: vector\n  embeddings:\n    dimensions: -3\n    timeout_ms: 0\n",
			config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000, Search: "bm25", Embeddings: emb, Lessons: lessons}},
		{"timeout above the maximum is capped", "memory:\n  embeddings:\n    timeout_ms: 600000\n",
			config.MemoryConfig{Enabled: true, TokenBudget: 2000, PromptShareTokens: 8000, Search: "bm25",
				Embeddings: config.MemoryEmbeddingsConfig{TimeoutMs: config.MaxMemoryEmbeddingsTimeoutMs}, Lessons: lessons}},
	}
	require.Error(t, config.ValidateSettingValue("memory.embeddings.timeout_ms", float64(config.MaxMemoryEmbeddingsTimeoutMs+1)),
		"the settings page refuses a timeout above the maximum")
	require.NoError(t, config.ValidateSettingValue("memory.embeddings.timeout_ms", float64(config.MaxMemoryEmbeddingsTimeoutMs)))
	t.Setenv("ITERVOX_TEST_EMBED_KEY", "k-from-env")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Memory)
		})
	}
	m := config.MemoryConfig{TokenBudget: 2000, PromptShareTokens: 8000}
	assert.Equal(t, 2000, m.MemoryBudget(100))
	assert.Equal(t, 500, m.MemoryBudget(7500), "rules take their share first")
	assert.Equal(t, 0, m.MemoryBudget(9000))

	hy := config.MemoryConfig{Enabled: true, Search: "hybrid", Embeddings: config.MemoryEmbeddingsConfig{Endpoint: "http://x"}}
	assert.True(t, hy.HybridSearch())
	noEndpoint := hy
	noEndpoint.Embeddings.Endpoint = ""
	assert.False(t, noEndpoint.HybridSearch(), "hybrid without an endpoint is BM25")
	off := hy
	off.Enabled = false
	assert.False(t, off.HybridSearch())
	assert.True(t, off.HybridConfigured(), "related work's embeddings do not need memory on")
	bm := hy
	bm.Search = "bm25"
	assert.False(t, bm.HybridSearch(), "an endpoint alone does not turn embeddings on")
	assert.False(t, bm.HybridConfigured())
	assert.False(t, noEndpoint.HybridConfigured())
}

// TestMemorySettingsLayered (memory search): memory is a layered section, so
// .itervox/settings.jsonc sets memory.search and memory.embeddings over the
// front matter, and an inline embeddings api_key is refused there.
func TestMemorySettingsLayered(t *testing.T) {
	path := workflowWithContent(t, minimal("memory:\n  token_budget: 700\n"))
	settings := filepath.Join(filepath.Dir(path), ".itervox", "settings.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(settings), 0o755))
	require.NoError(t, os.WriteFile(settings, []byte(`{"memory": {"search": "hybrid", "embeddings": {"endpoint": "http://127.0.0.1:1/v1/embeddings", "model": "m"}}}`), 0o644))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	assert.Equal(t, 700, cfg.Memory.TokenBudget)
	assert.Equal(t, "hybrid", cfg.Memory.Search)
	assert.Equal(t, "http://127.0.0.1:1/v1/embeddings", cfg.Memory.Embeddings.Endpoint)
	assert.True(t, cfg.Memory.HybridSearch())
	assert.Error(t, config.ValidateSettingValue("memory.embeddings.api_key", "sk-inline"))
	assert.NoError(t, config.ValidateSettingValue("memory.embeddings.api_key", "$EMBED_KEY"))
	assert.Error(t, config.ValidateSettingValue("memory.search", "vector"))
}

func defaultLessons() config.LessonsConfig {
	return config.LessonsConfig{
		Enabled: true, Scope: "private", MaxPerIssue: 3, RateWindowHours: 24,
		DraftTokenBudget: 6000, DraftTimeoutMs: 60000, StaleAfterRuns: 20,
		EnforceThreshold: 3, RecipeMinFailedRuns: 2, RecipeMinTurns: 40,
	}
}

// TestMemoryLessonsConfigRoundTrip (#203): memory.lessons parses its keys;
// absent, lessons are on, drafted by the reviewer profile (profile ""),
// proposed into the private file and never auto-approved; auto_approve is a
// bool for both scopes or a per-scope map; an unknown scope and
// non-positive limits fall back to the defaults.
func TestMemoryLessonsConfigRoundTrip(t *testing.T) {
	cases := []struct {
		name  string
		extra string
		want  func(*config.LessonsConfig)
	}{
		{"absent uses defaults", "", func(*config.LessonsConfig) {}},
		{"all set", "memory:\n  lessons:\n    enabled: false\n    profile: template\n    scope: project\n    auto_approve: true\n" +
			"    max_per_issue: 5\n    rate_window_hours: 2\n    draft_token_budget: 900\n    draft_timeout_ms: 5000\n    stale_after_runs: 7\n",
			func(l *config.LessonsConfig) {
				*l = config.LessonsConfig{Enabled: false, Profile: "template", Scope: "project", AutoApprovePrivate: true, AutoApproveProject: true,
					MaxPerIssue: 5, RateWindowHours: 2, DraftTokenBudget: 900, DraftTimeoutMs: 5000, StaleAfterRuns: 7,
					EnforceThreshold: 3, RecipeMinFailedRuns: 2, RecipeMinTurns: 40}
			}},
		// #217: the enforcement and recipe keys.
		{"round 2 keys", "memory:\n  lessons:\n    enforce_threshold: 5\n    enforce_issue_state: Backlog\n" +
			"    recipe_min_failed_runs: 3\n    recipe_min_turns: 25\n",
			func(l *config.LessonsConfig) {
				l.EnforceThreshold, l.EnforceIssueState, l.RecipeMinFailedRuns, l.RecipeMinTurns = 5, "Backlog", 3, 25
			}},
		{"round 2 bad values fall back", "memory:\n  lessons:\n    enforce_threshold: 0\n    recipe_min_turns: -1\n",
			func(*config.LessonsConfig) {}},
		{"per-scope auto_approve", "memory:\n  lessons:\n    auto_approve:\n      project: true\n",
			func(l *config.LessonsConfig) { l.AutoApproveProject = true }},
		{"bad values fall back", "memory:\n  lessons:\n    scope: team\n    max_per_issue: 0\n    draft_token_budget: -5\n",
			func(*config.LessonsConfig) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
			require.NoError(t, err)
			want := defaultLessons()
			tc.want(&want)
			assert.Equal(t, want, cfg.Memory.Lessons)
		})
	}
	l := config.LessonsConfig{AutoApproveProject: true}
	assert.True(t, l.AutoApprove("project"))
	assert.False(t, l.AutoApprove("private"))
}

// TestMemoryEmbeddingsUnsetKeyWarnsAtLoad: an embeddings api_key naming an
// unset environment variable still loads (no key: the requests carry none
// and hybrid search falls back to BM25), but the load warns once and
// EmbeddingsKeyWarning (what itervox doctor reports) names the variable.
// With memory.search bm25 the key is unused: no warning. An unknown
// memory.lessons.scope warns too and uses private.
func TestMemoryEmbeddingsUnsetKeyWarnsAtLoad(t *testing.T) {
	t.Setenv("ITERVOX_TEST_UNSET_EMBED_KEY", "")
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	block := "memory:\n  search: %s\n  lessons:\n    scope: %s\n  embeddings:\n    endpoint: http://127.0.0.1:1/v1/embeddings\n    api_key: $ITERVOX_TEST_UNSET_EMBED_KEY\n"
	cfg, err := config.Load(workflowWithContent(t, minimal(fmt.Sprintf(block, "hybrid", "projects"))))
	require.NoError(t, err)
	assert.Empty(t, cfg.Memory.Embeddings.APIKey)
	assert.Equal(t, "ITERVOX_TEST_UNSET_EMBED_KEY", cfg.Memory.Embeddings.APIKeyUnsetVar)
	assert.Contains(t, cfg.Memory.EmbeddingsKeyWarning(), "$ITERVOX_TEST_UNSET_EMBED_KEY")
	assert.Equal(t, 1, strings.Count(buf.String(), "ITERVOX_TEST_UNSET_EMBED_KEY"), "warned once at load: %s", buf.String())
	assert.Equal(t, "private", cfg.Memory.Lessons.Scope)
	assert.Contains(t, buf.String(), "memory.lessons.scope")

	buf.Reset()
	cfg, err = config.Load(workflowWithContent(t, minimal(fmt.Sprintf(block, "bm25", "project"))))
	require.NoError(t, err)
	assert.Empty(t, cfg.Memory.EmbeddingsKeyWarning(), "bm25 never uses the key")
	assert.NotContains(t, buf.String(), "ITERVOX_TEST_UNSET_EMBED_KEY")
	assert.NotContains(t, buf.String(), "memory.lessons.scope")

	t.Setenv("ITERVOX_TEST_UNSET_EMBED_KEY", "k")
	cfg, err = config.Load(workflowWithContent(t, minimal(fmt.Sprintf(block, "hybrid", "project"))))
	require.NoError(t, err)
	assert.Empty(t, cfg.Memory.EmbeddingsKeyWarning(), "a set variable resolves")
	assert.Equal(t, "k", cfg.Memory.Embeddings.APIKey)
}
