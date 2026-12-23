package orchestrator_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/local"
)

// pngHead is the start of a PNG file: enough for content sniffing.
var pngHead = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{1}, 64)...)

// pollOnce forces a tick and waits for its poll, so an assertion that
// nothing was dispatched follows a tick that could have.
func pollOnce(t *testing.T, orch *orchestrator.Orchestrator) {
	t.Helper()
	before := orch.Readiness().LastPollOKAt
	orch.Refresh()
	require.Eventually(t, func() bool { return orch.Readiness().LastPollOKAt.After(before) },
		5*time.Second, 5*time.Millisecond, "a forced poll")
}

// TestCreateAndPlanTaskWaitsForItsApprovedPlan: a task created with Plan
// (and two attached files) is held by the plan gate without any
// plan_required_labels, through forced ticks; the approval admits it. Its
// worker run gets the task block naming the files, the files themselves in
// its workspace, and the task no longer waits for a plan once it started.
func TestCreateAndPlanTaskWaitsForItsApprovedPlan(t *testing.T) {
	cfg, project := taskTestConfig(t)
	require.Empty(t, cfg.Agent.PlanRequiredLabels, "no label gate: the task's own hold")
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	tasks := local.New(local.Config{Dir: filepath.Join(project, ".itervox", "issues"), Prefix: local.TaskPrefix,
		ActiveStates: cfg.Tracker.ActiveStates, TerminalStates: cfg.Tracker.TerminalStates})
	runner := &evidenceRunner{}
	ws := t.TempDir()
	orch := orchestrator.New(cfg, local.WithTasks(mt, tasks), runner, &recordingWorkspaceProvider{path: ws})
	orch.SetTaskSpecsFile(filepath.Join(project, ".itervox", "task_specs.json"))
	store := attachments.NewStore(attachments.DirFor(cfg.WorkflowPath))
	orch.SetAttachmentStore(store)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	go orch.Run(ctx) //nolint:errcheck
	waitFirstPoll(t, orch)

	shot, err := store.Stage("shot.png", bytes.NewReader(pngHead))
	require.NoError(t, err)
	logs, err := store.Stage("pasted text.txt", strings.NewReader(strings.Repeat("panic: boom\n", 500)))
	require.NoError(t, err)
	_, err = orch.CreateTask(ctx, orchestrator.TaskRequest{Title: "Fix totals", Attachments: []string{shot.ID, "0123456789abcdef"}, Plan: true})
	require.ErrorIs(t, err, attachments.ErrUnknown, "an unknown upload refuses the task before it exists")

	res, err := orch.CreateTask(ctx, orchestrator.TaskRequest{Title: "Fix totals", Instructions: "TASK-MARK totals are off by a cent.",
		Profile: "implementer", Plan: true, Attachments: []string{shot.ID, logs.ID}})
	require.NoError(t, err)
	id := res.Issue.Identifier
	require.Len(t, res.Attachments, 2)
	assert.Empty(t, res.AttachmentsError)
	spec, ok := orch.TaskSpec(id)
	require.True(t, ok)
	assert.True(t, spec.PlanFirst)
	assert.Equal(t, []string{shot.ID, logs.ID}, spec.Attachments)
	assert.True(t, orch.TaskWaitsForPlan(id))
	assert.Len(t, orch.TaskAttachments(id), 2)

	for range 3 {
		pollOnce(t, orch)
	}
	runner.mu.Lock()
	assert.Empty(t, runner.prompts, "held while its plan is not approved")
	runner.mu.Unlock()
	snap := orch.Snapshot()
	assert.True(t, snap.PlanFirstTasks[id])
	issue, err := tasks.FetchIssueByIdentifier(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, orchestrator.IneligiblePlanRequired, orchestrator.IneligibleReason(*issue, snap, cfg))

	require.True(t, orch.SetPlanApproval(ctx, true, id))
	orch.Refresh()
	require.Eventually(t, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.prompts) > 0
	}, 5*time.Second, 10*time.Millisecond, "the approval admits it")
	runner.mu.Lock()
	p := runner.prompts[0]
	runner.mu.Unlock()
	assert.Contains(t, p, "## Task instructions\n\nTASK-MARK totals are off by a cent.")
	assert.Contains(t, p, "- `.itervox/attachments/shot.png` (image/png, ")
	assert.Contains(t, p, "- `.itervox/attachments/pasted text.txt` (text/plain, 6 KB)")
	got, err := os.ReadFile(filepath.Join(ws, ".itervox", "attachments", "shot.png"))
	require.NoError(t, err)
	assert.Equal(t, pngHead, got, "the run's workspace has the files")

	require.Eventually(t, func() bool { return !orch.TaskWaitsForPlan(id) }, 5*time.Second, 10*time.Millisecond,
		"once started, the task waits for no plan")
	assert.False(t, orch.Snapshot().PlanFirstTasks[id])
}

// TestPlanFirstHoldSurvivesARestartAndSkipPlanReleasesIt: the task spec is
// the record, so a restarted orchestrator holds the task again; starting
// it without a plan releases it.
func TestPlanFirstHoldSurvivesARestartAndSkipPlanReleasesIt(t *testing.T) {
	cfg, project := taskTestConfig(t)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	tasks := local.New(local.Config{Dir: filepath.Join(project, ".itervox", "issues"), Prefix: local.TaskPrefix,
		ActiveStates: cfg.Tracker.ActiveStates, TerminalStates: cfg.Tracker.TerminalStates})
	specs := filepath.Join(project, ".itervox", "task_specs.json")

	first := orchestrator.New(cfg, local.WithTasks(mt, tasks), &evidenceRunner{}, &recordingWorkspaceProvider{path: t.TempDir()})
	first.SetTaskSpecsFile(specs)
	ctx1, cancel1 := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = first.Run(ctx1); close(done) }()
	waitFirstPoll(t, first)
	res, err := first.CreateTask(ctx1, orchestrator.TaskRequest{Title: "Plan me", Profile: "implementer", Plan: true})
	require.NoError(t, err)
	id := res.Issue.Identifier
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(specs)
		return err == nil && strings.Contains(string(data), `"planFirst":true`)
	}, 5*time.Second, 10*time.Millisecond, "the hold is written with the spec")
	cancel1()
	<-done

	runner := &evidenceRunner{}
	again := orchestrator.New(cfg, local.WithTasks(mt, tasks), runner, &recordingWorkspaceProvider{path: t.TempDir()})
	again.SetTaskSpecsFile(specs)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	go again.Run(ctx) //nolint:errcheck
	waitFirstPoll(t, again)
	pollOnce(t, again)
	assert.True(t, again.Snapshot().PlanFirstTasks[id], "seeded from the spec")
	runner.mu.Lock()
	assert.Empty(t, runner.prompts)
	runner.mu.Unlock()

	assert.ErrorIs(t, again.SkipTaskPlan(ctx, "ENG-404"), orchestrator.ErrTaskNotFound)
	require.NoError(t, again.SkipTaskPlan(ctx, id))
	assert.False(t, again.TaskWaitsForPlan(id))
	again.Refresh()
	require.Eventually(t, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.prompts) > 0
	}, 5*time.Second, 10*time.Millisecond, "released, it runs without a plan")
}

// TestTaskBlockNamesItsFiles: the task block carries the instructions and
// where the run finds the task's files; with neither it is empty.
func TestTaskBlockNamesItsFiles(t *testing.T) {
	files := []attachments.Attachment{{Name: "shot.png", File: "shot.png", Type: attachments.TypePNG, Size: 2048}}
	assert.Equal(t, "", orchestrator.TaskSpec{}.Block(nil))
	assert.Equal(t, "## Task instructions\n\nDo it.", orchestrator.TaskSpec{Instructions: " Do it. "}.Block(nil))
	b := orchestrator.TaskSpec{}.Block(files)
	assert.True(t, strings.HasPrefix(b, "## Task instructions\n\nFiles attached to this task"), b)
	assert.Contains(t, b, "- `.itervox/attachments/shot.png` (image/png, 2 KB)")
}
