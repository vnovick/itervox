package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// oneWorkspace is a workspace.Provider with one worktree, reported as
// created for the run when created is set. Its RemoveWorkspace removes
// nothing.
type oneWorkspace struct {
	path    string
	created bool
}

func (p oneWorkspace) EnsureWorkspace(_ context.Context, identifier, _ string) (workspace.Workspace, error) {
	return workspace.Workspace{Path: p.path, Identifier: identifier, CreatedNow: p.created}, nil
}
func (oneWorkspace) RemoveWorkspace(context.Context, string, string) error { return nil }
func (p oneWorkspace) ResolvePath(string) string                           { return p.path }

// mainMovingAgent breaks check.sh in a commit and points the worktree's
// local main at it (it pushes nothing): what an agent could do to make a
// base read from local refs look red.
type mainMovingAgent struct {
	mu    sync.Mutex
	turns int
}

func (a *mainMovingAgent) RunTurn(_ context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, _, ws, _, _, _ string, _, _ int, _ agent.PermissionMode) (agent.TurnResult, error) {
	a.mu.Lock()
	a.turns++
	n := a.turns
	a.mu.Unlock()
	git := func(args ...string) error { return gitexec.Command(context.Background(), ws, args...).Run() }
	if err := os.WriteFile(filepath.Join(ws, "check.sh"), []byte("exit 3\n"), 0o644); err != nil {
		return agent.TurnResult{}, err
	}
	if err := os.WriteFile(filepath.Join(ws, "turn.txt"), []byte(fmt.Sprintf("%d %d", n, time.Now().UnixNano())), 0o644); err != nil {
		return agent.TurnResult{}, err
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "agent turn"}, {"branch", "-f", "main", "HEAD"}} {
		if err := git(args...); err != nil {
			return agent.TurnResult{}, err
		}
	}
	return agent.TurnResult{InputTokens: 10, OutputTokens: 5, ResultText: "done"}, nil
}

// runVerifyWorkerOnce drives the real runWorker once in ws under a profile
// with the verify check and returns the input-required hold it ended with.
func runVerifyWorkerOnce(t *testing.T, o *Orchestrator) *InputRequiredEntry {
	t.Helper()
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "implementer", true, nil, nil, nil)
	for {
		select {
		case ev := <-o.events:
			if ev.Type == EventWorkerExited {
				require.NotNil(t, ev.InputRequiredEntry, "the failed check holds the run: %v %v", ev.Error, ev.RunEntry.TerminalReason)
				return ev.InputRequiredEntry
			}
		default:
			t.Fatal("no exit")
			return nil
		}
	}
}

// TestWorkerVerifyBaseComesFromTheRemote (#390): across two dispatches of
// one issue, with the agent moving local main onto its own red commit (and
// pushing nothing), the verify gate's base stays the remote's main: green,
// so the failure stays the run's own, on the same daemon and on a fresh one
// with no record. A remote that cannot be read means no base rerun, logged.
func TestWorkerVerifyBaseComesFromTheRemote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks are sh command lines")
	}
	dir, bare, base, _ := remoteRepo(t, "exit 0\n")
	newWorker := func(cloneURL string) *Orchestrator {
		cfg := automationBaseCfg()
		cfg.Agent.MaxTurns = 1
		cfg.Tracker.CompletionState = "Done"
		cfg.Workspace.CloneURL = cloneURL
		cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude",
			Verify: []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}}
		issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
		mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
		o := New(cfg, mt, &mainMovingAgent{}, oneWorkspace{path: dir})
		o.logBuf = logbuffer.New()
		return o
	}

	o := newWorker(bare)
	first := runVerifyWorkerOnce(t, o)
	assert.Contains(t, first.Context, "Signed checks failed (verify)", "green on the remote's base: the run's own failure")
	rec, ok := o.verifyBaseFor("ENG-1", dir)
	require.True(t, ok)
	assert.Equal(t, base, rec.Base)

	second := runVerifyWorkerOnce(t, o)
	assert.NotContains(t, second.Context, "Blocked on its base", "local main now points at the agent's red commit")
	assert.Empty(t, second.FaultCause)

	fresh := newWorker(bare)
	third := runVerifyWorkerOnce(t, fresh)
	assert.NotContains(t, third.Context, "Blocked on its base", "with no record the remote is read, not the moved main")
	rec, ok = fresh.verifyBaseFor("ENG-1", dir)
	require.True(t, ok)
	assert.Equal(t, base, rec.Base)

	offline := newWorker(filepath.Join(filepath.Dir(bare), "gone.git"))
	fourth := runVerifyWorkerOnce(t, offline)
	assert.Contains(t, fourth.Context, "Signed checks failed (verify)")
	logs := strings.Join(offline.logBuf.Get("ENG-1"), "\n")
	assert.Contains(t, logs, "cannot be read from the remote")
	assert.Contains(t, logs, "not rerun on the base: no base was read from the remote")

	unset := newWorker("")
	fifth := runVerifyWorkerOnce(t, unset)
	assert.Contains(t, fifth.Context, "Signed checks failed (verify)")
	assert.Contains(t, strings.Join(unset.logBuf.Get("ENG-1"), "\n"), "workspace.clone_url is not set",
		"without clone_url the worktree's origin is never read")
}

// TestNewOrRemovedWorktreeDropsItsVerifyBase (#390): a worktree created for
// the run discards a record made for an earlier one (CreatedNow only ever
// discards); a reused one keeps it; an auto-cleared workspace drops it.
func TestNewOrRemovedWorktreeDropsItsVerifyBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks are sh command lines")
	}
	dir, bare, base, _ := remoteRepo(t, "exit 0\n")
	stale := verifyBaseRecord{Base: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), Path: dir}
	worker := func(created bool) *Orchestrator {
		cfg := automationBaseCfg()
		cfg.Agent.MaxTurns = 1
		cfg.Tracker.CompletionState = "Done"
		cfg.Workspace.CloneURL = bare
		cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude",
			Verify: []config.VerifyCheck{{Name: "test", Run: "sh check.sh", TimeoutMs: 60_000}}}
		issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
		mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
		o := New(cfg, mt, &mainMovingAgent{}, oneWorkspace{path: dir, created: created})
		o.logBuf = logbuffer.New()
		o.recordVerifyBase("ENG-1", stale)
		return o
	}
	recreated := worker(true)
	runVerifyWorkerOnce(t, recreated)
	rec, ok := recreated.verifyBaseFor("ENG-1", dir)
	require.True(t, ok)
	assert.Equal(t, base, rec.Base, "the new worktree's base is read from the remote, not the stale record")

	reused := worker(false)
	runVerifyWorkerOnce(t, reused)
	rec, _ = reused.verifyBaseFor("ENG-1", dir)
	assert.Equal(t, stale.Base, rec.Base, "a reused worktree keeps its record")

	reused.scheduleWorkspaceClear("ENG-1", "feat")
	reused.autoClearWg.Wait()
	_, ok = reused.verifyBaseFor("ENG-1", dir)
	assert.False(t, ok, "an auto-cleared workspace's record is dropped")
}
