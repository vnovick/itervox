package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestPermissionModeConfigRoundtrip: agent.permission_mode parses next to
// the profiles' own, and absent it stays empty (the built-in default,
// bypass for dispatched runs).
func TestPermissionModeConfigRoundtrip(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n"+
			"  permission_mode: sandbox\n"+
			"  profiles:\n"+
			"    loose:\n"+
			"      command: claude\n"+
			"      permission_mode: bypass\n"+
			"    inherits:\n"+
			"      command: claude\n")))
	require.NoError(t, err)
	assert.Equal(t, config.PermissionModeSandbox, cfg.Agent.PermissionMode)
	assert.Equal(t, config.PermissionModeBypass, cfg.Agent.Profiles["loose"].PermissionMode)
	assert.Empty(t, cfg.Agent.Profiles["inherits"].PermissionMode, "unset inherits agent.permission_mode")

	// Absent.
	cfg, err = config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  profiles:\n    plain:\n      command: claude\n")))
	require.NoError(t, err)
	assert.Empty(t, cfg.Agent.PermissionMode, "absent: empty, the built-in default")
	assert.Equal(t, config.PermissionModeBypass, config.ResolvePermissionMode(cfg.Agent.Profiles["plain"].PermissionMode, cfg.Agent.PermissionMode))
}

// TestPermissionModeConfigRejectsBadValues: an unknown agent.permission_mode
// is a load error (falling back to bypass would run every unprofiled issue
// less confined than asked), while a profile's unknown value still loads
// (fail-soft, as before).
func TestPermissionModeConfigRejectsBadValues(t *testing.T) {
	_, err := config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  permission_mode: sandboxed\n")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent.permission_mode")

	_, err = config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  profiles:\n    p:\n      command: claude\n      permission_mode: sandbx\n")))
	require.NoError(t, err)
}

// TestResolvePermissionModeOrder: a profile's own mode wins, else
// agent.permission_mode, else bypass; an unknown profile value resolves as
// if it were empty.
func TestResolvePermissionModeOrder(t *testing.T) {
	for name, tc := range map[string]struct{ profile, def, want string }{
		"profile wins over default":   {"bypass", "sandbox", "bypass"},
		"profile sandbox":             {"sandbox", "", "sandbox"},
		"empty profile takes default": {"", "sandbox", "sandbox"},
		"both empty: built-in":        {"", "", "bypass"},
		"unknown profile: default":    {"sandbx", "sandbox", "sandbox"},
		"unknown profile, no default": {"sandbx", "", "bypass"},
		"whitespace trimmed":          {" sandbox ", "", "sandbox"},
	} {
		assert.Equal(t, tc.want, config.ResolvePermissionMode(tc.profile, tc.def), name)
	}
}
