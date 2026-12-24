package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tasktemplate"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/local"
)

var pngStart = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{1}, 64)...)

type scriptedResult struct {
	c   issueplan.Content
	err error
}

// scriptedDraft answers planner turns in order (the last result repeats)
// and records each turn's request and the attached files its checkout had.
type scriptedDraft struct {
	mu      sync.Mutex
	calls   []issueplan.DraftInput
	files   []string
	results []scriptedResult
}

func (f *scriptedDraft) draft(_ context.Context, in issueplan.DraftInput) (issueplan.Content, issueplan.Tokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	entries, _ := os.ReadDir(filepath.Join(in.Dir, ".itervox", "attachments"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	f.files = append(f.files, strings.Join(names, ","))
	r := f.results[min(len(f.calls), len(f.results))-1]
	return r.c, issueplan.Tokens{Input: 1, Output: 1}, r.err
}

func (f *scriptedDraft) call(i int) (issueplan.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i].Request, f.files[i]
}

func q(id, text string, options ...string) issueplan.Question {
	return issueplan.Question{ID: id, Text: text, Options: options}
}

func conversationService(t *testing.T, f *scriptedDraft) (*planService, *attachments.Store) {
	t.Helper()
	svc, _ := newTestPlanService(t, &planDraftFake{})
	svc.draft = f.draft
	svc.checkout = func(context.Context, string) (issueplan.Checkout, func(), error) {
		return issueplan.Checkout{Dir: t.TempDir(), BaseCommit: "abc", Grounded: true}, func() {}, nil
	}
	svc.attach = attachments.NewStore(filepath.Join(t.TempDir(), "attachments"))
	return svc, svc.attach
}

func stage(t *testing.T, s *attachments.Store, name string, data []byte) attachments.Attachment {
	t.Helper()
	a, err := s.Stage(name, bytes.NewReader(data))
	require.NoError(t, err)
	return a
}

// TestContinuePlanRecordsTheRoundAndDraftsWithTheConversation: the
// operator answers the planner's questions (an option, or their own words),
// writes back and attaches a file; that becomes a round, the plan keeps its
// content while the planner works, and the next draft gets the plan so far
// and the whole conversation, with every attached file in its checkout.
func TestContinuePlanRecordsTheRoundAndDraftsWithTheConversation(t *testing.T) {
	f := &scriptedDraft{results: []scriptedResult{
		{c: issueplan.Content{Summary: "v1", Steps: []issueplan.Step{{ID: "s1", Title: "Round per line"}},
			Questions: []issueplan.Question{q("q1", "Per line or on the total?", "per line", "on the total"), q("q2", "Change receipts?", "yes", "no")}}},
		{c: issueplan.Content{Reply: "Refunds now share the rounding.", Summary: "v2",
			Steps: []issueplan.Step{{ID: "s1", Title: "Round on the total"}}, Questions: []issueplan.Question{q("q1", "Half-even?", "yes", "no")}}},
	}}
	svc, store := conversationService(t, f)
	ctx := context.Background()
	shot := stage(t, store, "shot.png", pngStart)

	p, err := svc.StartPlan(ctx, "ENG-1", server.PlanDraftRequest{Note: "start small", Attachments: []string{shot.ID}})
	require.NoError(t, err)
	require.Len(t, p.Attachments, 1)
	assert.Equal(t, "shot.png", p.Attachments[0].File)
	svc.wg.Wait()
	req, files := f.call(0)
	assert.Equal(t, "start small", req.Note)
	assert.Equal(t, "shot.png", files, "the planner's checkout has the file")
	assert.Nil(t, req.Previous, "a first draft has no conversation")

	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Retry: true})
	assert.ErrorIs(t, err, issueplan.ErrNothingToRetry, "nothing failed")

	logs := stage(t, store, "pasted text.txt", []byte(strings.Repeat("panic: boom\n", 50)))
	p, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{
		Answers: map[string]string{"q1": "on the total", "q2": "Neither:\nkeep receipts as they are", "zz": "dropped"},
		Message: "What about refunds?", Attachments: []string{logs.ID}})
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusDrafting, p.Status)
	assert.Equal(t, 2, p.Revision)
	assert.Equal(t, "v1", p.Summary, "the plan keeps its content while the planner works")
	require.Len(t, p.Rounds, 1)
	r := p.Rounds[0]
	assert.Equal(t, 1, r.Revision)
	assert.Len(t, r.Questions, 2)
	assert.Equal(t, map[string]string{"q1": "on the total", "q2": "Neither:\nkeep receipts as they are"}, r.Answers)
	assert.Equal(t, "What about refunds?", r.Message)
	require.Len(t, r.Attachments, 1)
	assert.Equal(t, "pasted text.txt", r.Attachments[0].File)

	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Message: "again"})
	assert.True(t, errors.Is(err, issueplan.ErrDrafting) || errors.Is(err, issueplan.ErrNotDraft), "one round at a time: %v", err)
	svc.wg.Wait()

	got, _, err := svc.Plan("ENG-1")
	require.NoError(t, err)
	assert.Equal(t, issueplan.StatusDraft, got.Status)
	assert.Equal(t, "v2", got.Summary)
	assert.Equal(t, "Refunds now share the rounding.", got.Reply)
	assert.Len(t, got.Rounds, 1)
	assert.Nil(t, got.Answers, "the new questions start unanswered")

	req, files = f.call(1)
	require.NotNil(t, req.Previous)
	assert.Equal(t, "v1", req.Previous.Summary)
	require.Len(t, req.Rounds, 1)
	assert.Equal(t, "Neither:\nkeep receipts as they are", req.Rounds[0].Answers["q2"])
	assert.Equal(t, "start small", req.Note, "the first message stays in the conversation")
	assert.Equal(t, "pasted text.txt,shot.png", files, "every file of the conversation is in the checkout")
	assert.Contains(t, issueplan.BuildPrompt(req), "Answer: Neither:\n  keep receipts as they are")

	// Approving keeps the conversation for the worker's handoff.
	approved, err := svc.ApprovePlan("ENG-1", map[string]string{"q1": "yes"})
	require.NoError(t, err)
	h := issueplan.RenderHandoff(approved, nil)
	assert.Contains(t, h, "Decision: on the total")
	assert.Contains(t, h, "> What about refunds?")
	assert.Contains(t, h, "`.itervox/attachments/pasted text.txt`")
}

// TestContinuePlanFailureKeepsThePlanAndCanBeRetried: a round whose draft
// fails leaves the plan's last content and the round in place, as failed;
// a retry drafts it again without adding a round. The conversation stops
// at MaxRounds.
func TestContinuePlanFailureKeepsThePlanAndCanBeRetried(t *testing.T) {
	f := &scriptedDraft{results: []scriptedResult{
		{c: issueplan.Content{Summary: "v1", Steps: []issueplan.Step{{ID: "s1", Title: "One"}}}},
		{err: errors.New("planner exploded")},
		{c: issueplan.Content{Summary: "v3", Steps: []issueplan.Step{{ID: "s1", Title: "Two"}}}},
	}}
	svc, _ := conversationService(t, f)
	ctx := context.Background()
	_, err := svc.StartPlan(ctx, "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()

	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Message: "split the step"})
	require.NoError(t, err)
	svc.wg.Wait()
	got, _, _ := svc.Plan("ENG-1")
	assert.Equal(t, issueplan.StatusFailed, got.Status)
	assert.Contains(t, got.Error, "planner exploded")
	assert.Equal(t, "v1", got.Summary, "the last plan is kept")
	require.Len(t, got.Rounds, 1)

	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Message: "x"})
	assert.ErrorIs(t, err, issueplan.ErrNotDraft, "a failed round is retried, not continued")
	p, err := svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Retry: true, Message: "ignored"})
	require.NoError(t, err)
	assert.Len(t, p.Rounds, 1, "a retry adds no round")
	svc.wg.Wait()
	got, _, _ = svc.Plan("ENG-1")
	assert.Equal(t, issueplan.StatusDraft, got.Status)
	assert.Equal(t, "v3", got.Summary)
	assert.Empty(t, got.Error)
	req, _ := f.call(2)
	require.Len(t, req.Rounds, 1)
	assert.Equal(t, "split the step", req.Rounds[0].Message)

	_, err = svc.store.Update("ENG-1", func(cur *issueplan.Plan, _ bool) error {
		cur.Rounds = make([]issueplan.Round, issueplan.MaxRounds)
		return nil
	})
	require.NoError(t, err)
	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Message: "one more"})
	assert.ErrorIs(t, err, issueplan.ErrTooManyRounds)

	_, err = svc.ContinuePlan(ctx, "ENG-404", server.PlanContinueRequest{})
	assert.ErrorIs(t, err, issueplan.ErrIssueNotFound)
	_, err = svc.ContinuePlan(ctx, "ENG-1", server.PlanContinueRequest{Attachments: []string{"0123456789abcdef"}})
	assert.ErrorIs(t, err, issueplan.ErrTooManyRounds, "the round limit is checked before any file")
}

// taskProject is a project with Itervox-only tasks, an attachments store
// and an orchestrator that has not started.
func taskProject(t *testing.T) (*config.Config, *orchestrator.Orchestrator, tracker.Tracker, *attachments.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{WorkflowPath: filepath.Join(dir, "WORKFLOW.md")}
	cfg.Tracker.ActiveStates = []string{"Todo"}
	cfg.Tracker.TerminalStates = []string{"Done"}
	cfg.Agent.Command = "claude"
	cfg.Agent.Backend = "claude"
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	tr := local.WithTasks(mt, local.New(local.Config{Dir: filepath.Join(dir, ".itervox", "issues"), Prefix: local.TaskPrefix,
		ActiveStates: cfg.Tracker.ActiveStates, TerminalStates: cfg.Tracker.TerminalStates}))
	orch := orchestrator.New(cfg, tr, nil, nil)
	store := attachments.NewStore(attachments.DirFor(cfg.WorkflowPath))
	orch.SetAttachmentStore(store)
	return cfg, orch, tr, store
}

func taskPlanService(t *testing.T, cfg *config.Config, orch *orchestrator.Orchestrator, tr tracker.Tracker, store *attachments.Store, f *scriptedDraft) *planService {
	t.Helper()
	svc := newPlanService(context.Background(), orch, cfg, tr, nil, cfg.WorkflowPath, "")
	svc.attach = store
	svc.draft = f.draft
	svc.checkout = func(context.Context, string) (issueplan.Checkout, func(), error) {
		return issueplan.Checkout{Dir: t.TempDir(), Grounded: true}, func() {}, nil
	}
	t.Cleanup(svc.Close)
	return svc
}

// TestCreateAndPlanHoldsTheTaskAndStartsItsPlan: "Create and plan" checks
// that a planner exists before creating anything, creates the task waiting
// for its plan, and starts the draft at once from the task's own
// instructions and files. Templates carry the flag; the setting and the
// planner reach the form; a waiting task can be started without a plan.
func TestCreateAndPlanHoldsTheTaskAndStartsItsPlan(t *testing.T) {
	cfg, orch, tr, store := taskProject(t)
	f := &scriptedDraft{results: []scriptedResult{{c: issueplan.Content{Summary: "Plan it.", Steps: []issueplan.Step{{ID: "s1", Title: "Do"}}}}}}
	svc := taskPlanService(t, cfg, orch, tr, store, f)
	a := newTasksAdapter(orch, cfg.WorkflowPath, svc, true)
	shot := stage(t, store, "shot.png", pngStart)

	// Through the create route, as the dashboard and `itervox task --plan`
	// send it: the route creates the task and starts its draft.
	srv := server.New(server.Config{
		Snapshot: func() server.StateSnapshot { return server.StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		AllowedHosts: []string{"example.com"}, // httptest's Host
		Tasks:        a, Plans: svc,
	})
	body, err := json.Marshal(server.TaskCreateRequest{Title: "Fix totals",
		Instructions: "Totals are off by a cent; see the screenshot.", Plan: true, Attachments: []string{shot.ID}})
	require.NoError(t, err)
	hreq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader(body))
	hreq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, hreq)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var out server.TaskCreateResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	assert.True(t, out.Planning, out.PlanError)
	assert.Equal(t, 1, out.Attachments)
	assert.True(t, orch.TaskWaitsForPlan(out.Identifier))
	svc.wg.Wait()
	p, ok, err := svc.Plan(out.Identifier)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, issueplan.StatusDraft, p.Status)
	req, files := f.call(0)
	assert.Equal(t, "Totals are off by a cent; see the screenshot.", req.TaskInstructions)
	require.Len(t, req.TaskAttachments, 1)
	assert.Equal(t, "shot.png", req.TaskAttachments[0].File)
	assert.Equal(t, "shot.png", files)

	row := issueTaskRow(orch, out.Identifier)
	require.NotNil(t, row)
	assert.True(t, row.PlanFirst)
	assert.Len(t, row.Attachments, 1)

	list := a.TaskTemplates()
	assert.True(t, list.Planner)
	assert.True(t, list.PlanFirst)
	require.NoError(t, a.SaveTaskTemplate("fix", server.TaskTemplateRow{Title: "Fix {{what}}", Plan: true}, false))
	tpl, err := tasktemplate.Read(tasktemplate.Dir(cfg.WorkflowPath), "fix")
	require.NoError(t, err)
	assert.True(t, tpl.Plan)
	assert.True(t, a.TaskTemplates().Templates[0].Plan)

	assert.ErrorIs(t, a.SkipTaskPlan(context.Background(), "ENG-404"), server.ErrTaskNotFound)
	require.NoError(t, a.SkipTaskPlan(context.Background(), out.Identifier))
	assert.False(t, orch.TaskWaitsForPlan(out.Identifier))
}

// TestCreateAndPlanWithoutAPlannerCreatesNothing: with no planner, the
// request is refused before the task exists.
func TestCreateAndPlanWithoutAPlannerCreatesNothing(t *testing.T) {
	cfg, orch, tr, store := taskProject(t)
	cfg.Agent.Command = ""
	svc := taskPlanService(t, cfg, orch, tr, store, &scriptedDraft{results: []scriptedResult{{}}})
	a := newTasksAdapter(orch, cfg.WorkflowPath, svc, false)
	_, err := a.CreateTask(context.Background(), server.TaskCreateRequest{Title: "Fix totals", Plan: true})
	var in *server.TaskInputError
	require.True(t, errors.As(err, &in), "%v", err)
	assert.Equal(t, "no_planner", in.Code)
	assert.Empty(t, orch.TaskSpecs(), "no task was created")
	assert.False(t, a.TaskTemplates().Planner)

	noPlans := newTasksAdapter(orch, cfg.WorkflowPath, nil, false)
	_, err = noPlans.CreateTask(context.Background(), server.TaskCreateRequest{Title: "Fix totals", Plan: true})
	require.True(t, errors.As(err, &in))
	assert.Equal(t, "no_planner", in.Code)
}
