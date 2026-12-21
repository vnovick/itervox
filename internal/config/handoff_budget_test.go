package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestHandoffBudgetBytes (#369): agent.handoff_budget_bytes sets the prior
// handoffs' budget; absent, 0 or negative is the 30 KiB default.
func TestHandoffBudgetBytes(t *testing.T) {
	for _, tc := range []struct {
		extra string
		want  int
	}{
		{"", config.DefaultHandoffBudgetBytes},
		{"agent:\n  handoff_budget_bytes: 65536\n", 65536},
		{"agent:\n  handoff_budget_bytes: 0\n", config.DefaultHandoffBudgetBytes},
		{"agent:\n  handoff_budget_bytes: -5\n", config.DefaultHandoffBudgetBytes},
	} {
		cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
		require.NoError(t, err, tc.extra)
		assert.Equal(t, tc.want, cfg.Agent.HandoffBudgetBytes, tc.extra)
	}
	assert.Equal(t, 30*1024, config.DefaultHandoffBudgetBytes)
}
