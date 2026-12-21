package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/server"
)

// A dashboard profile save whose command the next load would refuse (the
// agent CLI piped onward) is refused at save time; a brace group ending in
// the CLI is saved.
func TestProfileSaveRefusesAnAmbiguousCommand(t *testing.T) {
	a := &orchestratorAdapter{cfg: &config.Config{}}
	a.cfg.Agent.Command = "claude"
	err := a.checkProfileSetLoads(map[string]config.AgentProfile{"fast": {Command: "claude | tee log"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "profile save refused")
	assert.Contains(t, err.Error(), "pipeline")
	require.NoError(t, a.checkProfileSetLoads(map[string]config.AgentProfile{"nvm": {Command: "{ source ~/.nvm/nvm.sh; claude; }"}}))
}

// The same refusal through the dashboard save path (UpsertProfile): the
// ambiguous command is refused and WORKFLOW.md is left as it was.
func TestUpsertProfileRefusesAnAmbiguousCommand(t *testing.T) {
	workflowPath, adapter := modelServerWorkflow(t, "http://127.0.0.1:8100")
	before, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	err = adapter.UpsertProfile("local", server.ProfileDef{Command: "claude | tee log", Enabled: true}, "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "profile save refused")
	after, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
	require.NoError(t, adapter.UpsertProfile("local", server.ProfileDef{Command: "{ source ~/.nvm/nvm.sh; claude; }", Enabled: true}, "local"))
}

// A dashboard save that turns on a profile under isolation: process while
// the daemon is in directory mode is refused at save time: the next start
// would reject the config, and the live daemon would meanwhile run the
// profile sandboxed in directory mode. Worktree mode and the local opt-out
// both let it through, and a disabled isolated profile is no refusal.
func TestProfileSaveRefusesIsolationInDirectoryMode(t *testing.T) {
	boxed := map[string]config.AgentProfile{"boxed": {Command: "claude", Isolation: config.IsolationProcess}}
	a := &orchestratorAdapter{cfg: &config.Config{}}
	a.cfg.Agent.Command = "claude"
	err := a.checkProfileSetLoads(boxed)
	require.Error(t, err)
	assert.ErrorIs(t, err, config.ErrIsolationInDirectoryMode)
	assert.Contains(t, err.Error(), "profile save refused")

	off := false
	require.NoError(t, a.checkProfileSetLoads(map[string]config.AgentProfile{"boxed": {Command: "claude", Isolation: config.IsolationProcess, Enabled: &off}}),
		"a disabled profile does not run")

	a.cfg.Workspace.Worktree = true
	require.NoError(t, a.checkProfileSetLoads(boxed), "worktree mode")
	a.cfg.Workspace.Worktree = false
	a.cfg.Agent.IsolationAllowDirectoryMode = true
	require.NoError(t, a.checkProfileSetLoads(boxed), "the local opt-out")
}
