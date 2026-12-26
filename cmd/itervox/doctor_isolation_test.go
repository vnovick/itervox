package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// TestDoctorIsolationSection (#258): doctor's Isolation section lists what
// this machine has and which profiles ask for process isolation, prints
// the policy lists, and fails doctor when a profile asks for a sandbox
// that no mechanism here provides.
func TestDoctorIsolationSection(t *testing.T) {
	cfg := &config.Config{WorkflowPath: "/p/WORKFLOW.md"}
	cfg.Workspace.Root = "/ws"
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"boxed": {Command: "claude", Isolation: config.IsolationProcess},
		"open":  {Command: "claude"},
	}
	prev := isolationMechanismReport
	t.Cleanup(func() { isolationMechanismReport = prev })

	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{
			{Name: "bubblewrap", Err: errors.New("bwrap is not installed")},
			{Name: "landlock"},
		}
	}
	c := checkIsolation(cfg)
	var b strings.Builder
	renderIsolationCheck(&b, c)
	out := b.String()
	assert.Contains(t, out, "\nIsolation\n")
	assert.Contains(t, out, "bubblewrap: unavailable — bwrap is not installed")
	assert.Contains(t, out, "landlock: available")
	assert.Contains(t, out, "profiles with isolation: process: boxed")
	assert.Contains(t, out, "sandbox: landlock")
	assert.Contains(t, out, "~/.claude")
	assert.Contains(t, out, "~/.ssh")
	assert.Contains(t, out, "/p/.itervox/.env")
	assert.Contains(t, out, "every other workspace under /ws")
	assert.False(t, c.Failing())
	assert.Equal(t, 0, doctorExitCode(DoctorReport{SchemaPassed: true, Isolation: c}))

	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{{Name: "bubblewrap", Err: errors.New("bwrap is not installed")}}
	}
	c = checkIsolation(cfg)
	b.Reset()
	renderIsolationCheck(&b, c)
	assert.True(t, c.Failing())
	assert.Contains(t, b.String(), "ERROR: boxed ask for process isolation but no sandbox works on this machine")
	assert.Equal(t, 1, doctorExitCode(DoctorReport{SchemaPassed: true, Isolation: c}))

	cfg.Agent.Profiles = map[string]config.AgentProfile{"open": {Command: "claude"}}
	c = checkIsolation(cfg)
	assert.False(t, c.Failing(), "nothing asks for a sandbox: no failure")
	assert.Equal(t, 0, doctorExitCode(DoctorReport{SchemaPassed: true, Isolation: c}))
}

// TestDoctorIsolationReportsPartialSandbox: a mechanism that is available
// but enforces only part of the policy here (Landlock on a kernel before
// 6.2) says so on its row, and doctor warns, without failing, when runs
// would use it. When bubblewrap works, runs use it: the Landlock row still
// says partial, but there is no warning.
func TestDoctorIsolationReportsPartialSandbox(t *testing.T) {
	cfg := &config.Config{WorkflowPath: "/p/WORKFLOW.md"}
	cfg.Agent.Profiles = map[string]config.AgentProfile{"boxed": {Command: "claude", Isolation: config.IsolationProcess}}
	prev := isolationMechanismReport
	t.Cleanup(func() { isolationMechanismReport = prev })
	const gap = "Landlock ABI 2 (Linux before 6.2) cannot stop truncating files outside the write list"

	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{
			{Name: "bubblewrap", Err: errors.New("bwrap is not installed")},
			{Name: "landlock", Partial: gap},
		}
	}
	c := checkIsolation(cfg)
	var b strings.Builder
	renderIsolationCheck(&b, c)
	out := b.String()
	assert.Contains(t, out, "landlock: available, partly enforced — "+gap)
	assert.Contains(t, out, "sandbox: landlock")
	assert.Contains(t, out, "WARNING: landlock runs are only partly sandboxed here: "+gap)
	assert.Contains(t, out, "install bubblewrap")
	assert.False(t, c.Failing(), "a partial sandbox still confines most of the policy: a warning, not a failure")
	assert.Equal(t, 0, doctorExitCode(DoctorReport{SchemaPassed: true, Isolation: c}))

	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{{Name: "bubblewrap"}, {Name: "landlock", Partial: gap}}
	}
	b.Reset()
	renderIsolationCheck(&b, checkIsolation(cfg))
	out = b.String()
	assert.Contains(t, out, "sandbox: bubblewrap")
	assert.Contains(t, out, "landlock: available, partly enforced")
	assert.NotContains(t, out, "WARNING: ", "runs use bubblewrap, which enforces the whole policy")
}

// TestDoctorEgressSection: doctor reports whether this machine can enforce
// egress (a sandbox that closes the network), lists the profiles with
// egress: allowlist, and fails when they ask for it where it cannot hold.
func TestDoctorEgressSection(t *testing.T) {
	cfg := &config.Config{WorkflowPath: "/p/WORKFLOW.md"}
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"closed": {Command: "claude", Isolation: config.IsolationProcess, Egress: config.EgressAllowlist},
	}
	prevM, prevE := isolationMechanismReport, egressAvailability
	t.Cleanup(func() { isolationMechanismReport, egressAvailability = prevM, prevE })
	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{{Name: "bubblewrap"}, {Name: "landlock"}}
	}
	egressAvailability = func() (string, error) { return "bubblewrap", nil }
	c := checkIsolation(cfg)
	var b strings.Builder
	renderIsolationCheck(&b, c)
	out := b.String()
	assert.Contains(t, out, "egress enforcement: available via bubblewrap")
	assert.Contains(t, out, "profiles with egress: allowlist: closed")
	assert.Contains(t, out, "network: closed for them but the allowlist, through a per-run proxy (bubblewrap)")
	assert.Contains(t, out, "~/.git-credentials")
	assert.Contains(t, out, "api.anthropic.com")
	assert.False(t, c.Failing())

	egressAvailability = func() (string, error) {
		return "", errors.New("agent: process isolation unavailable: bubblewrap: bwrap cannot create network and pid namespaces here; landlock: cannot restrict network by host")
	}
	c = checkIsolation(cfg)
	b.Reset()
	renderIsolationCheck(&b, c)
	out = b.String()
	assert.Contains(t, out, "egress enforcement: unavailable — bubblewrap: bwrap cannot create network and pid namespaces here; landlock: cannot restrict network by host")
	assert.Contains(t, out, "ERROR: closed ask for egress: allowlist but no sandbox here can close the network")
	assert.True(t, c.Failing(), "landlock alone keeps isolation but not egress: the egress runs are refused")
	assert.Equal(t, 1, doctorExitCode(DoctorReport{SchemaPassed: true, Isolation: c}))

	cfg.Agent.Profiles = map[string]config.AgentProfile{"boxed": {Command: "claude", Isolation: config.IsolationProcess}}
	c = checkIsolation(cfg)
	b.Reset()
	renderIsolationCheck(&b, c)
	assert.False(t, c.Failing(), "no profile asks for egress: no failure")
	assert.Contains(t, b.String(), "network: allowed (no profile sets egress: allowlist)")
}

// TestDoctorWarnsWhileIsolationRunsInDirectoryMode: process isolation in
// directory mode fails the load, and doctor shows the error; with the
// local opt-out agent.isolation_allow_directory_mode, doctor's Isolation
// section says plainly what it allows, as a warning (the exit code is the
// one worktree mode gets); in worktree mode it says nothing. It runs the
// doctor checks on a real WORKFLOW.md, so the line that fills the report
// from the loaded config is covered, not only the renderer.
func TestDoctorWarnsWhileIsolationRunsInDirectoryMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ITERVOX_API_TOKEN", "")
	t.Setenv(config.UserSettingsEnv, "off")
	prev := isolationMechanismReport
	t.Cleanup(func() { isolationMechanismReport = prev })
	isolationMechanismReport = func() []agent.IsolationMechanismStatus {
		return []agent.IsolationMechanismStatus{{Name: "landlock"}}
	}
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	write := func(workspace string) {
		require.NoError(t, os.WriteFile(wf, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: local\n"+workspace+
			"agent:\n  isolation: process\n---\nPrompt.\n"), 0o644))
	}
	write("")
	report, _ := runDoctorChecks(wf, nil)
	assert.Contains(t, report, `isolation "process" needs workspace.worktree: true`)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"isolation_allow_directory_mode": true}}`), 0o644))
	report, optOutCode := runDoctorChecks(wf, nil)
	assert.Contains(t, report, "WARNING: agent.isolation_allow_directory_mode lets (default) run with isolation: process in directory mode")
	assert.NotContains(t, report, "needs workspace.worktree")

	write("workspace:\n  worktree: true\n")
	report, worktreeCode := runDoctorChecks(wf, nil)
	assert.NotContains(t, report, "WARNING: agent.isolation_allow_directory_mode")
	assert.Equal(t, worktreeCode, optOutCode, "the warning does not change the exit code")
}
