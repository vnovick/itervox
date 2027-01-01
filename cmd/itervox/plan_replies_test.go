package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/planreply"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// questionsFake drafts a plan that asks two questions, and none from the
// revision noneFrom on (0: always asks).
type questionsFake struct {
	mu       sync.Mutex
	calls    []issueplan.DraftInput
	noneFrom int
}

func (f *questionsFake) draft(_ context.Context, in issueplan.DraftInput) (issueplan.Content, issueplan.Tokens, error) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	n := len(f.calls)
	f.mu.Unlock()
	c := issueplan.Content{Summary: "Do it.", Steps: []issueplan.Step{{ID: "s1", Title: "Add lookup"}, {ID: "s2", Title: "Wire it"}}}
	if f.noneFrom == 0 || n < f.noneFrom {
		zero := 0
		c.Questions = []issueplan.Question{
			{ID: "q1", Text: "Fail after how many tries?", Options: []string{"three tries", "five tries"}, Recommended: &zero},
			{ID: "q2", Text: "Which queue?"},
		}
	}
	return c, issueplan.Tokens{}, nil
}

func (f *questionsFake) call(i int) issueplan.DraftInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i]
}

// newQuestionsService is a plan service with a running orchestrator (it
// dispatches nothing) and agent.inline_input as given.
func newQuestionsService(t *testing.T, f *questionsFake, inline bool) (*planService, *orchestrator.Orchestrator, *tracker.MemoryTracker) {
	t.Helper()
	svc, _ := newTestPlanService(t, &planDraftFake{})
	svc.draft = f.draft
	svc.cfg.Agent.InlineInput = inline
	svc.cfg.Agent.MaxConcurrentAgents = 0
	svc.cfg.Tracker.ActiveStates = []string{"Todo"}
	svc.cfg.Tracker.TerminalStates = []string{"Done"}
	svc.cfg.Polling.IntervalMs = 20
	svc.cfg.Workspace.Root = t.TempDir()
	orch := orchestrator.New(svc.cfg, svc.tracker, nil, workspace.NewManager(svc.cfg))
	svc.orch = orch
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = orch.Run(ctx) }()
	t.Cleanup(func() {
		svc.Close()
		cancel()
		<-done
	})
	return svc, orch, svc.tracker.(*tracker.MemoryTracker)
}

func issueComments(t *testing.T, tr *tracker.MemoryTracker) []domain.Comment {
	t.Helper()
	issue, err := tr.FetchIssueByIdentifier(context.Background(), "ENG-1")
	require.NoError(t, err)
	return issue.Comments
}

// draftWithQuestions starts ENG-1's plan and waits for its first draft.
func draftWithQuestions(t *testing.T, svc *planService) issueplan.Plan {
	t.Helper()
	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	p, ok, err := svc.store.Load("ENG-1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, issueplan.StatusDraft, p.Status)
	return p
}

// waitDraft waits until ENG-1's plan is a finished draft at revision.
func waitDraft(t *testing.T, svc *planService, revision int) issueplan.Plan {
	t.Helper()
	var p issueplan.Plan
	require.Eventually(t, func() bool {
		var ok bool
		p, ok, _ = svc.store.Load("ENG-1")
		return ok && p.Revision == revision && p.Status == issueplan.StatusDraft
	}, 5*time.Second, 10*time.Millisecond)
	return p
}

// TestPlanQuestionsAreAskedInTheTracker (#409): with agent.inline_input a
// draft's questions are asked in one managed tracker comment, numbered with
// lettered options and the planner's pick marked, recorded on the plan;
// the feed says the plan waits (count only), and the comment never goes
// back to the planner.
func TestPlanQuestionsAreAskedInTheTracker(t *testing.T) {
	f := &questionsFake{}
	svc, orch, tr := newQuestionsService(t, f, true)
	p := draftWithQuestions(t, svc)

	require.NotNil(t, p.QuestionsPost)
	assert.Equal(t, 1, p.QuestionsPost.Revision)
	comments := issueComments(t, tr)
	require.Len(t, comments, 2, "the issue's own comment and the questions")
	asked := comments[1]
	assert.Equal(t, asked.ID, p.QuestionsPost.CommentID)
	for _, want := range []string{"The planner has 2 questions", "(revision 1)", "**Q1.** Fail after how many tries?",
		"- A. three tries (recommended)", "- B. five tries", "**Q2.** Which queue?", "`Q1: B; Q2: other — your own words`", "Approving the plan stays on its Plan tab",
		planreply.Marker} {
		assert.Contains(t, asked.Body, want)
	}
	assert.True(t, tracker.IsManagedComment(asked), "no reply finder takes it for a person's")
	assert.False(t, strings.HasPrefix(asked.Body, workerQuestionPrefix), "a claim read never rebuilds a worker question from it")

	require.Eventually(t, func() bool {
		for _, ev := range orch.Feed(0, 100).Events {
			if ev.Kind == orchestrator.FeedPlanQuestions && ev.Identifier == "ENG-1" && ev.Payload.Count == 2 {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the hub learns the plan waits on two answers")

	_, err := svc.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
	require.NoError(t, err)
	svc.wg.Wait()
	assert.Equal(t, []string{"please hurry"}, f.call(1).Request.Comments, "the planner never reads its own questions back")
}

// TestPlanQuestionsStayOffTheTracker: without agent.inline_input, or while
// the issue waits on a worker's question (whose replies are the worker's),
// the questions are not asked in the tracker; the feed still says so.
func TestPlanQuestionsStayOffTheTracker(t *testing.T) {
	svc, orch, tr := newQuestionsService(t, &questionsFake{}, false)
	p := draftWithQuestions(t, svc)
	assert.Nil(t, p.QuestionsPost)
	assert.Len(t, issueComments(t, tr), 1)
	require.Eventually(t, func() bool {
		for _, ev := range orch.Feed(0, 100).Events {
			if ev.Kind == orchestrator.FeedPlanQuestions {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "Slack is told without inline input")
	svc.ensureReplyWatcher() // reading replies is off too
	tr.AddHumanComment("id-1", "Q1: A")
	svc.checkPlanReplies(context.Background())
	got, _, _ := svc.store.Load("ENG-1")
	assert.Equal(t, 1, got.Revision)

	busy, _, btr := newQuestionsService(t, &questionsFake{}, true)
	busy.workerQuestion = func(string) bool { return true }
	p = draftWithQuestions(t, busy)
	assert.Nil(t, p.QuestionsPost)
	assert.Len(t, issueComments(t, btr), 1)
}

// TestATrackerReplyContinuesThePlanOnce: a person's reply to the questions
// comment continues the plan (answers by option or own words, the rest as
// the message, Via tracker), is answered in the tracker, and is taken once.
func TestATrackerReplyContinuesThePlanOnce(t *testing.T) {
	f := &questionsFake{noneFrom: 2}
	svc, _, tr := newQuestionsService(t, f, true)
	draftWithQuestions(t, svc)
	tr.AddHumanComment("id-1", "Q1: B\nQ2: other — the slow lane\nKeep it small.")

	svc.checkPlanReplies(context.Background())
	p := waitDraft(t, svc, 2)
	require.Len(t, p.Rounds, 1)
	r := p.Rounds[0]
	assert.Equal(t, map[string]string{"q1": "five tries", "q2": "the slow lane"}, r.Answers)
	assert.Equal(t, "Keep it small.", r.Message)
	assert.Equal(t, issueplan.ViaTracker, r.Via)
	assert.Equal(t, issueplan.StatusDraft, p.Status, "a reply never approves")
	assert.Nil(t, p.QuestionsPost, "revision 2 asks nothing")

	second := f.call(1).Request
	require.Len(t, second.Rounds, 1)
	assert.Equal(t, "five tries", second.Rounds[0].Answers["q1"], "the planner gets the answers as a round")
	for _, c := range second.Comments {
		assert.NotContains(t, c, planreply.Marker, "nor its own questions thread")
	}

	svc.wg.Wait()
	comments := issueComments(t, tr)
	ack := comments[len(comments)-1]
	assert.Contains(t, ack.Body, "Thanks, Human: these questions are answered")
	for _, c := range comments {
		assert.NotContains(t, c.Body, "no longer read", "a tracker reply is acknowledged, not closed as answered elsewhere")
	}
	assert.True(t, tracker.IsManagedComment(ack))
	assert.Contains(t, ack.Body, planreply.Marker)

	svc.checkPlanReplies(context.Background())
	svc.wg.Wait()
	got, _, _ := svc.store.Load("ENG-1")
	assert.Equal(t, 2, got.Revision, "the reply is taken once")
	assert.Len(t, f.calls, 2)
}

// TestAReplyAfterAWorkerQuestionIsTheWorkers: the reply finder takes the
// first person's comment after the questions and stops at a worker's
// question; the watcher leaves an issue alone while it waits on one.
func TestAReplyAfterAWorkerQuestionIsTheWorkers(t *testing.T) {
	post := domain.Comment{ID: "c1", Body: "questions", AuthorID: "bot", AuthorName: "Itervox"}
	human := func(id, body string) domain.Comment {
		return domain.Comment{ID: id, Body: body, AuthorID: "u1", AuthorName: "Ann"}
	}
	got, ok := planQuestionReply([]domain.Comment{post, {ID: "w", Body: workerQuestionPrefix + "\n\nWhich DB?"}, human("h", "Q1: A")}, "c1")
	assert.False(t, ok, "a reply after a worker's question is the worker's: %+v", got)

	got, ok = planQuestionReply([]domain.Comment{
		human("before", "Q1: B"), post,
		{ID: "m", Body: tracker.MarkManagedComment("a note")},
		{ID: "self", Body: "Q1: A", AuthorID: "bot"},
		human("empty", "  "),
		human("h", "Q1: A"), human("later", "Q2: x"),
	}, "c1")
	require.True(t, ok)
	assert.Equal(t, "h", got.ID, "itervox's notes, its own account, empty comments and earlier comments are skipped")

	_, ok = planQuestionReply([]domain.Comment{human("h", "Q1: A")}, "c1")
	assert.False(t, ok, "no questions comment, no reply")

	svc, _, tr := newQuestionsService(t, &questionsFake{}, true)
	draftWithQuestions(t, svc)
	waiting := true
	svc.workerQuestion = func(string) bool { return waiting }
	tr.AddHumanComment("id-1", "Q1: A")
	svc.checkPlanReplies(context.Background())
	p, _, _ := svc.store.Load("ENG-1")
	assert.Equal(t, 1, p.Revision, "not while a worker question waits")
	waiting = false
	svc.checkPlanReplies(context.Background())
	waitDraft(t, svc, 2)
}

// TestPlanAnsweredElsewhereClosesTheTrackerQuestions: a plan answered on
// the dashboard or in Slack, approved, discarded or redrafted answers its
// tracker questions with a note, and a later reply there is not read.
func TestPlanAnsweredElsewhereClosesTheTrackerQuestions(t *testing.T) {
	f := &questionsFake{noneFrom: 2}
	svc, _, tr := newQuestionsService(t, f, true)
	draftWithQuestions(t, svc)
	_, err := svc.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "go", Via: issueplan.ViaSlack})
	require.NoError(t, err)
	waitDraft(t, svc, 2)
	svc.wg.Wait()
	comments := issueComments(t, tr)
	assert.Contains(t, comments[len(comments)-1].Body, "answered in Slack, so replies here are no longer read")
	tr.AddHumanComment("id-1", "Q1: A")
	svc.checkPlanReplies(context.Background())
	svc.wg.Wait()
	p, _, _ := svc.store.Load("ENG-1")
	assert.Equal(t, 2, p.Revision, "the old questions are not read")

	_, err = svc.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "again", Revision: 1})
	assert.ErrorIs(t, err, issueplan.ErrRevisionChanged, "a late answer to revision 1 never lands on revision 2")

	for _, tc := range []struct {
		name string
		act  func(*planService) error
		note string
	}{
		{"dashboard", func(s *planService) error {
			_, err := s.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "go"})
			return err
		}, "answered on the dashboard"},
		{"approve", func(s *planService) error {
			p, err := s.ApprovePlan("ENG-1", nil)
			if err != nil {
				return err
			}
			// Approval could not be queued: the plan is a draft again, and its
			// tracker questions stay closed, as the note said.
			return s.RevertApproval("ENG-1", p.Revision)
		}, "The plan was approved"},
		{"discard", func(s *planService) error { return s.DiscardPlan("ENG-1") }, "The plan was discarded"},
		{"redraft", func(s *planService) error {
			_, err := s.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
			return err
		}, "The plan was redrafted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, tr := newQuestionsService(t, &questionsFake{noneFrom: 2}, true)
			draftWithQuestions(t, s)
			require.NoError(t, tc.act(s))
			s.wg.Wait()
			comments := issueComments(t, tr)
			last := comments[len(comments)-1]
			assert.Contains(t, last.Body, tc.note)
			assert.True(t, tracker.IsManagedComment(last))
			if p, ok, _ := s.store.Load("ENG-1"); ok {
				assert.False(t, waitsOnTrackerReply(p), "its replies are no longer read")
			}
		})
	}
}

// TestPlanReplyWatcherStartsOnlyWhenNeeded: at startup the watcher runs
// only for a saved plan whose questions wait on a tracker reply; asking
// them starts it; Close stops it.
func TestPlanReplyWatcherStartsOnlyWhenNeeded(t *testing.T) {
	svc, _, _ := newQuestionsService(t, &questionsFake{}, true)
	svc.resumeReplyWatch()
	svc.mu.Lock()
	assert.Nil(t, svc.stopReplies, "nothing to watch")
	svc.mu.Unlock()

	draftWithQuestions(t, svc)
	svc.mu.Lock()
	assert.NotNil(t, svc.stopReplies, "asking in the tracker starts it")
	svc.mu.Unlock()

	again, _, _ := newQuestionsService(t, &questionsFake{}, true)
	again.store = svc.store // a restart over the same plan files
	again.resumeReplyWatch()
	again.mu.Lock()
	assert.NotNil(t, again.stopReplies, "a restart resumes it")
	again.mu.Unlock()
	again.Close()
	again.repliesWg.Wait()
}

// TestPlanReplyBoundsAreThePlans: what planreply.Parse returns (in Slack
// and in the tracker) always fits the plan's own limits, so the daemon
// takes every reply it reads.
func TestPlanReplyBoundsAreThePlans(t *testing.T) {
	assert.Equal(t, issueplan.MaxAnswerBytes, planreply.MaxAnswerBytes)
	assert.Equal(t, issueplan.MaxNoteBytes, planreply.MaxMessageBytes)
}

// planAnsweredEvents are ENG-1's plan_answered feed events as
// "outcome/via".
func planAnsweredEvents(orch *orchestrator.Orchestrator) []string {
	var out []string
	for _, ev := range orch.Feed(0, 500).Events {
		if ev.Kind == orchestrator.FeedPlanAnswered && ev.Identifier == "ENG-1" {
			out = append(out, ev.Payload.Outcome+"/"+ev.Payload.Via)
		}
	}
	return out
}

// TestPlanAnsweredTellsTheHubHowQuestionsClosed (#409 follow-up): each way
// a plan's open questions close sends one plan_answered feed event (the
// outcome, and where an answer came from; never the answers), so the hub
// marks its Slack posts of them; a plan that asked nothing sends none.
func TestPlanAnsweredTellsTheHubHowQuestionsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(*planService, *tracker.MemoryTracker) error
		want string
	}{
		{"dashboard", func(s *planService, _ *tracker.MemoryTracker) error {
			_, err := s.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "go"})
			return err
		}, "answered/dashboard"},
		{"slack", func(s *planService, _ *tracker.MemoryTracker) error {
			_, err := s.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "go", Via: issueplan.ViaSlack, Revision: 1})
			return err
		}, "answered/slack"},
		{"tracker", func(s *planService, tr *tracker.MemoryTracker) error {
			tr.AddHumanComment("id-1", "Q1: A")
			s.checkPlanReplies(context.Background())
			return nil
		}, "answered/tracker"},
		{"approve", func(s *planService, _ *tracker.MemoryTracker) error {
			_, err := s.ApprovePlan("ENG-1", nil)
			return err
		}, "approved/"},
		{"split", func(s *planService, _ *tracker.MemoryTracker) error {
			_, err := s.SplitPlan(context.Background(), "ENG-1", nil, true)
			return err
		}, "split/"},
		{"discard", func(s *planService, _ *tracker.MemoryTracker) error { return s.DiscardPlan("ENG-1") }, "discarded/"},
		{"redraft", func(s *planService, _ *tracker.MemoryTracker) error {
			_, err := s.StartPlan(context.Background(), "ENG-1", server.PlanDraftRequest{})
			return err
		}, "redrafted/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, orch, tr := newQuestionsService(t, &questionsFake{noneFrom: 2}, true)
			draftWithQuestions(t, s)
			require.NoError(t, tc.act(s, tr))
			s.wg.Wait()
			require.Eventually(t, func() bool { return len(planAnsweredEvents(orch)) > 0 }, 5*time.Second, 10*time.Millisecond)
			time.Sleep(30 * time.Millisecond) // a second event would have arrived by now
			assert.Equal(t, []string{tc.want}, planAnsweredEvents(orch))
		})
	}

	// Revision 2 asks nothing: closing it tells nobody.
	s, orch, _ := newQuestionsService(t, &questionsFake{noneFrom: 2}, true)
	draftWithQuestions(t, s)
	_, err := s.ContinuePlan(context.Background(), "ENG-1", server.PlanContinueRequest{Message: "go"})
	require.NoError(t, err)
	waitDraft(t, s, 2)
	_, err = s.ApprovePlan("ENG-1", nil)
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, []string{"answered/dashboard"}, planAnsweredEvents(orch), "approving a plan that asked nothing sends no event")
}
