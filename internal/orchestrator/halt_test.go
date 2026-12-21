package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// haltWorkspaces is one workspace directory per issue, each holding the
// design handoff an earlier run wrote, and it counts every removal.
type haltWorkspaces struct {
	root    string
	removed atomic.Int64
}

const haltHandoffName = "2026-01-01T00-00-00.000Z_implementer.md"

func (p *haltWorkspaces) EnsureWorkspace(_ context.Context, identifier, _ string) (workspace.Workspace, error) {
	dir := filepath.Join(p.root, identifier)
	handoffs := filepath.Join(dir, ".itervox", "handoff")
	if err := os.MkdirAll(handoffs, 0o755); err != nil {
		return workspace.Workspace{}, err
	}
	if err := os.WriteFile(filepath.Join(handoffs, haltHandoffName), []byte("the design\n"), 0o644); err != nil {
		return workspace.Workspace{}, err
	}
	return workspace.Workspace{Path: dir, Identifier: identifier}, nil
}

func (p *haltWorkspaces) RemoveWorkspace(context.Context, string, string) error {
	p.removed.Add(1)
	return nil
}

func (p *haltWorkspaces) ResolvePath(identifier string) string {
	return filepath.Join(p.root, identifier)
}

// haltRig runs an orchestrator over issues whose runner parks every turn
// until its context ends, with the pause, the paused issues and the feed
// persisted under dir. The daemon stops at the end of the test, or
// earlier through stopHaltRig.
func haltRig(t *testing.T, dir string, issues ...domain.Issue) (*Orchestrator, *gatedRunner, *haltWorkspaces, context.Context) {
	t.Helper()
	cfg := automationBaseCfg()
	cfg.Agent.Command = "claude"
	cfg.Agent.MaxTurns = 1
	cfg.Polling.IntervalMs = 20
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	rr := &gatedRunner{release: make(chan struct{})}
	ws := &haltWorkspaces{root: filepath.Join(dir, "workspaces")}
	o := New(cfg, mt, rr, ws)
	o.SetDispatchPauseFile(filepath.Join(dir, "dispatch_paused.json"))
	o.SetPausedFile(filepath.Join(dir, "paused.json"))
	o.SetFeedFile(filepath.Join(dir, "feed.jsonl"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = o.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			close(rr.release)
			<-done
			o.workersWg.Wait(5 * time.Second)
		})
	}
	haltRigStops.Store(o, stop)
	t.Cleanup(stop)
	require.Eventually(t, func() bool { return o.loopExitedCh() != nil }, 5*time.Second, time.Millisecond)
	return o, rr, ws, ctx
}

// haltRigStops maps a haltRig daemon to its stop function.
var haltRigStops sync.Map

// stopHaltRig stops a haltRig daemon now, as a restart does: Run returns
// after flushing every ledger.
func stopHaltRig(o *Orchestrator) {
	if stop, ok := haltRigStops.LoadAndDelete(o); ok {
		stop.(func())()
	}
}

func haltIssues() []domain.Issue {
	return []domain.Issue{
		{ID: "id1", Identifier: "ENG-1", Title: "One", State: "In Progress"},
		{ID: "id2", Identifier: "ENG-2", Title: "Two", State: "In Progress"},
	}
}

// TestHaltCancelsEveryRunningWorkerAndKeepsTheirWork (#375): with two
// workers running, a halt cancels both at once (no drain), pauses each
// issue (reason halted, with the halt's note), starts nothing new, never
// removes a workspace or renames a handoff, records who halted and why,
// and persists all of it.
func TestHaltCancelsEveryRunningWorkerAndKeepsTheirWork(t *testing.T) {
	dir := t.TempDir()
	o, rr, ws, ctx := haltRig(t, dir, haltIssues()...)
	require.Eventually(t, func() bool { return len(o.Snapshot().Running) == 2 }, 5*time.Second, 5*time.Millisecond,
		"both workers run")

	start := time.Now()
	applied, err := o.Halt(ctx, "loop on ENG-1", "dashboard:tok_1")
	require.NoError(t, err)
	assert.True(t, applied.Active)
	assert.True(t, applied.Halt)
	assert.Equal(t, "loop on ENG-1", applied.Reason)
	assert.Equal(t, "dashboard:tok_1", applied.By)
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, applied.Stopped)
	assert.True(t, applied.Until.IsZero(), "a halt never expires")

	require.Eventually(t, func() bool {
		s := o.Snapshot()
		return len(s.Running) == 0 && len(s.PausedIdentifiers) == 2
	}, 5*time.Second, 5*time.Millisecond, "both workers end and both issues pause")
	assert.Less(t, time.Since(start), 5*time.Second, "no drain")

	snap := o.Snapshot()
	for _, ident := range []string{"ENG-1", "ENG-2"} {
		assert.Equal(t, PauseReasonHalted, snap.PauseReasons[ident], ident)
		assert.Equal(t, "loop on ENG-1", snap.PauseNotes[ident].Reason, ident)
		assert.Equal(t, "dashboard:tok_1", snap.PauseNotes[ident].By, ident)
		_, err := os.Stat(filepath.Join(ws.root, ident, ".itervox", "handoff", haltHandoffName))
		assert.NoError(t, err, "%s keeps its handoff, not renamed to .partial", ident)
	}
	time.Sleep(200 * time.Millisecond) // several ticks
	assert.Equal(t, 2, rr.count(), "nothing new starts while halted")
	assert.Zero(t, ws.removed.Load(), "a halt never removes a workspace")

	var halted []FeedEvent
	for _, ev := range snap.Feed {
		if ev.Kind == FeedHalted {
			halted = append(halted, ev)
		}
	}
	require.Len(t, halted, 1)
	assert.Equal(t, "loop on ENG-1", halted[0].Payload.Reason)
	assert.Equal(t, "dashboard:tok_1", halted[0].Payload.Actor)
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, halted[0].Payload.Identifiers)

	var onDisk dispatchPauseEnvelope
	data, err := os.ReadFile(filepath.Join(dir, "dispatch_paused.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &onDisk))
	assert.True(t, onDisk.Halt)
	assert.Equal(t, "dashboard:tok_1", onDisk.By)
	assert.Equal(t, []string{"ENG-1", "ENG-2"}, onDisk.Stopped)
}

// TestHaltSurvivesRestartAndOnlyResumeEndsIt (#375): a halted daemon that
// restarts comes back halted and starts nothing; a plain pause (the
// low-disk guard's, with an until) neither downgrades nor shortens it; a
// resume ends it, and the issue it held then runs (the control).
func TestHaltSurvivesRestartAndOnlyResumeEndsIt(t *testing.T) {
	dir := t.TempDir()
	first, _, _, ctx1 := haltRig(t, dir)
	_, err := first.Halt(ctx1, "runaway", "cli")
	require.NoError(t, err)
	var onDisk struct {
		Active, Halt bool
	}
	data, err := os.ReadFile(filepath.Join(dir, "dispatch_paused.json"))
	require.NoError(t, err, "Halt returns once the halt is on disk")
	require.NoError(t, json.Unmarshal(data, &onDisk))
	assert.True(t, onDisk.Active && onDisk.Halt, string(data))
	stopHaltRig(first) // the restart

	second, rr, _, ctx2 := haltRig(t, dir, haltIssues()[0])
	require.Eventually(t, func() bool { return second.Snapshot().DispatchPaused.Halt }, 5*time.Second, 5*time.Millisecond,
		"the restarted daemon is halted")
	assert.True(t, second.Halted())
	time.Sleep(200 * time.Millisecond) // several ticks
	assert.Zero(t, rr.count(), "a restarted halted daemon starts nothing")

	p, err := second.PauseDispatch(ctx2, "Low disk space", time.Now().Add(time.Minute))
	require.NoError(t, err)
	assert.True(t, p.Halt, "a plain pause does not downgrade a halt")
	assert.Equal(t, "runaway", p.Reason)
	assert.True(t, p.Until.IsZero())

	p, err = second.ResumeDispatch(ctx2)
	require.NoError(t, err)
	assert.False(t, p.Active)
	assert.False(t, p.Halt)
	require.Eventually(t, func() bool { return rr.count() == 1 }, 5*time.Second, 5*time.Millisecond,
		"control: after the resume the issue runs")
}

// TestStopIssueRecordsWhoAndWhy (#375): a person's stop with a reason
// cancels the worker as a Pause does, records the reason and who asked on
// the paused issue and in the feed (issue_stopped), and the note outlives
// a restart while the issue stays paused.
func TestStopIssueRecordsWhoAndWhy(t *testing.T) {
	dir := t.TempDir()
	o, _, _, _ := haltRig(t, dir, haltIssues()...)
	require.Eventually(t, func() bool { return len(o.Snapshot().Running) == 2 }, 5*time.Second, 5*time.Millisecond)

	require.NoError(t, o.StopIssue("ENG-1", "pushing to the wrong branch", "slack:U123"))
	require.Eventually(t, func() bool {
		s := o.Snapshot()
		_, paused := s.PausedIdentifiers["ENG-1"]
		return paused && len(s.Running) == 1
	}, 5*time.Second, 5*time.Millisecond, "ENG-1 stops; ENG-2 keeps running")
	snap := o.Snapshot()
	assert.Equal(t, PauseReasonUserCancelled, snap.PauseReasons["ENG-1"])
	assert.Equal(t, PauseNote{Reason: "pushing to the wrong branch", By: "slack:U123", At: snap.PauseNotes["ENG-1"].At},
		snap.PauseNotes["ENG-1"])
	assert.False(t, snap.DispatchPaused.Active, "one stop pauses no dispatch")
	var stops []FeedEvent
	for _, ev := range snap.Feed {
		if ev.Kind == FeedIssueStopped {
			stops = append(stops, ev)
		}
	}
	require.Len(t, stops, 1)
	assert.Equal(t, "ENG-1", stops[0].Identifier)
	assert.Equal(t, "pushing to the wrong branch", stops[0].Payload.Reason)
	assert.Equal(t, "slack:U123", stops[0].Payload.Actor)

	assert.ErrorIs(t, o.StopIssue("ENG-9", "nothing", "cli"), ErrNotFound)
	_, pending := o.stopNotes.take("ENG-9")
	assert.False(t, pending, "a refused stop leaves no note behind")

	var notes map[string]PauseNote
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "paused.json.notes.json"))
		return err == nil && json.Unmarshal(data, &notes) == nil && notes["ENG-1"].Reason != ""
	}, 5*time.Second, 5*time.Millisecond, "the note is persisted")
	restored := o.loadPauseNotesFromDisk(State{PausedIdentifiers: map[string]string{"ENG-1": "id1"}})
	assert.Equal(t, "pushing to the wrong branch", restored.PauseNotes["ENG-1"].Reason)
	assert.Empty(t, o.loadPauseNotesFromDisk(State{}).PauseNotes, "a note outlives only its pause")
}

// TestOwnPauseResumeNeverEndsAHalt (#375): the low-disk guard's resume
// ends only a plain pause whose reason starts with its prefix. The loop
// decides on the pause it holds, so an operator's pause stays, a halt
// stays even when its reason starts the same way, and so does a halt that
// replaced the guard's pause after the guard read it. Only ResumeDispatch
// ends the halt.
func TestOwnPauseResumeNeverEndsAHalt(t *testing.T) {
	o, _, _, ctx := haltRig(t, t.TempDir())
	resumedEvents := func() int {
		n := 0
		for _, e := range o.Feed(0, 0).Events {
			if e.Kind == FeedDispatchResumed {
				n++
			}
		}
		return n
	}

	_, err := o.ResumeOwnDispatchPause(ctx, "")
	require.ErrorIs(t, err, errResumeOwnNoPrefix, "an empty prefix would match an operator's pause")

	_, err = o.PauseDispatch(ctx, "Low disk space: 1.0 GB free", time.Time{})
	require.NoError(t, err)
	p, err := o.ResumeOwnDispatchPause(ctx, "Low disk space")
	require.NoError(t, err)
	assert.False(t, p.Active, "control: its own pause ends")
	require.Eventually(t, func() bool { return resumedEvents() == 1 }, 5*time.Second, 5*time.Millisecond)

	_, err = o.PauseDispatch(ctx, "deploy freeze", time.Time{})
	require.NoError(t, err)
	p, err = o.ResumeOwnDispatchPause(ctx, "Low disk space")
	require.NoError(t, err)
	assert.True(t, p.Active, "an operator's pause stays")
	assert.Equal(t, "deploy freeze", p.Reason)
	_, err = o.ResumeDispatch(ctx)
	require.NoError(t, err)

	_, err = o.Halt(ctx, "Low disk space on the runner", "cli")
	require.NoError(t, err)
	p, err = o.ResumeOwnDispatchPause(ctx, "Low disk space")
	require.NoError(t, err)
	assert.True(t, p.Active && p.Halt, "a halt whose reason starts the same way stays")
	_, err = o.ResumeDispatch(ctx)
	require.NoError(t, err)

	// The guard read its own pause; a halt replaced it before its resume.
	_, err = o.PauseDispatch(ctx, "Low disk space: 1.0 GB free", time.Time{})
	require.NoError(t, err)
	_, err = o.Halt(ctx, "", "cli")
	require.NoError(t, err)
	p, err = o.ResumeOwnDispatchPause(ctx, "Low disk space")
	require.NoError(t, err)
	assert.True(t, p.Active && p.Halt, "a halt that replaced the guard's pause stays")
	assert.True(t, o.Halted())

	p, err = o.ResumeDispatch(ctx)
	require.NoError(t, err)
	assert.False(t, p.Active, "itervox resume ends the halt")
	require.Eventually(t, func() bool { return resumedEvents() == 4 }, 5*time.Second, 5*time.Millisecond,
		"only the guard's own resume and the three ResumeDispatch calls resumed")
}
