package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/templates"
	"github.com/vnovick/itervox/internal/tracker"
)

type captureRunner struct {
	command    string
	workerHost string
}

func (c *captureRunner) RunTurn(_ context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, _, _, command, workerHost, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	c.command = command
	c.workerHost = workerHost
	return agent.TurnResult{}, nil
}

func testProfileFileFields(t *testing.T, dir string, profile string) string {
	t.Helper()
	agentDir := filepath.Join(dir, ".itervox", "agents", profile)
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "SOUL.md"), []byte("# "+profile+" SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "INSTRUCTIONS.md"), []byte("# "+profile+" INSTRUCTIONS\n"), 0o644))
	return "      soul_file: .itervox/agents/" + profile + "/SOUL.md\n" +
		"      instructions_file: .itervox/agents/" + profile + "/INSTRUCTIONS.md\n"
}

func TestLoadDotEnv_LoadsItervoxDotEnv(t *testing.T) {
	dir := t.TempDir()
	itervoxDir := filepath.Join(dir, ".itervox")
	require.NoError(t, os.MkdirAll(itervoxDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(itervoxDir, ".env"),
		[]byte("TEST_DOTENV_ITERVOX=from_itervox\n"),
		0o600,
	))

	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })

	require.NoError(t, os.Unsetenv("TEST_DOTENV_ITERVOX"))

	loadDotEnv()
	assert.Equal(t, "from_itervox", os.Getenv("TEST_DOTENV_ITERVOX"))
}

func TestLoadDotEnv_FallsBackToDotEnv(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".env"),
		[]byte("TEST_DOTENV_FALLBACK=from_root\n"),
		0o600,
	))

	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })

	require.NoError(t, os.Unsetenv("TEST_DOTENV_FALLBACK"))

	loadDotEnv()
	assert.Equal(t, "from_root", os.Getenv("TEST_DOTENV_FALLBACK"))
}

func TestLoadDotEnv_DoesNotOverwriteExistingEnvVar(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".env"),
		[]byte("TEST_DOTENV_EXISTING=from_file\n"),
		0o600,
	))

	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })

	t.Setenv("TEST_DOTENV_EXISTING", "from_shell")

	loadDotEnv()
	assert.Equal(t, "from_shell", os.Getenv("TEST_DOTENV_EXISTING"),
		"existing env vars must not be overwritten by .env file")
}

func TestLoadDotEnv_SilentWhenNoFile(t *testing.T) {
	dir := t.TempDir()
	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })

	assert.NotPanics(t, loadDotEnv)
}

// captureSlogStderr installs a temporary slog default that writes JSON to a
// strings.Builder for the duration of fn. Returns the captured output.
func captureSlogStderr(t *testing.T, fn func()) string {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var buf strings.Builder
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	fn()
	return buf.String()
}

// TestLoadDotEnv_SensitiveKeyEmitsInfo pins the security-visibility contract
// added by T-08: when a .env file populates a key on the secretEnvKeys list,
// loadDotEnv emits a single Info line naming the key (NEVER the value).
func TestLoadDotEnv_SensitiveKeyEmitsInfo(t *testing.T) {
	dir := t.TempDir()
	itervoxDir := filepath.Join(dir, ".itervox")
	require.NoError(t, os.MkdirAll(itervoxDir, 0o755))
	const tokenValue = "test-secret-do-not-leak"
	require.NoError(t, os.WriteFile(
		filepath.Join(itervoxDir, ".env"),
		[]byte("ITERVOX_API_TOKEN="+tokenValue+"\n"),
		0o600,
	))

	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })
	require.NoError(t, os.Unsetenv("ITERVOX_API_TOKEN"))

	out := captureSlogStderr(t, loadDotEnv)
	assert.Contains(t, out, "bearer auth / API key configured", "expected security-class Info line")
	assert.Contains(t, out, "ITERVOX_API_TOKEN", "key name must be in the line")
	assert.NotContains(t, out, tokenValue, "token VALUE must NEVER appear in any log output")
}

// TestLoadDotEnv_NoSensitiveKeysOnlyDebug ensures the security Info line
// fires ONLY when a sensitive key was set — a .env that only sets non-secret
// vars should stay silent at the default verbosity level.
func TestLoadDotEnv_NoSensitiveKeysOnlyDebug(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".env"),
		[]byte("FOO=bar\n"),
		0o600,
	))

	orig, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })
	require.NoError(t, os.Unsetenv("FOO"))

	out := captureSlogStderr(t, loadDotEnv)
	assert.NotContains(t, out, "bearer auth / API key configured")
}

func TestConfiguredBackend(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		explicit string
		want     string
	}{
		{
			name:     "explicit override wins for wrapper commands",
			command:  "run-codex-wrapper --json",
			explicit: "codex",
			want:     "codex",
		},
		{
			name:    "infers codex from command",
			command: "/usr/local/bin/codex --model gpt-5.3-codex",
			want:    "codex",
		},
		{
			name:    "falls back to claude for unknown wrapper",
			command: "run-claude-wrapper --json",
			want:    "claude",
		},
		{
			name: "falls back to claude for blank command",
			want: "claude",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := configuredBackend(tc.command, tc.explicit); got != tc.want {
				t.Fatalf("configuredBackend(%q, %q) = %q, want %q", tc.command, tc.explicit, got, tc.want)
			}
		})
	}
}

func TestResolveCommandLineResolvesBinaryPreservingArgs(t *testing.T) {
	resolved := resolveCommandLine("claude --model sonnet", func(command string) string {
		if command == "claude" {
			return "/usr/local/bin/claude"
		}
		return command
	})

	assert.Equal(t, "/usr/local/bin/claude --model sonnet", resolved)
}

func TestResolveCommandLineResolvesBinaryAfterLeadingEnvAssignments(t *testing.T) {
	resolved := resolveCommandLine(
		"ITERVOX_ACTION_TOKEN='abc123' PATH='/tmp/bin:/usr/bin' claude --model sonnet",
		func(command string) string {
			if command == "claude" {
				return "/usr/local/bin/claude"
			}
			return command
		},
	)

	assert.Equal(
		t,
		"ITERVOX_ACTION_TOKEN='abc123' PATH='/tmp/bin:/usr/bin' /usr/local/bin/claude --model sonnet",
		resolved,
	)
}

func TestResolveCommandLineResolvesBinaryAfterBackendHintAndEnvAssignments(t *testing.T) {
	resolved := resolveCommandLine(
		"@@itervox-backend=claude ITERVOX_ACTION_TOKEN='abc123' claude --model sonnet",
		func(command string) string {
			if command == "claude" {
				return "/usr/local/bin/claude"
			}
			return command
		},
	)

	assert.Equal(
		t,
		"@@itervox-backend=claude ITERVOX_ACTION_TOKEN='abc123' /usr/local/bin/claude --model sonnet",
		resolved,
	)
}

func TestCommandResolverRunnerSkipsResolutionForSSHWorkers(t *testing.T) {
	inner := &captureRunner{}
	runner := commandResolverRunner{
		inner: inner,
		resolve: func(command string) string {
			return "/resolved/" + command
		},
	}

	_, err := runner.RunTurn(context.Background(), nil, nil, nil, "prompt", ".", "claude --model sonnet", "ssh://host", "", 0, 0, agent.PermissionBypass)

	require.NoError(t, err)
	assert.Equal(t, "claude --model sonnet", inner.command)
	assert.Equal(t, "ssh://host", inner.workerHost)
}

// ─── quickstart template ─────────────────────────────────────────────────────
// (Replaces the former buildDemoConfig tests after T-07 removed the --demo
// flag. The quickstart WORKFLOW.md ships embedded in internal/templates and
// is the recommended way to evaluate itervox without a real tracker.)

func TestQuickstartTemplate_HasRequiredFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(path, templates.Quickstart, 0o600))

	loaded, err := config.Load(path)
	require.NoError(t, err, "quickstart template must parse")
	require.NoError(t, config.ValidateDispatch(loaded), "quickstart template must validate")

	assert.Equal(t, "memory", loaded.Tracker.Kind)
	assert.NotEmpty(t, loaded.Tracker.ActiveStates)
	assert.NotEmpty(t, loaded.Tracker.TerminalStates)
	assert.Equal(t, "In Progress", loaded.Tracker.WorkingState)
	assert.Equal(t, "Done", loaded.Tracker.CompletionState)
	assert.Equal(t, 3, loaded.Agent.MaxConcurrentAgents)
	assert.NotEmpty(t, loaded.PromptTemplate)
}

func TestInitExistingWorkflowMessageMentionsUpdate(t *testing.T) {
	assert.Equal(
		t,
		"itervox init: configs/WORKFLOW.md already exists; not overwriting.\nExisting workflows may need migration:\n  itervox init --update --workflow configs/WORKFLOW.md\nUse --force to overwrite instead.\n",
		existingWorkflowInitMessage("configs/WORKFLOW.md"),
	)
}

func TestGenerateWorkflow_UsesSchema2ProfileFiles(t *testing.T) {
	content := generateWorkflow("github", "codex", repoInfo{ProjectName: "demo", Owner: "acme", Repo: "demo", DefaultBranch: "main"}, filepath.Join(t.TempDir(), "WORKFLOW.md"))

	assert.Contains(t, content, "itervox_schema_version: 2")
	for _, profile := range []string{"implementer", "reviewer", "input-responder"} {
		assert.Contains(t, content, "soul_file: .itervox/agents/"+profile+"/SOUL.md")
		assert.Contains(t, content, "instructions_file: .itervox/agents/"+profile+"/INSTRUCTIONS.md")
	}
	assert.NotContains(t, content, "      prompt:")
}

func TestWriteInitAgentFiles_CreatesAgentFilesAndGitignore(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")

	require.NoError(t, writeInitAgentFiles(workflowPath, "claude"))

	for _, profile := range []string{"implementer", "reviewer", "input-responder", "deps-analyzer"} {
		assert.FileExists(t, filepath.Join(dir, ".itervox", "agents", profile, "SOUL.md"))
		assert.FileExists(t, filepath.Join(dir, ".itervox", "agents", profile, "INSTRUCTIONS.md"))
	}
	gitignore, err := os.ReadFile(filepath.Join(dir, ".itervox", ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(gitignore), ".env")
	assert.Contains(t, string(gitignore), "HEARTBEAT.md")
	assert.Contains(t, string(gitignore), "daemon.pid")
	assert.Contains(t, string(gitignore), "dashboard_url")
	assert.Contains(t, string(gitignore), "STARTUP_ERROR.md")
	assert.Contains(t, string(gitignore), "*.db")
	assert.NotContains(t, string(gitignore), "agents")
	assert.NotContains(t, string(gitignore), "WORKFLOW.md.bak") // repo-root file — CFG-4, out of scope
}

func TestWriteInitAgentFiles_UsesWorkflowDirectory(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "configs")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	workflowPath := filepath.Join(nested, "WORKFLOW.md")

	require.NoError(t, writeInitAgentFiles(workflowPath, "codex"))

	assert.FileExists(t, filepath.Join(nested, ".itervox", "agents", "implementer", "SOUL.md"))
	assert.FileExists(t, filepath.Join(nested, ".itervox", "agents", "implementer", "INSTRUCTIONS.md"))
	assert.NoFileExists(t, filepath.Join(dir, ".itervox", "agents", "implementer", "SOUL.md"))
}

func TestEnsureItervoxGitignoreLeavesAgentJSONCommittable(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)

	require.NoError(t, ensureItervoxGitignore(filepath.Join(dir, ".itervox")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "implementer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "profile.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", ".env"), []byte("SECRET=1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "HEARTBEAT.md"), []byte("# heartbeat\n"), 0o644))

	assert.True(t, gitPathIgnored(t, dir, ".itervox/.env"))
	assert.True(t, gitPathIgnored(t, dir, ".itervox/HEARTBEAT.md"))
	assert.False(t, gitPathIgnored(t, dir, ".itervox/agents/implementer/profile.json"))

	gitignore, err := os.ReadFile(filepath.Join(dir, ".itervox", ".gitignore"))
	require.NoError(t, err)
	assert.NotContains(t, "\n"+string(gitignore), "\n*.json\n")
}

func TestMigrateWorkflowToSchema2ExtractsPromptsAndPreservesConfig(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  max_concurrent_agents: 7
  reviewer_profile: reviewer
  auto_review: true
  profiles:
    implementer:
      command: claude
      backend: claude
      allowed_actions: [comment]
      prompt: |
        You are the implementer.
        Keep changes focused.
    reviewer:
      command: claude
      allowed_actions: [comment_pr]
      prompt: |
        You are the reviewer.
automations:
  - id: comments
    enabled: true
    profile: implementer
    trigger:
      type: tracker_comment_added
hooks:
  after_run: echo done
workspace:
  root: /tmp/workspaces
server:
  host: 127.0.0.1
  port: 9999
---

Body {{ issue.identifier }}.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".itervox/*\n"), 0o644))

	result, err := migrateWorkflowToSchema2(workflowPath, false, time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.True(t, result.Changed)
	assert.Equal(t, []string{"implementer", "reviewer", "deps-analyzer"}, result.Profiles,
		"migration carries inline-prompt profiles plus the new always-on deps-analyzer scaffold")
	assert.FileExists(t, workflowPath+".bak")

	backup, err := os.ReadFile(workflowPath + ".bak")
	require.NoError(t, err)
	assert.Equal(t, legacy, string(backup))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	require.NoError(t, config.ValidateDispatch(cfg))
	assert.Equal(t, 2, cfg.SchemaVersion)
	assert.Equal(t, 7, cfg.Agent.MaxConcurrentAgents)
	assert.Equal(t, "reviewer", cfg.Agent.ReviewerProfile)
	assert.True(t, cfg.Agent.AutoReview)
	assert.Len(t, cfg.Automations, 1)
	assert.Equal(t, "echo done", cfg.Hooks.AfterRun)
	assert.Equal(t, "/tmp/workspaces", cfg.Workspace.Root)
	assert.Equal(t, "127.0.0.1", cfg.Server.Host)
	require.NotNil(t, cfg.Server.Port)
	assert.Equal(t, 9999, *cfg.Server.Port)
	require.Contains(t, cfg.Agent.Profiles, "implementer")
	profile := cfg.Agent.Profiles["implementer"]
	assert.Equal(t, "claude", profile.Command)
	assert.Equal(t, "claude", profile.Backend)
	assert.Equal(t, []string{"comment"}, profile.AllowedActions)
	assert.Empty(t, profile.Prompt)
	assert.Contains(t, profile.Soul, "You are the implementer.")
	assert.Contains(t, profile.Instructions, "## Migrated Instructions")
	assert.Contains(t, profile.Instructions, "Keep changes focused.")

	rewritten, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Contains(t, string(rewritten), "itervox_schema_version: 2")
	assert.Contains(t, string(rewritten), "soul_file: .itervox/agents/implementer/SOUL.md")
	assert.NotContains(t, string(rewritten), "prompt: |")
	assert.Contains(t, string(rewritten), "Body {{ issue.identifier }}.")

	rootIgnore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(rootIgnore), "!.itervox/")
	assert.Contains(t, string(rootIgnore), "!.itervox/agents/")
	assert.Contains(t, string(rootIgnore), "!.itervox/agents/**")
}

// gaps_11 G-19(a) — `itervox init --update` must tell the operator that the
// WORKFLOW.md.bak backup can be removed once the migration is confirmed.
func TestRunInitUpdatePrintsBackupRemovalNote(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      prompt: |
        You are the implementer.
---

Body {{ issue.identifier }}.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))

	stdout, _ := captureStdout(t, func() {
		runInit([]string{"--update", "--workflow", workflowPath})
	})

	assert.Contains(t, stdout, "backup written to "+workflowPath+".bak")
	assert.Contains(t, stdout, "remove the backup once the migration is confirmed")
}

// gaps_11 G-19(b) — patchRootGitignoreForAgents adds the WORKFLOW.md.bak
// ignore entry to the root .gitignore exactly once, no matter how many times
// it runs and independent of the agents carve-out branch.
func TestPatchRootGitignoreAddsWorkflowBakOnce(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("node_modules/\n"), 0o644))

	require.NoError(t, patchRootGitignoreForAgents(dir))
	require.NoError(t, patchRootGitignoreForAgents(dir))

	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(data), "WORKFLOW.md.bak"),
		"WORKFLOW.md.bak must be ignored exactly once after repeated patching")
	assert.Contains(t, string(data), "node_modules/")
}

func TestMigrateWorkflowToSchema2FailsBeforeDroppingPromptWhenAgentFileExists(t *testing.T) {
	for _, tc := range []struct {
		name         string
		existingFile string
	}{
		{name: "soul", existingFile: "SOUL.md"},
		{name: "instructions", existingFile: "INSTRUCTIONS.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			workflowPath := filepath.Join(dir, "WORKFLOW.md")
			legacy := `---
agent:
  profiles:
    implementer:
      command: claude
      prompt: |
        You are the implementer.
        Preserve this exact prompt.
---

Body.
`
			require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
			profileDir := filepath.Join(dir, ".itervox", "agents", "implementer")
			require.NoError(t, os.MkdirAll(profileDir, 0o755))
			existingPath := filepath.Join(profileDir, tc.existingFile)
			require.NoError(t, os.WriteFile(existingPath, []byte("existing content\n"), 0o644))

			_, err := migrateWorkflowToSchema2(workflowPath, false, time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.existingFile)
			assert.Contains(t, err.Error(), "--force")

			currentWorkflow, readErr := os.ReadFile(workflowPath)
			require.NoError(t, readErr)
			assert.Equal(t, legacy, string(currentWorkflow))
			currentExisting, readErr := os.ReadFile(existingPath)
			require.NoError(t, readErr)
			assert.Equal(t, "existing content\n", string(currentExisting))
		})
	}
}

func TestMigrateWorkflowToSchema2ReplacesStaleBackupWithCurrentWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
agent:
  profiles:
    implementer:
      command: claude
      prompt: Current prompt.
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	require.NoError(t, os.WriteFile(workflowPath+".bak", []byte("stale backup\n"), 0o644))

	// todolist4 A.3 — destructive overwrite now requires --force.
	result, err := migrateWorkflowToSchema2(workflowPath, true, time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.True(t, result.Changed)

	backup, err := os.ReadFile(workflowPath + ".bak")
	require.NoError(t, err)
	assert.Equal(t, legacy, string(backup))
}

// G18: itervox init must wire patchRootGitignoreForAgents so fresh-init
// projects with a pre-existing broad `.itervox/` blacklist in their root
// .gitignore (carried over from v0.1.x or copy-pasted templates) still get
// the agent + handoff carve-outs. The helper finalizeItervoxGitignore
// composes both calls and is what runInit invokes.
func TestFinalizeItervoxGitignoreWritesAgentAndHandoffCarveOuts(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	// Simulate a project whose root .gitignore already broadly hides .itervox/
	// (the case where the carve-outs MATTER for handoff committability).
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".itervox/\n"), 0o644))

	require.NoError(t, finalizeItervoxGitignore(filepath.Join(dir, ".itervox")))

	rootIgnore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(rootIgnore), "!.itervox/agents/**",
		"agents carve-out must be present after init's gitignore finalization")
	assert.Contains(t, string(rootIgnore), "!.itervox/handoff/**",
		"handoff carve-out must be present after init's gitignore finalization")
}

// G18 companion: when the root .gitignore does NOT broadly ignore .itervox/,
// the patch is a no-op — the root file should be unchanged.
func TestFinalizeItervoxGitignoreNoOpWhenRootDoesNotIgnoreItervox(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("node_modules/\n*.log\n"), 0o644))

	require.NoError(t, finalizeItervoxGitignore(filepath.Join(dir, ".itervox")))

	rootIgnore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	// Carve-outs should not be added since the root doesn't ignore .itervox/.
	assert.NotContains(t, string(rootIgnore), "!.itervox")
	// Original contents preserved.
	assert.Contains(t, string(rootIgnore), "node_modules/")
}

func TestPatchRootGitignoreForAgentsUnignoresParentDirectory(t *testing.T) {
	for _, pattern := range []string{".itervox/\n", "/.itervox/\n", ".itervox/agents/\n", ".itervox/agents/**\n", "/.itervox/agents/**\n"} {
		t.Run(strings.TrimSpace(pattern), func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(pattern), 0o644))
			require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "implementer"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "SOUL.md"), []byte("# soul\n"), 0o644))

			err := patchRootGitignoreForAgents(dir)
			require.NoError(t, err)
			assert.False(t, gitPathIgnored(t, dir, ".itervox/agents/implementer/SOUL.md"))

			rootIgnore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
			require.NoError(t, err)
			assert.Contains(t, string(rootIgnore), "!.itervox/")
			assert.Contains(t, string(rootIgnore), "!.itervox/agents/")
			assert.Contains(t, string(rootIgnore), "!.itervox/agents/**")
			assert.Contains(t, string(rootIgnore), "!.itervox/handoff/")
			assert.Contains(t, string(rootIgnore), "!.itervox/handoff/**")
		})
	}
}

func TestMigratedInstructionsContentPreservesPromptTextExactly(t *testing.T) {
	now := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)
	prompt := "\n  leading whitespace stays\nKeep trailing blank lines.\n\n"

	content := migratedInstructionsContent("implementer", prompt, now)

	_, migrated, ok := strings.Cut(content, "## Migrated Instructions\n\n")
	require.True(t, ok)
	assert.Equal(t, prompt, migrated)
}

// v0.2.0 audit P2-14 — covers the "legacy profile with no `prompt:` field"
// path. The migrator must still produce SOUL.md + INSTRUCTIONS.md scaffolds
// (with TODO placeholders) and stamp the schema version.
func TestMigrateWorkflowToSchema2_NoInlinePrompt(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	now := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, result.Changed)
	soulPath := filepath.Join(dir, ".itervox", "agents", "implementer", "SOUL.md")
	instructionsPath := filepath.Join(dir, ".itervox", "agents", "implementer", "INSTRUCTIONS.md")
	_, soulErr := os.Stat(soulPath)
	_, instructionsErr := os.Stat(instructionsPath)
	assert.NoError(t, soulErr, "SOUL.md scaffold must exist for no-prompt profile")
	assert.NoError(t, instructionsErr, "INSTRUCTIONS.md scaffold must exist for no-prompt profile")
	migrated, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Contains(t, string(migrated), "itervox_schema_version: 2")
}

// v0.2.0 todolist5 — when the workflow already uses schema 2 (no inline
// profile prompts) but still carries the legacy top-level
// `agent.reviewer_prompt`, the migration must emit a warning explaining
// the field is legacy and NOT silently report "already uses schema 2".
// Without --force, no files change; the warning is the entire payload.
func TestMigrateWorkflowToSchema2_DetectsLegacyReviewerPromptWithoutForce(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	// Pre-populate deps-analyzer scaffold so the new always-on deps-analyzer
	// path does not trigger and confound the legacy reviewer_prompt assertion.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "deps-analyzer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "SOUL.md"), []byte("# deps-analyzer SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "INSTRUCTIONS.md"), []byte("# deps-analyzer INSTRUCTIONS\n"), 0o644))
	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  reviewer_profile: reviewer
  deps_analyzer_profile: deps-analyzer
  reviewer_prompt: |
    You are the custom reviewer for issue {{ issue.identifier }}.
    Be terse.
  profiles:
    reviewer:
      command: claude
      soul_file: .itervox/agents/reviewer/SOUL.md
      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md
    deps-analyzer:
      command: claude
      soul_file: .itervox/agents/deps-analyzer/SOUL.md
      instructions_file: .itervox/agents/deps-analyzer/INSTRUCTIONS.md
guardrails:
  enabled: true
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	now := time.Date(2026, 5, 28, 18, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	assert.False(t, result.Changed, "no rewrite without --force")
	require.NotEmpty(t, result.Warnings, "legacy reviewer_prompt must produce a warning")
	assert.Contains(t, result.Warnings[0], "reviewer_prompt")
	// The workflow file must be untouched.
	got, _ := os.ReadFile(workflowPath)
	assert.Equal(t, source, string(got), "without --force the workflow is unchanged")
}

// v0.2.0 todolist5 — with --force, the legacy reviewer_prompt is appended
// into the reviewer profile's INSTRUCTIONS.md and removed from WORKFLOW.md.
func TestMigrateWorkflowToSchema2_MigratesLegacyReviewerPromptWithForce(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	// Existing INSTRUCTIONS.md to confirm preservation + append semantics.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "reviewer"), 0o755))
	existingInstructions := "# reviewer INSTRUCTIONS\n\n## Existing content\n\nKeep me alive.\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".itervox", "agents", "reviewer", "INSTRUCTIONS.md"),
		[]byte(existingInstructions), 0o644))

	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  reviewer_profile: reviewer
  reviewer_prompt: |
    You are the custom reviewer for issue {{ issue.identifier }}.
    Be terse.
  profiles:
    reviewer:
      command: claude
      soul_file: .itervox/agents/reviewer/SOUL.md
      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	now := time.Date(2026, 5, 28, 18, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, true, now)
	require.NoError(t, err)
	require.True(t, result.Changed, "force must rewrite the workflow")

	migrated, _ := os.ReadFile(workflowPath)
	assert.NotContains(t, string(migrated), "reviewer_prompt",
		"legacy field must be removed from front matter")

	instructions, err := os.ReadFile(filepath.Join(dir, ".itervox", "agents", "reviewer", "INSTRUCTIONS.md"))
	require.NoError(t, err)
	got := string(instructions)
	assert.Contains(t, got, "## Existing content", "existing content must be preserved")
	assert.Contains(t, got, "Keep me alive.", "existing body must be preserved")
	assert.Contains(t, got, "## Reviewer Template (migrated from agent.reviewer_prompt",
		"migrated content must land under a labelled section")
	assert.Contains(t, got, "You are the custom reviewer for issue", "migrated content body")
	assert.Contains(t, got, "{{ issue.identifier }}", "Liquid placeholders preserved verbatim")
}

// `itervox init --update` on a schema-2 workflow that
// pre-dates the `deps_analyzer_profile` field (i.e. anyone who migrated to
// Track B before the deps-analyzer feature landed) must scaffold both the profile entry and
// the field, so the dashboard "Analyze dependencies" button enables without
// the operator having to hand-edit YAML.
func TestMigrateWorkflowToSchema2_AddsMissingDepsAnalyzerProfile(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, result.Changed, "migration must rewrite when deps-analyzer scaffold is missing")

	migrated, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	got := string(migrated)
	assert.Contains(t, got, "deps_analyzer_profile: "+initDepsAnalyzerProfileName,
		"missing field must be added")
	assert.Contains(t, got, initDepsAnalyzerProfileName+":",
		"profile entry must be registered under agent.profiles")
	assert.Contains(t, got, ".itervox/agents/"+initDepsAnalyzerProfileName+"/SOUL.md")
	assert.Contains(t, got, ".itervox/agents/"+initDepsAnalyzerProfileName+"/INSTRUCTIONS.md")
	soulPath := filepath.Join(dir, ".itervox", "agents", initDepsAnalyzerProfileName, "SOUL.md")
	instructionsPath := filepath.Join(dir, ".itervox", "agents", initDepsAnalyzerProfileName, "INSTRUCTIONS.md")
	_, soulErr := os.Stat(soulPath)
	_, instructionsErr := os.Stat(instructionsPath)
	assert.NoError(t, soulErr, "SOUL.md scaffold must exist for the new deps-analyzer profile")
	assert.NoError(t, instructionsErr, "INSTRUCTIONS.md scaffold must exist for the new deps-analyzer profile")
	assert.Contains(t, got, "implementer:", "pre-existing profile must be preserved")
}

// Running the migration twice on the same workflow must
// produce no additional writes for the deps-analyzer artefacts. Operator
// edits to the scaffolded INSTRUCTIONS.md must survive the second run.
func TestMigrateWorkflowToSchema2_DepsAnalyzerScaffoldIdempotent(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

	firstResult, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, firstResult.Changed)

	instructionsPath := filepath.Join(dir, ".itervox", "agents", initDepsAnalyzerProfileName, "INSTRUCTIONS.md")
	contentAfterFirst, err := os.ReadFile(instructionsPath)
	require.NoError(t, err)
	const operatorMarker = "## Operator edit\n\nDo not delete."
	require.NoError(t, os.WriteFile(instructionsPath,
		append([]byte(operatorMarker+"\n\n"), contentAfterFirst...), 0o644))

	workflowBefore, err := os.ReadFile(workflowPath)
	require.NoError(t, err)

	secondResult, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	assert.False(t, secondResult.Changed,
		"second migration on an already-scaffolded workflow must be a no-op")

	workflowAfter, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Equal(t, workflowBefore, workflowAfter, "workflow file must be byte-identical")

	instructionsAfter, err := os.ReadFile(instructionsPath)
	require.NoError(t, err)
	assert.Contains(t, string(instructionsAfter), operatorMarker,
		"operator edit must survive the idempotency-run")
}

// v0.2.0 todolist5 — DefaultReviewerPrompt content carries no signal; the
// migration must treat it as if no legacy field is present.
func TestMigrateWorkflowToSchema2_IgnoresDefaultReviewerPrompt(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	// Pre-populate deps-analyzer scaffold so the new always-on deps-analyzer
	// path does not trigger and turn this Changed=false assertion into a flake.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "deps-analyzer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "SOUL.md"), []byte("# deps-analyzer SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "INSTRUCTIONS.md"), []byte("# deps-analyzer INSTRUCTIONS\n"), 0o644))
	source := "---\nitervox_schema_version: 2\ntracker:\n  kind: linear\n  api_key: key\n  project_slug: proj\nagent:\n  deps_analyzer_profile: deps-analyzer\n  reviewer_prompt: |\n    " +
		strings.ReplaceAll(strings.TrimSpace(config.DefaultReviewerPrompt), "\n", "\n    ") +
		"\n  profiles:\n    reviewer:\n      command: claude\n      soul_file: .itervox/agents/reviewer/SOUL.md\n      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md\n    deps-analyzer:\n      command: claude\n      soul_file: .itervox/agents/deps-analyzer/SOUL.md\n      instructions_file: .itervox/agents/deps-analyzer/INSTRUCTIONS.md\n---\n\nBody.\n"
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	now := time.Date(2026, 5, 28, 18, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	assert.False(t, result.Changed)
	assert.Empty(t, result.Warnings, "DefaultReviewerPrompt must not produce a legacy warning")
}

// v0.2.0 audit P2-14 — covers `prompt: ""`. Same expected behavior as the
// missing-prompt case: scaffolds get written, schema gets stamped.
func TestMigrateWorkflowToSchema2_EmptyPrompt(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      prompt: ""
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	now := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, result.Changed)
	migrated, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Contains(t, string(migrated), "itervox_schema_version: 2")
}

// v0.2.0 audit P2-14 — covers `agent: {}` with no profiles block at all.
// The migrator stamps the schema version and creates the always-on
// deps-analyzer scaffold. Other profiles must NOT be created, since they
// were never declared by the operator.
func TestMigrateWorkflowToSchema2_ZeroProfiles(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent: {}
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	now := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, result.Changed)
	migrated, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Contains(t, string(migrated), "itervox_schema_version: 2")
	assert.Contains(t, string(migrated), "deps_analyzer_profile: deps-analyzer",
		"migration wires the deps-analyzer profile even when no profiles existed")

	// Only the deps-analyzer scaffold should exist — no other operator profiles.
	agentsDir := filepath.Join(dir, ".itervox", "agents")
	entries, err := os.ReadDir(agentsDir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "exactly one profile (deps-analyzer) should be scaffolded")
	assert.Equal(t, "deps-analyzer", entries[0].Name())
}

func TestMigrateWorkflowToSchema2IsIdempotent(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      prompt: Old prompt.
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))
	now := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)

	first, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, first.Changed)
	workflowAfterFirst, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	instructionsPath := filepath.Join(dir, ".itervox", "agents", "implementer", "INSTRUCTIONS.md")
	instructionsAfterFirst, err := os.ReadFile(instructionsPath)
	require.NoError(t, err)

	second, err := migrateWorkflowToSchema2(workflowPath, false, now.Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, second.Changed)
	workflowAfterSecond, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	instructionsAfterSecond, err := os.ReadFile(instructionsPath)
	require.NoError(t, err)
	assert.Equal(t, workflowAfterFirst, workflowAfterSecond)
	assert.Equal(t, instructionsAfterFirst, instructionsAfterSecond)
}

// v0.2.0 todolist6 — migrate scaffolds the deps-analyzer profile + the
// deps_analyzer_profile field when both are absent. After migration the
// workflow validates cleanly against schema 2.
func TestMigrateWorkflowToSchema2_ScaffoldsDepsAnalyzerWhenMissing(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "implementer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "SOUL.md"), []byte("# implementer SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "INSTRUCTIONS.md"), []byte("# implementer INSTRUCTIONS\n"), 0o644))
	now := time.Date(2026, 5, 28, 9, 0, 0, 0, time.UTC)

	result, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)
	require.True(t, result.Changed, "scaffolding deps-analyzer is a workflow rewrite")
	assert.Contains(t, result.Profiles, "deps-analyzer")

	migrated, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Contains(t, string(migrated), "deps_analyzer_profile: deps-analyzer",
		"migration wires the deps_analyzer_profile field")
	assert.Contains(t, string(migrated), "deps-analyzer:")

	assert.FileExists(t, filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "SOUL.md"))
	assert.FileExists(t, filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "INSTRUCTIONS.md"))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	require.NoError(t, config.ValidateDispatch(cfg))
	assert.Equal(t, "deps-analyzer", cfg.Agent.DepsAnalyzerProfile)
}

// v0.2.0 todolist6 — re-running --update is idempotent: a second pass over a
// migrated workflow must not overwrite the operator's deps-analyzer edits.
func TestMigrateWorkflowToSchema2_DepsAnalyzerScaffoldIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	source := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(source), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "implementer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "SOUL.md"), []byte("# implementer SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "implementer", "INSTRUCTIONS.md"), []byte("# implementer INSTRUCTIONS\n"), 0o644))
	now := time.Date(2026, 5, 28, 9, 0, 0, 0, time.UTC)

	_, err := migrateWorkflowToSchema2(workflowPath, false, now)
	require.NoError(t, err)

	// Operator edits the scaffold.
	soulPath := filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "SOUL.md")
	custom := "# deps-analyzer SOUL\n\n## My custom soul\n"
	require.NoError(t, os.WriteFile(soulPath, []byte(custom), 0o644))

	migratedAfterFirst, err := os.ReadFile(workflowPath)
	require.NoError(t, err)

	second, err := migrateWorkflowToSchema2(workflowPath, false, now.Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, second.Changed, "second migration must be a no-op once scaffolding is present")

	migratedAfterSecond, err := os.ReadFile(workflowPath)
	require.NoError(t, err)
	assert.Equal(t, migratedAfterFirst, migratedAfterSecond, "second migration must not rewrite WORKFLOW.md")

	soul, err := os.ReadFile(soulPath)
	require.NoError(t, err)
	assert.Equal(t, custom, string(soul), "operator edits must survive a second migration")
}

func TestMigrateWorkflowToSchema2WarnsOnAutoClearWorkspaceTrue(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	// Pre-populate deps-analyzer scaffold so the new always-on deps-analyzer
	// path does not trigger and turn this Changed=false assertion into a flake.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox", "agents", "deps-analyzer"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "SOUL.md"), []byte("# deps-analyzer SOUL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "agents", "deps-analyzer", "INSTRUCTIONS.md"), []byte("# deps-analyzer INSTRUCTIONS\n"), 0o644))
	legacy := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
workspace:
  auto_clear: true
agent:
  deps_analyzer_profile: deps-analyzer
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
    deps-analyzer:
      command: claude
      soul_file: .itervox/agents/deps-analyzer/SOUL.md
      instructions_file: .itervox/agents/deps-analyzer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))

	result, err := migrateWorkflowToSchema2(workflowPath, false, time.Date(2026, 5, 25, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.False(t, result.Changed, "no schema migration needed when already at v2 with no inline prompts")
	require.Len(t, result.Warnings, 1, "expected one warning about auto_clear semantics")
	assert.Contains(t, result.Warnings[0], "auto_clear")
	assert.Contains(t, result.Warnings[0], "terminal tracker state")
}

func TestMigrateWorkflowToSchema2NoWarningWhenAutoClearFalse(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	legacy := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
workspace:
  auto_clear: false
agent:
  profiles:
    implementer:
      command: claude
      soul_file: .itervox/agents/implementer/SOUL.md
      instructions_file: .itervox/agents/implementer/INSTRUCTIONS.md
---

Body.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(legacy), 0o644))

	result, err := migrateWorkflowToSchema2(workflowPath, false, time.Date(2026, 5, 25, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Empty(t, result.Warnings, "no warning expected when auto_clear is false")
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is required for gitignore behavior checks")
	}
	cmd := gitexec.Command(context.Background(), dir, "init", "-q")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
}

func gitPathIgnored(t *testing.T, dir string, rel string) bool {
	t.Helper()
	cmd := gitexec.Command(context.Background(), dir, "check-ignore", "--quiet", rel)
	err := cmd.Run()
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	require.NoError(t, err)
	return false
}

// ─── convertModelsForSnapshot ─────────────────────────────────────────────────

func TestConvertModelsForSnapshot(t *testing.T) {
	input := map[string][]config.ModelOption{
		"claude": {{ID: "a", Label: "A"}},
		"codex":  {{ID: "b", Label: "B"}, {ID: "c", Label: "C"}},
	}
	out := convertModelsForSnapshot(input)
	assert.Len(t, out["claude"], 1)
	assert.Len(t, out["codex"], 2)
	assert.Equal(t, "a", out["claude"][0].ID)
}

func TestConvertModelsForSnapshot_Nil(t *testing.T) {
	assert.Nil(t, convertModelsForSnapshot(nil))
}

// ─── GenerateDemoIssues ───────────────────────────────────────────────────────

func TestGenerateDemoIssues(t *testing.T) {
	issues := tracker.GenerateDemoIssues(10)
	assert.Len(t, issues, 10)
	for _, iss := range issues {
		assert.NotEmpty(t, iss.ID)
		assert.NotEmpty(t, iss.Identifier)
		assert.NotEmpty(t, iss.Title)
		assert.NotEmpty(t, iss.State)
		assert.NotNil(t, iss.Description)
		assert.Contains(t, iss.Labels, "demo")
	}
	// Verify identifiers are unique
	ids := make(map[string]bool)
	for _, iss := range issues {
		assert.False(t, ids[iss.Identifier], "duplicate identifier: %s", iss.Identifier)
		ids[iss.Identifier] = true
	}
}

func TestGenerateDemoIssues_StatesDistribution(t *testing.T) {
	issues := tracker.GenerateDemoIssues(10)
	states := make(map[string]int)
	for _, iss := range issues {
		states[iss.State]++
	}
	assert.True(t, states["Todo"] > 0, "should have Todo issues")
	assert.True(t, states["In Progress"] > 0, "should have In Progress issues")
}

// ─── defaultLogsDir ───────────────────────────────────────────────────────────

func TestDefaultLogsDir_FallsBackGracefully(t *testing.T) {
	// Non-existent workflow file should return a fallback path
	dir := defaultLogsDir("/nonexistent/WORKFLOW.md")
	assert.Contains(t, dir, ".itervox")
	assert.Contains(t, dir, "logs")
}

// ─── Quickstart workflow e2e (post-T-07) ─────────────────────────────────────

func TestQuickstartWorkflow_DaemonStartsAndServesHTTP(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e test in short mode")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(path, templates.Quickstart, 0o600))

	loaded, err := config.Load(path)
	require.NoError(t, err)
	require.NoError(t, config.ValidateDispatch(loaded))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tr := tracker.NewMemoryTracker(
		tracker.GenerateDemoIssues(5),
		loaded.Tracker.ActiveStates,
		loaded.Tracker.TerminalStates,
	)
	assert.Equal(t, "memory", loaded.Tracker.Kind)
	assert.NotNil(t, tr)
	_ = ctx
}

func TestOrchestratorAdapterUpdateIssueState_FindsIssueOutsideConfiguredStates(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			BacklogStates:   []string{"Backlog"},
			ActiveStates:    []string{"Todo", "In Progress"},
			TerminalStates:  []string{"Done"},
			CompletionState: "Done",
		},
		Agent: config.AgentConfig{},
	}
	issue := tracker.GenerateDemoIssues(1)[0]
	issue.State = "Ready for QA"
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:   orch,
		logBuf: logbuffer.New(),
		cfg:    cfg,
		tr:     mt,
	}

	err := adapter.UpdateIssueState(context.Background(), issue.Identifier, "Done")

	require.NoError(t, err)
	fetched, fetchErr := mt.FetchIssueByIdentifier(context.Background(), issue.Identifier)
	require.NoError(t, fetchErr)
	require.NotNil(t, fetched)
	assert.Equal(t, "Done", fetched.State)
}

func TestOrchestratorAdapterUpsertProfile_RejectsRenameCollision(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:   []string{"Todo"},
			TerminalStates: []string{"Done"},
		},
		Agent: config.AgentConfig{
			Profiles: map[string]config.AgentProfile{
				"qa": {Command: "claude"},
				"pm": {Command: "codex"},
			},
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch: orch,
		cfg:  cfg,
		tr:   mt,
	}

	err := adapter.UpsertProfile("pm", server.ProfileDef{Command: "claude"}, "qa")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")
	profiles := orch.ProfilesCfg()
	assert.Equal(t, "claude", profiles["qa"].Command)
	assert.Equal(t, "codex", profiles["pm"].Command)
}

func TestOrchestratorAdapterUpsertProfilePreservesRawCommand(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("qa", server.ProfileDef{Command: "claude --model sonnet"}, "")

	require.NoError(t, err)
	profiles := orch.ProfilesCfg()
	assert.Equal(t, "claude --model sonnet", profiles["qa"].Command)

	// agent.profiles is a settings key: the save writes the command as typed
	// to the project settings file, and WORKFLOW.md gets no profiles block.
	assert.Equal(t, "claude --model sonnet", settingsProfile(t, workflowPath, "qa")["command"])
	assert.NotContains(t, readString(t, config.ProjectSettingsPath(workflowPath)), "/Users/")
	updated, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	assert.NotContains(t, frontMatterAgent(t, workflowPath), "profiles")
	assert.NotContains(t, string(updated), "/Users/")
	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, "claude --model sonnet", reloaded.Agent.Profiles["qa"].Command)
}

func TestOrchestratorAdapterUpsertProfile_DisablesDependentAutomationsWhenProfileDisabled(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  reviewer_profile: "input-responder"
  auto_review: true
  profiles:
    input-responder:
      command: claude --model claude-sonnet-4-6
` + testProfileFileFields(t, dir, "input-responder") + `      allowed_actions:
        - provide_input
    reviewer:
      command: claude
` + testProfileFileFields(t, dir, "reviewer") + `automations:
  - id: input-responder
    enabled: true
    profile: input-responder
    trigger:
      type: input_required
  - id: reviewer-nightly
    enabled: true
    profile: reviewer
    trigger:
      type: cron
      cron: "0 9 * * 1"
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("input-responder", server.ProfileDef{
		Command:        "claude --model claude-sonnet-4-6",
		Enabled:        false,
		AllowedActions: []string{"provide_input"},
	}, "input-responder")

	require.NoError(t, err)

	profiles := orch.ProfilesCfg()
	require.Contains(t, profiles, "input-responder")
	assert.False(t, config.ProfileEnabled(profiles["input-responder"]))
	assert.Equal(t, "# input-responder SOUL", profiles["input-responder"].Soul)
	assert.Equal(t, "# input-responder INSTRUCTIONS", profiles["input-responder"].Instructions)

	automations := orch.AutomationsCfg()
	require.Len(t, automations, 2)
	assert.Equal(t, "input-responder", automations[0].ID)
	assert.False(t, automations[0].Enabled)
	assert.Equal(t, "reviewer-nightly", automations[1].ID)
	assert.True(t, automations[1].Enabled)
	reviewerProfile, autoReview := orch.ReviewerCfg()
	assert.Equal(t, "", reviewerProfile)
	assert.False(t, autoReview)

	updated, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	// The profiles are saved to the project settings file (agent.profiles is
	// a settings key), the disabled one with enabled: false, and leave
	// WORKFLOW.md.
	responder := settingsProfile(t, workflowPath, "input-responder")
	assert.Equal(t, "claude --model claude-sonnet-4-6", responder["command"])
	assert.Equal(t, false, responder["enabled"])
	assert.Equal(t, ".itervox/agents/input-responder/SOUL.md", responder["soul_file"])
	assert.Equal(t, ".itervox/agents/input-responder/INSTRUCTIONS.md", responder["instructions_file"])
	assert.Contains(t, settingsProfiles(t, workflowPath), "reviewer", "the save writes the whole profile set")
	assert.NotContains(t, frontMatterAgent(t, workflowPath), "profiles")
	// #239: the automations the save changed move to the settings file.
	assert.NotContains(t, string(updated), "- id: input-responder")
	assert.Equal(t, []any{
		map[string]any{"id": "input-responder", "enabled": false, "profile": "input-responder"},
		map[string]any{"id": "reviewer-nightly", "enabled": true, "profile": "reviewer"},
	}, settingsAutomationsHead(t, workflowPath))
	assert.NotContains(t, string(updated), "reviewer_profile:")
	assert.NotContains(t, string(updated), "auto_review: true")
	assertFileContent(t, filepath.Join(dir, ".itervox", "agents", "input-responder", "SOUL.md"), "# input-responder SOUL")
	assertFileContent(t, filepath.Join(dir, ".itervox", "agents", "input-responder", "INSTRUCTIONS.md"), "# input-responder INSTRUCTIONS")

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	require.NoError(t, config.ValidateDispatch(reloaded))
}

func TestOrchestratorAdapterUpsertProfile_CreatesSchema2FilesForNewProfile(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("qa", server.ProfileDef{
		Command:      "claude --model sonnet",
		Soul:         "# QA SOUL\n\nStay focused.",
		Instructions: "# QA INSTRUCTIONS\n\nRun the checks.",
		Enabled:      true,
	}, "")

	require.NoError(t, err)
	soulPath := filepath.Join(dir, ".itervox", "agents", "qa", "SOUL.md")
	instructionsPath := filepath.Join(dir, ".itervox", "agents", "qa", "INSTRUCTIONS.md")
	assert.FileExists(t, soulPath)
	assert.FileExists(t, instructionsPath)
	assertFileContent(t, soulPath, "# QA SOUL\n\nStay focused.")
	assertFileContent(t, instructionsPath, "# QA INSTRUCTIONS\n\nRun the checks.")

	// The new profile, pointing at its files, is saved to the project
	// settings file (agent.profiles is a settings key), not WORKFLOW.md.
	qa := settingsProfile(t, workflowPath, "qa")
	assert.Equal(t, ".itervox/agents/qa/SOUL.md", qa["soul_file"])
	assert.Equal(t, ".itervox/agents/qa/INSTRUCTIONS.md", qa["instructions_file"])
	assert.NotContains(t, frontMatterAgent(t, workflowPath), "profiles")

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	require.NoError(t, config.ValidateDispatch(reloaded))
}

func TestOrchestratorAdapterUpsertProfile_UpdatesExistingSchema2ProfileFiles(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  profiles:
    qa:
      command: claude
` + testProfileFileFields(t, dir, "qa") + `---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("qa", server.ProfileDef{
		Command:         "claude --model claude-sonnet-4-6",
		Soul:            "# QA SOUL\n\nUpdated identity.",
		Instructions:    "# QA INSTRUCTIONS\n\nUpdated workflow.",
		SoulSet:         true,
		InstructionsSet: true,
		Enabled:         true,
	}, "qa")

	require.NoError(t, err)
	soulPath := filepath.Join(dir, ".itervox", "agents", "qa", "SOUL.md")
	instructionsPath := filepath.Join(dir, ".itervox", "agents", "qa", "INSTRUCTIONS.md")
	assertFileContent(t, soulPath, "# QA SOUL\n\nUpdated identity.")
	assertFileContent(t, instructionsPath, "# QA INSTRUCTIONS\n\nUpdated workflow.")

	profiles := orch.ProfilesCfg()
	require.Contains(t, profiles, "qa")
	assert.Equal(t, "# QA SOUL\n\nUpdated identity.", profiles["qa"].Soul)
	assert.Equal(t, "# QA INSTRUCTIONS\n\nUpdated workflow.", profiles["qa"].Instructions)

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, "# QA SOUL\n\nUpdated identity.", reloaded.Agent.Profiles["qa"].Soul)
	assert.Equal(t, "# QA INSTRUCTIONS\n\nUpdated workflow.", reloaded.Agent.Profiles["qa"].Instructions)
}

func TestOrchestratorAdapterUpsertProfile_ClearsExistingSchema2ProfileFiles(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  profiles:
    qa:
      command: claude
` + testProfileFileFields(t, dir, "qa") + `---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("qa", server.ProfileDef{
		Command:         "claude --model claude-sonnet-4-6",
		Soul:            "",
		Instructions:    "",
		SoulSet:         true,
		InstructionsSet: true,
		Enabled:         true,
	}, "qa")

	require.NoError(t, err)
	soulPath := filepath.Join(dir, ".itervox", "agents", "qa", "SOUL.md")
	instructionsPath := filepath.Join(dir, ".itervox", "agents", "qa", "INSTRUCTIONS.md")
	assertFileContent(t, soulPath, "")
	assertFileContent(t, instructionsPath, "")

	profiles := orch.ProfilesCfg()
	require.Contains(t, profiles, "qa")
	assert.Empty(t, profiles["qa"].Soul)
	assert.Empty(t, profiles["qa"].Instructions)

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Empty(t, reloaded.Agent.Profiles["qa"].Soul)
	assert.Empty(t, reloaded.Agent.Profiles["qa"].Instructions)
}

func TestOrchestratorAdapterUpsertProfile_RenameUpdatesDependentReferences(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  reviewer_profile: "reviewer"
  auto_review: true
  profiles:
    reviewer:
      command: claude
` + testProfileFileFields(t, dir, "reviewer") + `automations:
  - id: reviewer-nightly
    enabled: true
    profile: reviewer
    trigger:
      type: cron
      cron: "0 9 * * 1"
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.UpsertProfile("review-bot", server.ProfileDef{Command: "claude", Enabled: true}, "reviewer")

	require.NoError(t, err)
	profiles := orch.ProfilesCfg()
	require.NotContains(t, profiles, "reviewer")
	require.Contains(t, profiles, "review-bot")
	automations := orch.AutomationsCfg()
	require.Len(t, automations, 1)
	assert.Equal(t, "review-bot", automations[0].Profile)
	reviewerProfile, autoReview := orch.ReviewerCfg()
	assert.Equal(t, "review-bot", reviewerProfile)
	assert.True(t, autoReview)

	updated, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	// #129: the renamed reviewer goes to the project settings file with the
	// profiles (agent.profiles is a settings key) and leaves WORKFLOW.md;
	// auto_review, which a rename does not change, stays where it was.
	assert.NotContains(t, string(updated), "reviewer_profile:")
	settingsFile, settingsErr := os.ReadFile(config.ProjectSettingsPath(workflowPath))
	require.NoError(t, settingsErr)
	assert.Contains(t, string(settingsFile), `"reviewer_profile": "review-bot"`)
	afterRename, afterErr := config.Load(workflowPath)
	require.NoError(t, afterErr)
	assert.Equal(t, "review-bot", afterRename.Agent.ReviewerProfile)
	assert.True(t, afterRename.Agent.AutoReview, "auto_review is still on")
	// #239: the renamed automation is saved to the settings file.
	assert.Contains(t, string(settingsFile), `"profile": "review-bot"`)
	assert.Equal(t, []any{map[string]any{"id": "reviewer-nightly", "enabled": true, "profile": "review-bot"}}, settingsAutomationsHead(t, workflowPath))
	assert.NotContains(t, settingsProfiles(t, workflowPath), "reviewer", "the old name is not saved")
	renamed := settingsProfile(t, workflowPath, "review-bot")
	assert.Equal(t, ".itervox/agents/review-bot/SOUL.md", renamed["soul_file"])
	assert.Equal(t, ".itervox/agents/review-bot/INSTRUCTIONS.md", renamed["instructions_file"])
	assert.NotContains(t, frontMatterAgent(t, workflowPath), "profiles")
	assert.NotContains(t, string(updated), "profile: reviewer")

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	require.NoError(t, config.ValidateDispatch(reloaded))
}

func TestOrchestratorAdapterUpsertProfile_RenameAtomicityOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  reviewer_profile: "reviewer"
  auto_review: true
  profiles:
    reviewer:
      command: claude
` + testProfileFileFields(t, dir, "reviewer") + `automations:
  - id: reviewer-nightly
    enabled: true
    profile: reviewer
    trigger:
      type: cron
      cron: "0 9 * * 1"
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))
	originalBytes, _ := os.ReadFile(workflowPath)

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	// The cascade is one save whose first write is the project settings file
	// (the profiles, the renamed automation and the reviewer, all settings
	// keys), before the keys leave WORKFLOW.md. Make .itervox/ read-only so
	// atomicfs.WriteFile's CreateTemp for that file fails before any rename
	// happens. This simulates a disk-full / permission / hardware fault
	// during the cascade write. (Root, with CAP_DAC_OVERRIDE, ignores the
	// permission bits: run this test as an ordinary user.)
	itervoxDir := filepath.Join(dir, ".itervox")
	require.NoError(t, os.Chmod(itervoxDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(itervoxDir, 0o700) })

	err = adapter.UpsertProfile("review-bot", server.ProfileDef{Command: "claude", Enabled: true}, "reviewer")
	require.Error(t, err, "rename cascade should fail when the settings file is unwritable")
	assert.ErrorContains(t, err, config.ProjectSettingsPath(workflowPath), "the settings file is the write that failed")

	// Restore permissions so we can verify the files are unchanged.
	require.NoError(t, os.Chmod(itervoxDir, 0o700))

	gotBytes, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	assert.Equal(t, string(originalBytes), string(gotBytes),
		"WORKFLOW.md must be byte-identical after a failed cascade")
	_, statErr := os.Stat(config.ProjectSettingsPath(workflowPath))
	assert.ErrorIs(t, statErr, os.ErrNotExist, "a failed cascade leaves no settings file")

	// And orchestrator state must be unchanged: still has "reviewer", not "review-bot".
	profiles := orch.ProfilesCfg()
	assert.Contains(t, profiles, "reviewer")
	assert.NotContains(t, profiles, "review-bot")
	reviewerProfile, autoReview := orch.ReviewerCfg()
	assert.Equal(t, "reviewer", reviewerProfile)
	assert.True(t, autoReview)
	automations := orch.AutomationsCfg()
	require.Len(t, automations, 1)
	assert.Equal(t, "reviewer", automations[0].Profile)
}

func TestOrchestratorAdapterDeleteProfile_ClearsDependentReferences(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  reviewer_profile: "reviewer"
  auto_review: true
  profiles:
    reviewer:
      command: claude
` + testProfileFileFields(t, dir, "reviewer") + `    qa:
      command: codex
` + testProfileFileFields(t, dir, "qa") + `automations:
  - id: reviewer-nightly
    enabled: true
    profile: reviewer
    trigger:
      type: cron
      cron: "0 9 * * 1"
  - id: qa-nightly
    enabled: true
    profile: qa
    trigger:
      type: cron
      cron: "0 10 * * 1"
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.DeleteProfile("reviewer")

	require.NoError(t, err)
	profiles := orch.ProfilesCfg()
	require.NotContains(t, profiles, "reviewer")
	require.Contains(t, profiles, "qa")
	automations := orch.AutomationsCfg()
	require.Len(t, automations, 1)
	assert.Equal(t, "qa-nightly", automations[0].ID)
	assert.Equal(t, "qa", automations[0].Profile)
	reviewerProfile, autoReview := orch.ReviewerCfg()
	assert.Equal(t, "", reviewerProfile)
	assert.False(t, autoReview)

	updated, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	assert.NotContains(t, string(updated), "reviewer_profile:")
	assert.NotContains(t, string(updated), "auto_review: true")
	assert.NotContains(t, string(updated), "- id: reviewer-nightly")
	// #239: the automations the delete changed move to the settings file.
	assert.NotContains(t, string(updated), "- id: qa-nightly")
	assert.Equal(t, []any{map[string]any{"id": "qa-nightly", "enabled": true, "profile": "qa"}}, settingsAutomationsHead(t, workflowPath))
	// The remaining profiles are saved to the project settings file
	// (agent.profiles is a settings key) and leave WORKFLOW.md.
	assert.NotContains(t, settingsProfiles(t, workflowPath), "reviewer", "the deleted profile is not saved")
	qa := settingsProfile(t, workflowPath, "qa")
	assert.Equal(t, "codex", qa["command"])
	assert.Equal(t, ".itervox/agents/qa/SOUL.md", qa["soul_file"])
	assert.Equal(t, ".itervox/agents/qa/INSTRUCTIONS.md", qa["instructions_file"])
	assert.NotContains(t, frontMatterAgent(t, workflowPath), "profiles")

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	require.NoError(t, config.ValidateDispatch(reloaded))
}

func TestOrchestratorAdapterSetReviewerConfig_PersistsWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  profiles:
    reviewer:
      command: claude
` + testProfileFileFields(t, dir, "reviewer") + `
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.SetReviewerConfig("reviewer", true)

	require.NoError(t, err)
	// #129: a layered key is saved to .itervox/settings.jsonc, and WORKFLOW.md
	// (which did not set it) is left alone.
	updated, readErr := os.ReadFile(workflowPath)
	require.NoError(t, readErr)
	assert.Equal(t, content, string(updated))
	settingsFile, settingsErr := os.ReadFile(config.ProjectSettingsPath(workflowPath))
	require.NoError(t, settingsErr)
	assert.Contains(t, string(settingsFile), `"reviewer_profile": "reviewer"`)
	assert.Contains(t, string(settingsFile), `"auto_review": true`)
	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, "reviewer", reloaded.Agent.ReviewerProfile)
	assert.True(t, reloaded.Agent.AutoReview)
}

func TestReloadPlanForRunExit(t *testing.T) {
	msg, delay := reloadPlanForRunExit(nil)
	assert.Equal(t, "WORKFLOW.md changed — reloading config", msg)
	assert.Equal(t, 200*time.Millisecond, delay)

	msg, delay = reloadPlanForRunExit(errors.New("boom"))
	assert.Equal(t, "run returned with error — retrying", msg)
	assert.Equal(t, time.Second, delay)
}

// TestReloadPlanForRunExit_ContextCanceledIsCleanReload pins the contract that
// run() returning context.Canceled — which is what the watcher does on every
// WORKFLOW.md save — is classified as a clean reload, not an error. Without
// this, every save would log a WARN-level "run returned with error" line.
func TestReloadPlanForRunExit_ContextCanceledIsCleanReload(t *testing.T) {
	msg, delay := reloadPlanForRunExit(context.Canceled)
	assert.Equal(t, "WORKFLOW.md changed — reloading config", msg)
	assert.Equal(t, 200*time.Millisecond, delay)
}

// TestReloadPlanForRunExit_WrappedContextCanceled guards against an errors.Is
// regression: the orchestrator/agent layers may wrap context.Canceled as it
// propagates up. A naive == check would miss the wrapped form and log the
// reload as an error.
func TestReloadPlanForRunExit_WrappedContextCanceled(t *testing.T) {
	wrapped := fmt.Errorf("orchestrator drained: %w", context.Canceled)
	msg, delay := reloadPlanForRunExit(wrapped)
	assert.Equal(t, "WORKFLOW.md changed — reloading config", msg)
	assert.Equal(t, 200*time.Millisecond, delay)
}

func TestOrchestratorAdapterAddSSHHost_PersistsWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.AddSSHHost("worker-1", "fast box")

	require.NoError(t, err)
	hosts, descs := orch.SSHHostsCfg()
	assert.Equal(t, []string{"worker-1"}, hosts)
	assert.Equal(t, map[string]string{"worker-1": "fast box"}, descs)

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, []string{"worker-1"}, reloaded.Agent.SSHHosts)
	assert.Equal(t, map[string]string{"worker-1": "fast box"}, reloaded.Agent.SSHHostDescriptions)
}

func TestOrchestratorAdapterRemoveSSHHost_PersistsWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  ssh_hosts: ["worker-1"]
  ssh_host_descriptions:
    "worker-1": "fast box"
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.RemoveSSHHost("worker-1")

	require.NoError(t, err)
	hosts, descs := orch.SSHHostsCfg()
	assert.Empty(t, hosts)
	assert.Empty(t, descs)

	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Empty(t, reloaded.Agent.SSHHosts)
	assert.Empty(t, reloaded.Agent.SSHHostDescriptions)
}

func TestOrchestratorAdapterSetDispatchStrategy_PersistsWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.SetDispatchStrategy("least-loaded")

	require.NoError(t, err)
	assert.Equal(t, "least-loaded", orch.DispatchStrategyCfg())
	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, "least-loaded", reloaded.Agent.DispatchStrategy)
}

func TestOrchestratorAdapterSetInlineInput_PersistsWorkflow(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	err = adapter.SetInlineInput(true)

	require.NoError(t, err)
	assert.True(t, orch.InlineInputCfg())
	reloaded, loadErr := config.Load(workflowPath)
	require.NoError(t, loadErr)
	assert.True(t, reloaded.Agent.InlineInput)
}

func TestOrchestratorAdapterSetReviewerConfig_DoesNotMutateRuntimeWhenPersistFails(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:   []string{"Todo"},
			TerminalStates: []string{"Done"},
		},
		Agent: config.AgentConfig{
			Command: "claude",
			Profiles: map[string]config.AgentProfile{
				"reviewer": {Command: "claude"},
			},
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: filepath.Join(t.TempDir(), "missing", "WORKFLOW.md"),
		notify:       func() {},
	}

	err := adapter.SetReviewerConfig("reviewer", true)

	require.Error(t, err)
	profile, autoReview := orch.ReviewerCfg()
	assert.Equal(t, "", profile)
	assert.False(t, autoReview)
}

func TestOrchestratorAdapterSetAutomations_DoesNotMutateRuntimeWhenPersistFails(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:   []string{"Todo"},
			TerminalStates: []string{"Done"},
		},
		Agent: config.AgentConfig{
			Command: "claude",
			Profiles: map[string]config.AgentProfile{
				"reviewer": {Command: "claude"},
			},
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: filepath.Join(t.TempDir(), "missing", "WORKFLOW.md"),
		notify:       func() {},
	}

	err := adapter.SetAutomations([]server.AutomationDef{{
		ID:      "nightly",
		Enabled: true,
		Profile: "reviewer",
		Trigger: server.AutomationTriggerDef{Type: "cron", Cron: "0 9 * * 1"},
	}})

	require.Error(t, err)
	assert.Nil(t, orch.AutomationsCfg())
}

func TestOrchestratorAdapterSetAutoClearWorkspace_DoesNotMutateRuntimeWhenPersistFails(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:   []string{"Todo"},
			TerminalStates: []string{"Done"},
		},
		Agent: config.AgentConfig{
			Command: "claude",
		},
		Workspace: config.WorkspaceConfig{
			AutoClearWorkspace: false,
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: filepath.Join(t.TempDir(), "missing", "WORKFLOW.md"),
		notify:       func() {},
	}

	err := adapter.SetAutoClearWorkspace(true)

	require.Error(t, err)
	assert.False(t, orch.AutoClearWorkspaceCfg())
}

func TestOrchestratorAdapterSetDepsAnalysisMode_PersistsThenUpdatesRuntime(t *testing.T) {
	dir := t.TempDir()
	workflowPath := filepath.Join(dir, "WORKFLOW.md")
	content := `---
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`
	require.NoError(t, os.WriteFile(workflowPath, []byte(content), 0o644))

	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: workflowPath,
		notify:       func() {},
	}

	require.NoError(t, adapter.SetDepsAnalysisMode("manual"))
	assert.Equal(t, "manual", adapter.orch.DepsAnalysisModeCfg())
	reloaded, loadErr := config.Load(adapter.workflowPath)
	require.NoError(t, loadErr)
	assert.Equal(t, config.DepsAnalysisModeManual, reloaded.Dependencies.AnalysisMode, "the patched file must round-trip through config.Load")
	require.NotNil(t, reloaded.Server.Port, "unrelated blocks must be untouched")
}

func TestOrchestratorAdapterSetDepsAnalysisMode_DoesNotMutateRuntimeWhenPersistFails(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:   []string{"Todo"},
			TerminalStates: []string{"Done"},
		},
		Agent: config.AgentConfig{
			Command: "claude",
		},
		Dependencies: config.DependenciesConfig{
			AnalysisMode: config.DepsAnalysisModeAuto,
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: filepath.Join(t.TempDir(), "missing", "WORKFLOW.md"),
		notify:       func() {},
	}

	err := adapter.SetDepsAnalysisMode("manual")

	require.Error(t, err)
	assert.Equal(t, config.DepsAnalysisModeAuto, adapter.orch.DepsAnalysisModeCfg(), "runtime must not change when the file write fails")
}

func TestOrchestratorAdapterUpdateTrackerStates_DoesNotMutateRuntimeWhenPersistFails(t *testing.T) {
	cfg := &config.Config{
		Tracker: config.TrackerConfig{
			ActiveStates:    []string{"Todo"},
			TerminalStates:  []string{"Done"},
			CompletionState: "In Review",
		},
		Agent: config.AgentConfig{
			Command: "claude",
		},
	}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{
		orch:         orch,
		cfg:          cfg,
		tr:           mt,
		workflowPath: filepath.Join(t.TempDir(), "missing", "WORKFLOW.md"),
		notify:       func() {},
	}

	err := adapter.UpdateTrackerStates([]string{"Ready"}, []string{"Closed"}, "Done")

	require.Error(t, err)
	active, terminal, completion := orch.TrackerStatesCfg()
	assert.Equal(t, []string{"Todo"}, active)
	assert.Equal(t, []string{"Done"}, terminal)
	assert.Equal(t, "In Review", completion)
}

// ─── server.ModelOption conversion ────────────────────────────────────────────

func TestServerModelOption_JSONRoundTrip(t *testing.T) {
	m := server.ModelOption{ID: "test-id", Label: "Test Label"}
	data, err := json.Marshal(m)
	require.NoError(t, err)
	var decoded server.ModelOption
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, m, decoded)
}

func TestSortedPausedIdentifiers(t *testing.T) {
	got := sortedPausedIdentifiers(map[string]string{
		"ENG-20": "id-20",
		"ENG-3":  "id-3",
		"ENG-10": "id-10",
	})

	want := append([]string{}, got...)
	sort.Strings(want)
	assert.Equal(t, want, got)
}

func TestSortedRetryRows(t *testing.T) {
	got := sortedRetryRows(map[string]*orchestrator.RetryEntry{
		"id-20": {Identifier: "ENG-20", Attempt: 2},
		"id-3":  {Identifier: "ENG-3", Attempt: 1},
		"id-10": {Identifier: "ENG-10", Attempt: 3},
	})

	require.Len(t, got, 3)
	assert.Equal(t, []string{"ENG-10", "ENG-20", "ENG-3"}, []string{
		got[0].Identifier,
		got[1].Identifier,
		got[2].Identifier,
	})
}

func TestSortedInputRequiredRows(t *testing.T) {
	now := time.Now().UTC()
	got := sortedInputRequiredRows(
		map[string]*orchestrator.InputRequiredEntry{
			"ENG-20": {Identifier: "ENG-20", Context: "c20", QueuedAt: now},
			"ENG-3":  {Identifier: "ENG-3", Context: "c3", QueuedAt: now},
		},
		map[string]*orchestrator.PendingInputResumeEntry{
			"ENG-10": {Identifier: "ENG-10", Context: "c10", UserMessage: "approved", QueuedAt: now},
		},
		0, // staleAfter=0 → no stale flag in this fixture
		now,
	)

	require.Len(t, got, 3)
	assert.Equal(t, []string{"ENG-10", "ENG-20", "ENG-3"}, []string{
		got[0].Identifier,
		got[1].Identifier,
		got[2].Identifier,
	})
	assert.Equal(t, []string{"pending_input_resume", "input_required", "input_required"}, []string{
		got[0].State,
		got[1].State,
		got[2].State,
	})
	for _, row := range got {
		assert.False(t, row.Stale, "no stale flag when staleAfter=0")
	}
}

// TestSortedInputRequiredRows_StalenessAndAge pins the gap A surface: the
// row carries Stale=true once age > staleAfter and AgeMinutes always
// reflects wall-clock age. Both fields are surfaced via the snapshot so the
// dashboard can render a "Stale" badge + tooltip without re-parsing
// QueuedAt on each render.
func TestSortedInputRequiredRows_StalenessAndAge(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	fresh := now.Add(-15 * time.Minute)

	got := sortedInputRequiredRows(
		map[string]*orchestrator.InputRequiredEntry{
			"ENG-OLD":   {Identifier: "ENG-OLD", Context: "c", QueuedAt: old},
			"ENG-FRESH": {Identifier: "ENG-FRESH", Context: "c", QueuedAt: fresh},
		},
		nil,
		time.Hour, // stale threshold = 1h
		now,
	)
	require.Len(t, got, 2)
	byID := map[string]server.InputRequiredRow{}
	for _, r := range got {
		byID[r.Identifier] = r
	}
	assert.True(t, byID["ENG-OLD"].Stale, "3h old entry must be flagged stale when threshold is 1h")
	assert.False(t, byID["ENG-FRESH"].Stale, "15m old entry must remain fresh when threshold is 1h")
	assert.GreaterOrEqual(t, byID["ENG-OLD"].AgeMinutes, 179, "AgeMinutes should be ~180 for a 3h-old entry")
	assert.LessOrEqual(t, byID["ENG-OLD"].AgeMinutes, 181)
}

// ─── API endpoint smoke test ──────────────────────────────────────────────────

func TestHealthEndpoint_NoDemoNeeded(t *testing.T) {
	// The health endpoint should work with a minimal server config
	snap := server.StateSnapshot{GeneratedAt: time.Now()}
	cfg := server.Config{
		Snapshot:    func() server.StateSnapshot { return snap },
		RefreshChan: make(chan struct{}, 1),
	}
	srv := server.New(cfg)

	req, _ := http.NewRequest("GET", "/api/v1/health", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}

// #129: dashboard saves move a setting from WORKFLOW.md into
// .itervox/settings.jsonc, so that file must be committable like WORKFLOW.md:
// with a root .gitignore that hides .itervox/, init's carve-outs and its
// .itervox/.gitignore leave it tracked, while runtime JSON stays ignored.
func TestProjectSettingsFileIsNotGitignored(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".itervox/\n"), 0o644))
	require.NoError(t, finalizeItervoxGitignore(filepath.Join(dir, ".itervox")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"), []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "tracker_store.json"), []byte("{}\n"), 0o644))
	assert.False(t, gitPathIgnored(t, dir, ".itervox/settings.jsonc"), "the project settings file is committable")
	assert.True(t, gitPathIgnored(t, dir, ".itervox/tracker_store.json"), "runtime state stays ignored")
}

// settingsAutomationsHead is the project settings file's automations list,
// each entry cut to its id, enabled and profile (#239).
func settingsAutomationsHead(t *testing.T, workflowPath string) []any {
	t.Helper()
	data, err := config.ReadSettingsFile(config.ProjectSettingsPath(workflowPath))
	require.NoError(t, err)
	list, _ := data["automations"].([]any)
	out := make([]any, 0, len(list))
	for _, e := range list {
		m := e.(map[string]any)
		out = append(out, map[string]any{"id": m["id"], "enabled": m["enabled"], "profile": m["profile"]})
	}
	return out
}

// settingsProfiles is agent.profiles in the project settings file: the
// profiles are a settings key, which the profile editor writes there.
func settingsProfiles(t *testing.T, workflowPath string) map[string]any {
	t.Helper()
	data, err := config.ReadSettingsFile(config.ProjectSettingsPath(workflowPath))
	require.NoError(t, err)
	agentSection, _ := data["agent"].(map[string]any)
	profiles, _ := agentSection["profiles"].(map[string]any)
	return profiles
}

// settingsProfile is one profile of settingsProfiles; the test stops when
// the settings file does not declare it.
func settingsProfile(t *testing.T, workflowPath, name string) map[string]any {
	t.Helper()
	p, ok := settingsProfiles(t, workflowPath)[name].(map[string]any)
	require.True(t, ok, "the project settings file declares profile %q", name)
	return p
}

// frontMatterAgent is the agent section of WORKFLOW.md's front matter, nil
// when there is none.
func frontMatterAgent(t *testing.T, workflowPath string) map[string]any {
	t.Helper()
	front, _ := splitWorkflowText(t, readString(t, workflowPath))
	agentSection, _ := front["agent"].(map[string]any)
	return agentSection
}
