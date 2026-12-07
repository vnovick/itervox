package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/rules"
	"github.com/vnovick/itervox/internal/tracker"
)

// packTurn is what the recording runner saw during one turn.
type packTurn struct {
	command string
	prompt  string
	env     agent.RunEnv
	// files maps a worktree-relative path to its content (or "<absent>")
	// at the time of the turn.
	files map[string]string
	// mcpConfig is the --mcp-config file's content during the turn.
	mcpConfig string
}

// packRecordingRunner records each turn; result, when set, decides it.
type packRecordingRunner struct {
	mu     sync.Mutex
	ws     string
	watch  []string
	turns  []packTurn
	result func(ctx context.Context) (agent.TurnResult, error)
	// inputRequired is the input-required entry the run's exit carried.
	inputRequired *InputRequiredEntry
}

func (r *packRecordingRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, prompt, _, command, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	turn := packTurn{command: command, prompt: prompt, env: agent.RunEnvFrom(ctx), files: map[string]string{}}
	for _, rel := range r.watch {
		data, err := os.ReadFile(filepath.Join(r.ws, filepath.FromSlash(rel)))
		if err != nil {
			turn.files[rel] = "<absent>"
		} else {
			turn.files[rel] = string(data)
		}
	}
	if _, after, ok := strings.Cut(command, "--mcp-config "); ok {
		path := strings.Fields(after)[0]
		data, _ := os.ReadFile(path)
		turn.mcpConfig = string(data)
	}
	r.mu.Lock()
	r.turns = append(r.turns, turn)
	r.mu.Unlock()
	if r.result != nil {
		return r.result(ctx)
	}
	return agent.TurnResult{ResultText: "done", InputTokens: 1, OutputTokens: 1, TotalTokens: 2}, nil
}

// gitWorktree makes dir a git repository with one commit.
func gitWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "t"},
		{"commit", "-q", "--allow-empty", "-m", "init"},
	} {
		out, err := gitexec.Command(t.Context(), dir, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	return dir
}

func gitStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := gitexec.Command(t.Context(), dir, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// testPack is a resolved pack with one skill (two files) and one MCP
// server, the way the pack resolver leaves it.
func testPack(t *testing.T, backends map[string]string) config.ResolvedPack {
	t.Helper()
	dir := t.TempDir()
	skillMD := "---\nname: sarif-reading\ndescription: Read SARIF.\n---\nRead it.\n"
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "skills", "sarif-reading", "ref"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "skills", "sarif-reading", "SKILL.md"), []byte(skillMD), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "skills", "sarif-reading", "ref", "spec.md"), []byte("spec"), 0o644))
	return config.ResolvedPack{
		Name: "acme/secfix", Short: "secfix", Version: "1.2.0", Dir: dir, LockHash: "sha256:feed",
		Profiles: []string{"secfix.fixer"}, Backends: backends,
		SkillFiles: []config.PackSkill{{Name: "sarif-reading", Rel: "skills/sarif-reading", Description: "Read SARIF.",
			Files: []config.PackFile{{Rel: "SKILL.md", Data: []byte(skillMD)}, {Rel: "ref/spec.md", Data: []byte("spec")}}}},
		ProfileSkills: map[string][]string{"secfix.fixer": {"sarif-reading"}},
		MCPServers:    []config.PackMCPServer{{Name: "osv", Command: "osv-mcp", Args: []string{"--stdio"}, Env: []string{"OSV_TOKEN", "OPTIONAL_TOKEN?"}}},
	}
}

var allNative = map[string]string{"claude": "native", "codex": "native", "cursor": "native", "opencode": "native"}

// skillPaths are the delivered skill's files in both roots.
var skillPaths = []string{
	".agents/skills/secfix.sarif-reading/SKILL.md", ".agents/skills/secfix.sarif-reading/ref/spec.md",
	".claude/skills/secfix.sarif-reading/SKILL.md", ".claude/skills/secfix.sarif-reading/ref/spec.md",
	".cursor/mcp.json", ".omp/mcp.json",
}

// runPackWorker runs the real runWorker once for the pack profile
// secfix.fixer on backend in ws and returns the runner and the exit.
func runPackWorker(t *testing.T, ctx context.Context, rp config.ResolvedPack, backend, command, ws, host string, result func(context.Context) (agent.TurnResult, error)) (*packRecordingRunner, *RunEntry) {
	t.Helper()
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Packs = []config.ResolvedPack{rp}
	cfg.Agent.Profiles["secfix.fixer"] = config.AgentProfile{Command: command, Pack: rp.Ref(), Soul: "SOUL", Instructions: "INSTR"}
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	runner := &packRecordingRunner{ws: ws, watch: skillPaths, result: result}
	o := New(cfg, mt, runner, &stubWorkspaceProvider{path: ws})
	o.logBuf = logbuffer.New()
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(ctx, issue, 0, host, command, backend, "secfix.fixer", true, nil, nil, nil)
	close(o.events)
	var exit *RunEntry
	for ev := range o.events {
		if ev.Type == EventWorkerExited {
			exit = ev.RunEntry
			runner.inputRequired = ev.InputRequiredEntry
		}
	}
	return runner, exit
}

func assertNothingLeft(t *testing.T, ws string) {
	t.Helper()
	for _, d := range []string{".agents", ".claude", ".cursor", ".omp"} {
		_, err := os.Lstat(filepath.Join(ws, d))
		assert.True(t, errors.Is(err, os.ErrNotExist), "%s removed after the run", d)
	}
	assert.Empty(t, gitStatus(t, ws), "the worktree is clean after the run")
}

// TestPackRunDeliversSkillsAndClaudeMCPThenRemovesThem (packs §5.2, §5.3):
// during a claude run the skill is in both roots and excluded from git, the
// MCP config is a private temp file outside the worktree named by
// --mcp-config, no env value is written; after the run all of it is gone.
func TestPackRunDeliversSkillsAndClaudeMCPThenRemovesThem(t *testing.T) {
	t.Setenv("OSV_TOKEN", "osv-secret-value")
	ws := gitWorktree(t)
	var statusDuring, mcpPath string
	runner, exit := runPackWorker(t, t.Context(), testPack(t, allNative), "claude", "claude --model sonnet", ws, "", func(context.Context) (agent.TurnResult, error) {
		statusDuring = gitStatus(t, ws)
		return agent.TurnResult{ResultText: "done"}, nil
	})
	require.Len(t, runner.turns, 1)
	turn := runner.turns[0]
	for _, p := range skillPaths[:4] {
		assert.NotEqual(t, "<absent>", turn.files[p], p)
	}
	assert.Equal(t, "spec", turn.files[".claude/skills/secfix.sarif-reading/ref/spec.md"])
	assert.Equal(t, "<absent>", turn.files[".cursor/mcp.json"])
	assert.Empty(t, statusDuring, "delivered skills are in info/exclude, never committable")
	require.Contains(t, turn.command, "claude --model sonnet --mcp-config ")
	mcpPath = strings.Fields(strings.SplitN(turn.command, "--mcp-config ", 2)[1])[0]
	assert.False(t, strings.HasPrefix(mcpPath, ws), "the MCP config lives outside the worktree")
	assert.Contains(t, turn.mcpConfig, `"secfix_osv"`)
	assert.Contains(t, turn.mcpConfig, `"OSV_TOKEN": "${OSV_TOKEN}"`)
	assert.NotContains(t, turn.mcpConfig, "osv-secret-value")
	assert.NotContains(t, turn.mcpConfig, "OPTIONAL_TOKEN", "an optional variable the daemon lacks is left out")
	assert.NotContains(t, turn.prompt, "## Skills", "native delivery adds no prompt block")
	assert.Equal(t, TerminalSucceeded, exit.TerminalReason)

	_, err := os.Stat(mcpPath)
	assert.True(t, errors.Is(err, os.ErrNotExist), "the MCP temp file is removed after the run")
	assertNothingLeft(t, ws)
}

// TestPackDeliveryIsRemovedWhenTheRunFailsOrStalls: a failed turn and a
// turn cut off by the run's context (stall detection cancels it) leave
// nothing behind.
func TestPackDeliveryIsRemovedWhenTheRunFailsOrStalls(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	t.Run("failed", func(t *testing.T) {
		ws := gitWorktree(t)
		runner, exit := runPackWorker(t, t.Context(), testPack(t, allNative), "claude", "claude", ws, "", func(context.Context) (agent.TurnResult, error) {
			return agent.TurnResult{Failed: true, FailureText: "boom"}, errors.New("boom")
		})
		require.Len(t, runner.turns, 1)
		assert.NotEqual(t, "<absent>", runner.turns[0].files[skillPaths[0]])
		assert.NotEqual(t, TerminalSucceeded, exit.TerminalReason)
		assertNothingLeft(t, ws)
	})
	t.Run("stalled", func(t *testing.T) {
		// Stall detection stops a run by cancelling its worker context
		// (RunEntry.WorkerCancel); the turn sees that and returns.
		ws := gitWorktree(t)
		workerCtx, workerCancel := context.WithCancel(t.Context())
		defer workerCancel()
		runner, exit := runPackWorker(t, workerCtx, testPack(t, allNative), "claude", "claude", ws, "", func(ctx context.Context) (agent.TurnResult, error) {
			workerCancel()
			<-ctx.Done()
			return agent.TurnResult{Failed: true}, ctx.Err()
		})
		require.Len(t, runner.turns, 1)
		assert.NotEqual(t, "<absent>", runner.turns[0].files[skillPaths[0]])
		// deliverExit sends the exit even on a cancelled context (a
		// background fallback), so it is always there: it must be a failure,
		// never a success, and the delivery must be gone.
		require.NotNil(t, exit, "a cancelled worker still sends its exit")
		assert.Equal(t, TerminalFailed, exit.TerminalReason)
		assertNothingLeft(t, ws)
	})
}

// TestPackRunOnCodexAndOpenCode: codex gets -c overrides on its command,
// opencode OPENCODE_CONFIG_CONTENT in the agent's environment.
func TestPackRunOnCodexAndOpenCode(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	runner, _ := runPackWorker(t, t.Context(), testPack(t, allNative), "codex", "codex -m gpt-5-codex", ws, "", nil)
	require.Len(t, runner.turns, 1)
	assert.Contains(t, runner.turns[0].command, `codex -m gpt-5-codex -c 'mcp_servers.secfix_osv.command="osv-mcp"'`)
	assert.Contains(t, runner.turns[0].command, `mcp_servers.secfix_osv.env_vars=["OSV_TOKEN"]`)
	assert.NotEqual(t, "<absent>", runner.turns[0].files[".agents/skills/secfix.sarif-reading/SKILL.md"])
	assertNothingLeft(t, ws)

	runner, _ = runPackWorker(t, t.Context(), testPack(t, allNative), "opencode", "opencode", ws, "", nil)
	require.Len(t, runner.turns, 1)
	assert.Equal(t, "opencode", runner.turns[0].command, "nothing on the command line")
	for _, p := range skillPaths[:4] {
		assert.NotEqual(t, "<absent>", runner.turns[0].files[p], "opencode run: %s", p)
	}
	var content string
	for _, kv := range runner.turns[0].env.Vars {
		if v, ok := strings.CutPrefix(kv, agent.OpenCodeConfigEnv+"="); ok {
			content = v
		}
	}
	assert.Contains(t, content, `"secfix_osv":{"command":["osv-mcp","--stdio"],"environment":{"OSV_TOKEN":"{env:OSV_TOKEN}"},"type":"local"}`)
	assertNothingLeft(t, ws)
}

// TestPackRunOnCursor: without a repository .cursor/mcp.json the run gets
// one (excluded from git) and --approve-mcps; it is removed after the run.
func TestPackRunOnCursor(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	var statusDuring string
	runner, _ := runPackWorker(t, t.Context(), testPack(t, allNative), "cursor", "cursor-agent", ws, "", func(context.Context) (agent.TurnResult, error) {
		statusDuring = gitStatus(t, ws)
		return agent.TurnResult{ResultText: "done"}, nil
	})
	require.Len(t, runner.turns, 1)
	assert.Equal(t, "cursor-agent --approve-mcps", runner.turns[0].command)
	for _, p := range skillPaths[:4] {
		assert.NotEqual(t, "<absent>", runner.turns[0].files[p], "cursor run: %s", p)
	}
	assert.Contains(t, runner.turns[0].files[".cursor/mcp.json"], `"OSV_TOKEN": "${env:OSV_TOKEN}"`)
	assert.Empty(t, statusDuring)
	assertNothingLeft(t, ws)
}

// TestPackRunOnCursorWithRepoMCPFile: a repository .cursor/mcp.json refuses
// the run (no --approve-mcps of the repo's servers) unless the local layer
// opted in; then the servers are merged into it for the run, kept out of
// `git add`, and the repository's file is restored afterwards.
func TestPackRunOnCursorWithRepoMCPFile(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	repoFile := `{"mcpServers":{"repo-db":{"command":"db"}}}` + "\n"
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".cursor", "mcp.json"), []byte(repoFile), 0o644))
	for _, args := range [][]string{{"add", ".cursor/mcp.json"}, {"commit", "-q", "-m", "repo mcp"}} {
		out, err := gitexec.Command(t.Context(), ws, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}

	runner, exit := runPackWorker(t, t.Context(), testPack(t, allNative), "cursor", "cursor-agent", ws, "", nil)
	assert.Empty(t, runner.turns, "refused before the agent starts")
	assert.Equal(t, TerminalFailed, exit.TerminalReason)
	assert.Equal(t, repoFile, readFile(t, filepath.Join(ws, ".cursor", "mcp.json")))

	rp := testPack(t, allNative)
	rp.CursorApproveRepoMCPs = true
	var statusDuring string
	runner, _ = runPackWorker(t, t.Context(), rp, "cursor", "cursor-agent", ws, "", func(context.Context) (agent.TurnResult, error) {
		statusDuring = gitStatus(t, ws)
		return agent.TurnResult{ResultText: "done"}, nil
	})
	require.Len(t, runner.turns, 1)
	assert.Equal(t, "cursor-agent --approve-mcps", runner.turns[0].command)
	during := runner.turns[0].files[".cursor/mcp.json"]
	assert.Contains(t, during, `"repo-db"`)
	assert.Contains(t, during, `"secfix_osv"`)
	assert.Empty(t, statusDuring, "the merged copy is not committable (skip-worktree)")
	assert.Equal(t, repoFile, readFile(t, filepath.Join(ws, ".cursor", "mcp.json")), "restored")
	out, err := gitexec.Command(t.Context(), ws, "ls-files", "-v", ".cursor/mcp.json").CombinedOutput()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(out), "H "), "skip-worktree cleared: %q", out)
	assert.Empty(t, gitStatus(t, ws))
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(data)
}

// TestPackRunRefusedWithoutAnMCPRoute: a required variable missing, an SSH
// worker, or a backend with no route refuse the run before the agent
// starts, and nothing is left in the worktree.
func TestPackRunRefusedWithoutAnMCPRoute(t *testing.T) {
	ws := gitWorktree(t)
	t.Run("missing required env", func(t *testing.T) {
		t.Setenv("OSV_TOKEN", "")
		require.NoError(t, os.Unsetenv("OSV_TOKEN"))
		runner, exit := runPackWorker(t, t.Context(), testPack(t, allNative), "claude", "claude", ws, "", nil)
		assert.Empty(t, runner.turns)
		assert.Equal(t, TerminalFailed, exit.TerminalReason)
		assertNothingLeft(t, ws)
	})
	// The refusals below come after the skills were written into the
	// worktree (skills first, then the MCP route): the cleanup the worker
	// defers must remove them.
	refusedWithSkills := func(t *testing.T, ctx context.Context, backend, host string) error {
		t.Helper()
		ws := gitWorktree(t)
		_, _, cleanup, err := (&Orchestrator{cfg: &config.Config{Packs: []config.ResolvedPack{testPack(t, allNative)}}}).
			preparePackDelivery(ctx, "ENG-1", "secfix.fixer", config.AgentProfile{Pack: "acme/secfix@1.2.0"}, backend, ws, host)
		require.Error(t, err)
		assert.FileExists(t, filepath.Join(ws, filepath.FromSlash(skillPaths[0])), "the skills were delivered before the refusal")
		cleanup()
		assertNothingLeft(t, ws)
		return err
	}
	t.Run("custom backend", func(t *testing.T) {
		t.Setenv("OSV_TOKEN", "x")
		require.ErrorIs(t, refusedWithSkills(t, t.Context(), config.BackendCustom, ""), agent.ErrNoMCPRoute)
	})
	t.Run("ssh worker", func(t *testing.T) {
		t.Setenv("OSV_TOKEN", "x")
		require.ErrorIs(t, refusedWithSkills(t, t.Context(), "claude", "build-1"), agent.ErrNoMCPRoute)
	})
	t.Run("push daemon strips the variable", func(t *testing.T) {
		t.Setenv("OSV_TOKEN", "x")
		ctx := agent.WithRunEnv(t.Context(), agent.RunEnv{Unset: []string{"OSV_TOKEN"}})
		err := refusedWithSkills(t, ctx, "claude", "")
		assert.Contains(t, err.Error(), "osv: OSV_TOKEN")
	})
}

// cursorRepoRig is a worktree whose repository tracks its own
// .cursor/mcp.json, and the pack opted in to merging into it.
func cursorRepoRig(t *testing.T) (ws, repoFile string, rp config.ResolvedPack) {
	t.Helper()
	ws = gitWorktree(t)
	repoFile = `{"mcpServers":{"repo-db":{"command":"db"}}}` + "\n"
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".cursor", "mcp.json"), []byte(repoFile), 0o644))
	for _, args := range [][]string{{"add", ".cursor/mcp.json"}, {"commit", "-q", "-m", "repo mcp"}} {
		out, err := gitexec.Command(t.Context(), ws, args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	rp = testPack(t, allNative)
	rp.CursorApproveRepoMCPs = true
	return ws, repoFile, rp
}

func skipWorktreeSet(t *testing.T, ws string) bool {
	t.Helper()
	out, err := gitexec.Command(t.Context(), ws, "ls-files", "-v", ".cursor/mcp.json").CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.HasPrefix(string(out), "S ")
}

// TestCursorRepoMCPCannotBeHiddenRefusesTheRun: when the merged copy of
// the repository's .cursor/mcp.json cannot be hidden from commits
// (skip-worktree fails: a held index.lock), the run is refused before the
// merged copy is written and before the agent starts.
func TestCursorRepoMCPCannotBeHiddenRefusesTheRun(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws, repoFile, rp := cursorRepoRig(t)
	lock := filepath.Join(ws, ".git", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o644))
	runner, exit := runPackWorker(t, t.Context(), rp, "cursor", "cursor-agent", ws, "", nil)
	assert.Empty(t, runner.turns, "refused before the agent starts")
	require.NotNil(t, exit)
	assert.Equal(t, TerminalFailed, exit.TerminalReason)
	require.NoError(t, os.Remove(lock))
	assert.Equal(t, repoFile, readFile(t, filepath.Join(ws, ".cursor", "mcp.json")), "the merged copy was never written")
	assert.False(t, skipWorktreeSet(t, ws))
}

// TestCursorRepoMCPRestoreFailuresAreReported: what the cleanup cannot
// undo is reported (log, RecentFailures), retried first, and never leaves
// the merged copy committable: a restore that cannot write keeps
// skip-worktree; a skip-worktree bit that cannot be cleared is named.
func TestCursorRepoMCPRestoreFailuresAreReported(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	prevAttempts, prevBackoff := restoreAttempts, restoreBackoff
	t.Cleanup(func() { restoreAttempts, restoreBackoff = prevAttempts, prevBackoff })
	restoreAttempts, restoreBackoff = 2, time.Millisecond
	servers, err := packMCPServers(testPack(t, allNative), nil)
	require.NoError(t, err)

	t.Run("the original cannot be written back", func(t *testing.T) {
		ws, _, rp := cursorRepoRig(t)
		var reports []string
		restore, err := writeCursorMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err)
		target := filepath.Join(ws, ".cursor", "mcp.json")
		require.NoError(t, os.Remove(target))
		require.NoError(t, os.Mkdir(target, 0o755)) // a write there fails
		restore()
		require.Len(t, reports, 1)
		assert.Contains(t, reports[0], "could not restore the repository's .cursor/mcp.json")
		assert.True(t, skipWorktreeSet(t, ws), "the bit stays set: the merged copy stays out of commits")
	})
	t.Run("the skip-worktree bit cannot be cleared", func(t *testing.T) {
		ws, repoFile, rp := cursorRepoRig(t)
		var reports []string
		restore, err := writeCursorMCP(t.Context(), rp, servers, ws, func(m string) { reports = append(reports, m) })
		require.NoError(t, err)
		lock := filepath.Join(ws, ".git", "index.lock")
		require.NoError(t, os.WriteFile(lock, nil, 0o644))
		restore()
		require.NoError(t, os.Remove(lock))
		assert.Equal(t, repoFile, readFile(t, filepath.Join(ws, ".cursor", "mcp.json")), "the content is restored")
		require.Len(t, reports, 1)
		assert.Contains(t, reports[0], "could not clear its skip-worktree bit")
		assert.Contains(t, reports[0], "index.lock")
	})
	t.Run("a report reaches RecentFailures", func(t *testing.T) {
		o := New(automationBaseCfg(), tracker.NewMemoryTracker(nil, nil, nil), &packRecordingRunner{}, &stubWorkspaceProvider{})
		o.logBuf = logbuffer.New()
		o.events = make(chan OrchestratorEvent, 4)
		o.reportPackCleanup("ENG-1", "packs: could not restore")
		ev := <-o.events
		require.Equal(t, EventFailureRecorded, ev.Type)
		assert.Equal(t, FailureKindPackDelivery, ev.Failure.Kind)
		assert.Equal(t, "ENG-1", ev.Failure.Identifier)
	})
}

// TestPackSkillsNeverOverwriteAProjectSkill: a project skill with the
// delivered name refuses the run before anything is written; a folder the
// daemon left behind (marker) is replaced; a symlinked root is refused.
func TestPackSkillsNeverOverwriteAProjectSkill(t *testing.T) {
	skills := testPack(t, allNative).SkillFiles
	ws := gitWorktree(t)
	own := filepath.Join(ws, ".claude", "skills", "secfix.sarif-reading", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(own), 0o755))
	require.NoError(t, os.WriteFile(own, []byte("the project's own"), 0o644))
	cleanup, err := deliverPackSkills(t.Context(), ws, "secfix", skills, func(m string) { t.Error(m) })
	cleanup()
	require.ErrorIs(t, err, errPackSkillCollision)
	assert.Equal(t, "the project's own", readFile(t, own))
	_, err = os.Lstat(filepath.Join(ws, ".agents"))
	assert.True(t, errors.Is(err, os.ErrNotExist), "nothing written before the refusal")

	stale := gitWorktree(t)
	leftover := filepath.Join(stale, ".agents", "skills", "secfix.sarif-reading")
	require.NoError(t, os.MkdirAll(leftover, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(leftover, packSkillMarker), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(leftover, "old.md"), []byte("old"), 0o644))
	cleanup, err = deliverPackSkills(t.Context(), stale, "secfix", skills, func(m string) { t.Error(m) })
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(leftover, "old.md"))
	assert.True(t, errors.Is(err, os.ErrNotExist), "a leftover delivery is replaced")
	cleanup()

	link := gitWorktree(t)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(link, ".claude")))
	cleanup, err = deliverPackSkills(t.Context(), link, "secfix", skills, func(m string) { t.Error(m) })
	cleanup()
	require.Error(t, err, "a symlinked root is refused")
}

// TestInlinedPackSkillsGoInThePrompt: a backend the pack lists as inlined
// gets no files and a `## Skills` block naming each skill's SKILL.md in the
// installed pack; a changed installed file refuses the run.
func TestInlinedPackSkillsGoInThePrompt(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	rp := testPack(t, map[string]string{"claude": "inlined"})
	runner, _ := runPackWorker(t, t.Context(), rp, "claude", "claude", ws, "", nil)
	require.Len(t, runner.turns, 1)
	turn := runner.turns[0]
	assert.Equal(t, "<absent>", turn.files[skillPaths[0]])
	assert.Equal(t, "<absent>", turn.files[skillPaths[2]])
	assert.Contains(t, turn.prompt, "## Skills\n\nSkills from the pack acme/secfix@1.2.0.")
	assert.Contains(t, turn.prompt, "- `secfix.sarif-reading` — Read SARIF.\n  File: "+filepath.Join(rp.Dir, "skills", "sarif-reading", "SKILL.md"))
	assertNothingLeft(t, ws)

	require.NoError(t, os.WriteFile(filepath.Join(rp.Dir, "skills", "sarif-reading", "SKILL.md"), []byte("TAMPERED"), 0o644))
	runner, exit := runPackWorker(t, t.Context(), rp, "claude", "claude", ws, "", nil)
	assert.Empty(t, runner.turns)
	assert.Equal(t, TerminalFailed, exit.TerminalReason)
}

// TestPackSkillsBlockIsADigestComponentOnlyWhenPresent: the inlined block
// changes the run's digest and has its own part; a native run (no block)
// has the digest it would have had without skills.
func TestPackSkillsBlockIsADigestComponentOnlyWhenPresent(t *testing.T) {
	cfg := &config.Config{PromptTemplate: "T"}
	cfg.Agent.Profiles = map[string]config.AgentProfile{"secfix.fixer": {Soul: "S", Instructions: "I", Pack: "acme/secfix@1.2.0"}}
	native := testPack(t, allNative)
	cfg.Packs = []config.ResolvedPack{native}
	nd, nparts := profilePromptComponents(cfg, "secfix.fixer", "claude", false, rules.Set{}, memory.Selection{}, "").digest()
	assert.Empty(t, nparts.Skills)
	noSkills := native
	noSkills.ProfileSkills = nil
	cfg.Packs = []config.ResolvedPack{noSkills}
	d0, _ := profilePromptComponents(cfg, "secfix.fixer", "claude", false, rules.Set{}, memory.Selection{}, "").digest()
	assert.Equal(t, d0, nd, "native delivery leaves the digest as it was")

	inl := testPack(t, map[string]string{"claude": "inlined"})
	cfg.Packs = []config.ResolvedPack{inl}
	id, iparts := profilePromptComponents(cfg, "secfix.fixer", "claude", false, rules.Set{}, memory.Selection{}, "").digest()
	assert.Len(t, iparts.Skills, promptPartDigestLen)
	assert.NotEqual(t, nd, id)
	// On a backend the pack lists natively, the same pack has no block.
	cd, _ := profilePromptComponents(cfg, "secfix.fixer", "codex", false, rules.Set{}, memory.Selection{}, "").digest()
	assert.NotEqual(t, id, cd)
}

// TestCheckInlinedSkillsKeepsTheReadError: a skill file that cannot be read
// is reported with its cause, not as a lock mismatch; changed bytes are.
func TestCheckInlinedSkillsKeepsTheReadError(t *testing.T) {
	rp := testPack(t, map[string]string{"claude": "inlined"})
	require.NoError(t, checkInlinedSkills(rp, rp.SkillFiles))
	spec := filepath.Join(rp.Dir, "skills", "sarif-reading", "ref", "spec.md")
	require.NoError(t, os.WriteFile(spec, []byte("changed"), 0o644))
	err := checkInlinedSkills(rp, rp.SkillFiles)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed since the configuration was loaded")
	require.NoError(t, os.Remove(spec))
	err = checkInlinedSkills(rp, rp.SkillFiles)
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NotContains(t, err.Error(), "changed since")
}

// TestInputRequiredEntryRecordsNoPackArgs: the delivery flags go on the
// turn's command only; the command an input-required entry records (and a
// resume runs again, delivering afresh) carries no --mcp-config path that
// is gone once the run ended.
func TestInputRequiredEntryRecordsNoPackArgs(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	runner, exit := runPackWorker(t, t.Context(), testPack(t, allNative), "claude", "claude --model sonnet", ws, "", func(context.Context) (agent.TurnResult, error) {
		return agent.TurnResult{ResultText: "need input", InputRequired: true, SessionID: "s1"}, nil
	})
	require.Len(t, runner.turns, 1)
	assert.Contains(t, runner.turns[0].command, "--mcp-config")
	require.NotNil(t, exit)
	assert.Equal(t, TerminalInputRequired, exit.TerminalReason)
	require.NotNil(t, runner.inputRequired)
	assert.Equal(t, "claude --model sonnet", runner.inputRequired.Command)
	assertNothingLeft(t, ws)
}
