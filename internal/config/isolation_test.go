package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestIsolationConfigRoundtrip is #258's config-field acceptance: agent.isolation
// and the profile keys isolation, isolation_extra_write and
// isolation_extra_deny parse (~ expanded), and default to none / inherit /
// empty when absent.
func TestIsolationConfigRoundtrip(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	// Absolute on every OS (a bare /opt/cache is not absolute on Windows).
	cache := filepath.Join(t.TempDir(), "cache")
	secrets := filepath.Join(t.TempDir(), "secrets")
	path := workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n"+
			"  isolation: process\n"+
			"  profiles:\n"+
			"    boxed:\n"+
			"      command: claude\n"+
			"      isolation: process\n"+
			"      isolation_extra_write:\n"+
			"        - ~/.npm\n"+
			"        - "+cache+"\n"+
			"      isolation_extra_deny:\n"+
			"        - "+secrets+"\n"+
			"    open:\n"+
			"      command: claude\n"+
			"      isolation: none\n"+
			"    inherits:\n"+
			"      command: claude\n"+
			worktreeMode))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	assert.Equal(t, config.IsolationProcess, cfg.Agent.Isolation)
	boxed := cfg.Agent.Profiles["boxed"]
	assert.Equal(t, config.IsolationProcess, boxed.Isolation)
	assert.Equal(t, []string{filepath.Join(home, ".npm"), cache}, boxed.IsolationExtraWrite)
	assert.Equal(t, []string{secrets}, boxed.IsolationExtraDeny)
	assert.Equal(t, config.IsolationNone, cfg.Agent.Profiles["open"].Isolation)
	assert.Empty(t, cfg.Agent.Profiles["inherits"].Isolation, "unset inherits agent.isolation")
	assert.Equal(t, config.IsolationProcess, config.ResolveIsolation(cfg.Agent.Profiles["inherits"].Isolation, cfg.Agent.Isolation))
	assert.Equal(t, config.IsolationNone, config.ResolveIsolation(cfg.Agent.Profiles["open"].Isolation, cfg.Agent.Isolation))

	// Absent: none, and profiles carry nothing.
	path = workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  profiles:\n    plain:\n      command: claude\n"))
	cfg, err = config.Load(path)
	require.NoError(t, err)
	assert.Equal(t, config.IsolationNone, cfg.Agent.Isolation, "the default is no sandbox")
	plain := cfg.Agent.Profiles["plain"]
	assert.Empty(t, plain.Isolation)
	assert.Nil(t, plain.IsolationExtraWrite)
	assert.Nil(t, plain.IsolationExtraDeny)
	assert.Equal(t, config.IsolationNone, config.ResolveIsolation(plain.Isolation, cfg.Agent.Isolation))
}

// TestIsolationConfigRejectsBadValues: an unknown mode or a relative extra
// path fails the load (falling back to none would be less confined than
// asked).
func TestIsolationConfigRejectsBadValues(t *testing.T) {
	for name, yaml := range map[string]string{
		"agent_mode":    "agent:\n  isolation: container\n",
		"profile_mode":  "agent:\n  profiles:\n    p:\n      command: claude\n      isolation: strict\n",
		"relative_path": "agent:\n  profiles:\n    p:\n      command: claude\n      isolation_extra_write:\n        - cache\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t, yaml)))
			require.Error(t, err)
		})
	}
}

// TestIsolationRefusedOnSSHHost (#258): process isolation with
// agent.ssh_hosts set is a config load error naming the profiles, for a
// profile's own isolation and for agent.isolation; a disabled profile does
// not count.
func TestIsolationRefusedOnSSHHost(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml, mentions string
	}{
		"profile": {"agent:\n  ssh_hosts: [build-1]\n  profiles:\n    boxed:\n      command: claude\n      isolation: process\n", "boxed"},
		"default": {"agent:\n  ssh_hosts: [build-1]\n  isolation: process\n", "(default)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t, tc.yaml)))
			require.ErrorIs(t, err, config.ErrIsolationOnSSHHost)
			assert.Contains(t, err.Error(), tc.mentions)
			assert.Contains(t, err.Error(), "agent.ssh_hosts")
		})
	}
	_, err := config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  ssh_hosts: [build-1]\n  profiles:\n    boxed:\n      command: claude\n      isolation: process\n      enabled: false\n")))
	require.NoError(t, err, "a disabled profile is never dispatched")
	_, err = config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  ssh_hosts: [build-1]\n  profiles:\n    open:\n      command: claude\n")))
	require.NoError(t, err, "SSH hosts without isolation load as before")
}

// worktreeMode is the workspace section process isolation needs to load
// (ValidateIsolationWorkspace).
const worktreeMode = "workspace:\n  worktree: true\n"

// TestIsolationRefusedInDirectoryMode: process isolation in directory mode
// (workspace.worktree: false, the default) fails the load, naming the
// profiles, because there each workspace's repository is the agent's own
// and Itervox's own git uses its settings. Worktree mode loads. So does
// agent.isolation_allow_directory_mode: true in the local settings file,
// and only there: in WORKFLOW.md, the project file or the user file it is
// an error. A directory-mode project without isolation is unaffected.
func TestIsolationRefusedInDirectoryMode(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	const isolated = "agent:\n  isolation: process\n  profiles:\n    boxed:\n      command: claude\n      isolation: process\n"

	dirMode := workflowWithContent(t, minimalV2WithProfileFiles(t, isolated))
	_, err := config.Load(dirMode)
	require.ErrorIs(t, err, config.ErrIsolationInDirectoryMode)
	assert.Contains(t, err.Error(), "(default), boxed")
	assert.Contains(t, err.Error(), "agent.isolation_allow_directory_mode: true in .itervox/settings.local.jsonc")
	_, err = config.Explain(dirMode)
	require.ErrorIs(t, err, config.ErrIsolationInDirectoryMode, "itervox config show refuses it too")
	cfg, err := config.LoadWith(dirMode, config.LoadOptions{OwnWorkspaces: true})
	require.NoError(t, err, "a caller with workspaces of its own (itervox run, live evals) is not refused")
	assert.Empty(t, config.IsolationDirectoryModeWarning(cfg), "no opt-out, nothing it allows")

	_, err = config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t, isolated+worktreeMode)))
	require.NoError(t, err, "worktree mode loads")

	_, err = config.Load(workflowWithContent(t, minimalV2WithProfileFiles(t,
		"agent:\n  profiles:\n    open:\n      command: claude\n")))
	require.NoError(t, err, "directory mode without isolation loads")

	local := workflowWithContent(t, minimalV2WithProfileFiles(t, isolated))
	writeIsolationLayer(t, config.LocalSettingsPath(local), `{"agent": {"isolation_allow_directory_mode": true}}`)
	cfg, err = config.Load(local)
	require.NoError(t, err, "the local opt-out loads")
	assert.True(t, cfg.Agent.IsolationAllowDirectoryMode)
	warn := config.IsolationDirectoryModeWarning(cfg)
	assert.Contains(t, warn, "agent.isolation_allow_directory_mode lets (default), boxed run with isolation: process in directory mode")
	assert.Contains(t, warn, "set workspace.worktree: true")

	quoted := workflowWithContent(t, minimalV2WithProfileFiles(t, isolated))
	writeIsolationLayer(t, config.LocalSettingsPath(quoted), `{"agent": {"isolation_allow_directory_mode": "true"}}`)
	_, err = config.Load(quoted)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent.isolation_allow_directory_mode must be true or false")

	both := workflowWithContent(t, minimalV2WithProfileFiles(t, isolated+worktreeMode))
	writeIsolationLayer(t, config.LocalSettingsPath(both), `{"agent": {"isolation_allow_directory_mode": true}}`)
	cfg, err = config.Load(both)
	require.NoError(t, err)
	assert.Empty(t, config.IsolationDirectoryModeWarning(cfg), "worktree mode: the opt-out changes nothing")

	for name, place := range map[string]func(t *testing.T) string{
		"WORKFLOW.md": func(t *testing.T) string {
			return workflowWithContent(t, minimalV2WithProfileFiles(t,
				"agent:\n  isolation: process\n  isolation_allow_directory_mode: true\n"))
		},
		"the project file": func(t *testing.T) string {
			wf := workflowWithContent(t, minimalV2WithProfileFiles(t, isolated))
			writeIsolationLayer(t, config.ProjectSettingsPath(wf), `{"agent": {"isolation_allow_directory_mode": true}}`)
			return wf
		},
		"the user file": func(t *testing.T) string {
			user := filepath.Join(t.TempDir(), "settings.jsonc")
			writeIsolationLayer(t, user, `{"agent": {"isolation_allow_directory_mode": true}}`)
			t.Setenv(config.UserSettingsEnv, user)
			return workflowWithContent(t, minimalV2WithProfileFiles(t, isolated))
		},
	} {
		wf := place(t)
		_, err := config.Load(wf)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "honoured only in the local settings layer", name)
		_, err = config.LoadWith(wf, config.LoadOptions{OwnWorkspaces: true})
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "honoured only in the local settings layer", name)
		t.Setenv(config.UserSettingsEnv, "off")
	}
}

func writeIsolationLayer(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}
