package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestPackCleanupFinishesBeforeTheExitIsSent (C21): the event loop may
// start a reviewer on the same worktree (or clear it) the moment it
// handles a worker's exit, so the run's pack delivery must be gone before
// the exit is sent. The events channel is unbuffered and nobody reads it
// at first, so the worker blocks in the send: the worktree has to become
// clean while it is blocked there. A fake loop then takes the exit and
// starts a "reviewer" delivery on the same worktree at once; once the old
// worker has returned, the reviewer's skills must still be there. With
// the cleanup deferred after the send (the old order) the worktree never
// gets clean while the send blocks, and the old cleanup deletes the
// reviewer's folders.
func TestPackCleanupFinishesBeforeTheExitIsSent(t *testing.T) {
	t.Setenv("OSV_TOKEN", "x")
	ws := gitWorktree(t)
	rp := testPack(t, allNative)
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Packs = []config.ResolvedPack{rp}
	prof := config.AgentProfile{Command: "claude", Pack: rp.Ref(), Soul: "SOUL", Instructions: "INSTR"}
	cfg.Agent.Profiles["secfix.fixer"] = prof
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	runner := &packRecordingRunner{ws: ws, watch: skillPaths, result: func(context.Context) (agent.TurnResult, error) {
		return agent.TurnResult{ResultText: "done"}, nil
	}}
	o := New(cfg, mt, runner, &stubWorkspaceProvider{path: ws})
	o.logBuf = logbuffer.New()
	o.events = make(chan OrchestratorEvent) // unbuffered: the send blocks until read
	o.workersWg.Add(issue.Identifier)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "secfix.fixer", true, nil, nil, nil)
	}()

	delivered := func() []string {
		var left []string
		for _, p := range skillPaths[:4] {
			if _, err := os.Lstat(filepath.Join(ws, filepath.FromSlash(p))); err == nil {
				left = append(left, p)
			}
		}
		return left
	}
	var cmd string
	require.Eventually(t, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		if len(runner.turns) == 1 {
			cmd = runner.turns[0].command
			return true
		}
		return false
	}, 10*time.Second, 5*time.Millisecond)
	require.Contains(t, cmd, "--mcp-config ")
	mcpPath := strings.Fields(strings.SplitN(cmd, "--mcp-config ", 2)[1])[0]
	// The worktree must get clean while the exit is still unread (the
	// worker is blocked in its send).
	cleanBeforeSend := assert.Eventually(t, func() bool {
		_, err := os.Stat(mcpPath)
		return len(delivered()) == 0 && errors.Is(err, os.ErrNotExist)
	}, 5*time.Second, 5*time.Millisecond, "the pack delivery is removed while the exit is still unsent")

	// The fake loop: take the exit and start a reviewer on the worktree.
	var ev OrchestratorEvent
	select {
	case ev = <-o.events:
	case <-time.After(10 * time.Second):
		t.Fatal("no exit event")
	}
	require.Equal(t, EventWorkerExited, ev.Type)
	require.Equal(t, TerminalSucceeded, ev.RunEntry.TerminalReason)
	_, _, reviewerCleanup, err := o.preparePackDelivery(t.Context(), issue.Identifier, "secfix.fixer", prof, "codex", ws, "")
	require.NoError(t, err)
	go func() { // drain anything else the worker sends
		for {
			select {
			case <-o.events:
			case <-workerDone:
				return
			}
		}
	}()
	<-workerDone
	assert.Len(t, delivered(), 4, "the old run's cleanup never deletes the next run's skills")
	reviewerCleanup()
	require.True(t, cleanBeforeSend)
	assertNothingLeft(t, ws)
}
