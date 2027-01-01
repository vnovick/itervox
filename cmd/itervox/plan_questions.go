package main

// Plan questions outside the dashboard (#409). A draft that asks the
// operator something is announced on the feed (plan_questions: the hub
// posts the questions in the issue's Slack thread, reading the plan over
// this daemon's API) and, with agent.inline_input, asked in a managed
// tracker comment. A person's reply to that comment continues the plan
// through ContinuePlan, the same path as POST .../plan/continue, bound to
// the revision it answers; a reply never approves. The comment is answered
// in the tracker when its reply is taken, and closed when the plan is
// answered elsewhere, approved, split or discarded, so nobody answers
// twice. None of it is orchestrator State: the posted comment is recorded
// on the plan (Plan.QuestionsPost) and the watcher is the plan service's
// own goroutine.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/planreply"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// planTrackerTimeout bounds one tracker call of this file; planReplyMax
// bounds the issues one watcher pass reads.
const (
	planTrackerTimeout = 15 * time.Second
	planReplyMax       = 10
)

// workerQuestionPrefix opens a worker's input-required comment
// (orchestrator.itervoxCommentPrefix): a reply after one is the worker's.
const workerQuestionPrefix = "🤖 **Agent needs your input**"

// replyQuestions is qs as planreply reads them.
func replyQuestions(qs []issueplan.Question) []planreply.Question {
	out := make([]planreply.Question, 0, len(qs))
	for _, q := range qs {
		out = append(out, planreply.Question{ID: q.ID, Text: q.Text, Options: q.Options, Recommended: q.Recommended})
	}
	return out
}

// planComment is a managed comment of the plan's questions thread: it
// carries planreply.Marker, so the planner never reads it back, and the
// managed marker, so no reply finder takes it for a person's.
func planComment(body string) string {
	return tracker.MarkManagedComment(strings.TrimSpace(body) + "\n\n" + planreply.Marker)
}

// planQuestionsComment asks p's open questions in the tracker.
func planQuestionsComment(p issueplan.Plan) string {
	n := fmt.Sprintf("%d questions", len(p.Questions))
	if len(p.Questions) == 1 {
		n = "a question"
	}
	title := fmt.Sprintf("🗺️ **The planner has %s before it finishes this plan** (revision %d)", n, p.Revision)
	return planComment(planreply.Render(title, replyQuestions(p.Questions), planreply.Markdown))
}

// answeredNote closes a plan's tracker questions answered elsewhere.
func answeredNote(via string) string {
	where := "on the dashboard"
	if via == issueplan.ViaSlack {
		where = "in Slack"
	}
	return "These questions were answered " + where + ", so replies here are no longer read. The planner is drafting the next revision."
}

func (s *planService) baseCtx() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

// waitsOnWorkerQuestion reports whether identifier waits on a worker's
// question (or a guardrail approval): its tracker replies are the
// worker's, so plan questions are neither asked nor read there meanwhile.
func (s *planService) waitsOnWorkerQuestion(identifier string) bool {
	if s.workerQuestion != nil {
		return s.workerQuestion(identifier)
	}
	_, ok := s.orch.Snapshot().InputRequiredIssues[identifier]
	return ok
}

// announcePlanQuestions tells people that p, just saved, waits on their
// answers: a feed event for the hub and, with agent.inline_input, a
// tracker comment whose replies the watcher reads.
func (s *planService) announcePlanQuestions(p issueplan.Plan, issue domain.Issue) {
	if s.orch == nil || p.Status != issueplan.StatusDraft || len(p.Questions) == 0 {
		return
	}
	s.orch.RecordFeedEvent(orchestrator.FeedEvent{Kind: orchestrator.FeedPlanQuestions, Identifier: p.Identifier,
		Payload: orchestrator.FeedPayload{Count: len(p.Questions)}})
	if !s.orch.InlineInputCfg() || s.waitsOnWorkerQuestion(p.Identifier) {
		return
	}
	ctx, cancel := context.WithTimeout(s.baseCtx(), planTrackerTimeout)
	defer cancel()
	c, err := s.tracker.CreateComment(ctx, issue.ID, planQuestionsComment(p))
	if err != nil || c == nil || c.ID == "" {
		s.logger.Warn("planner: could not ask the plan's questions in the tracker; they wait in the dashboard",
			"identifier", p.Identifier, "error", err)
		return
	}
	post := &issueplan.QuestionsPost{Revision: p.Revision, CommentID: c.ID, PostedAt: time.Now().UTC()}
	if _, err := s.store.Update(p.Identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists || cur.Revision != p.Revision || cur.Status != issueplan.StatusDraft {
			return issueplan.ErrRevisionChanged
		}
		cur.QuestionsPost = post
		return nil
	}); err != nil {
		// Answered, approved or discarded while the comment was posted.
		s.postPlanNote(ctx, issue.ID, "This plan moved on before these questions were asked, so replies here are not read.")
		return
	}
	s.ensureReplyWatcher()
}

// postPlanNote posts a managed note in the plan's questions thread.
func (s *planService) postPlanNote(ctx context.Context, issueID, note string) {
	if _, err := s.tracker.CreateComment(ctx, issueID, planComment(note)); err != nil {
		s.logger.Warn("planner: could not post a note on the plan's tracker questions", "error", err)
	}
}

// closeQuestions answers p's tracker questions with note when p asked
// them in the tracker: the plan was answered elsewhere, approved, split or
// discarded. It posts on its own goroutine (joined by wg); issue is nil
// when the caller has not read it.
func (s *planService) closeQuestions(p issueplan.Plan, issue *domain.Issue, note string) {
	if p.QuestionsPost == nil || p.QuestionsPost.Revision != p.Revision {
		return
	}
	s.wg.Add(1)
	go func() {
		defer orchestrator.RecoverGoroutine("planner-close-questions", p.Identifier, nil)
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.baseCtx(), planTrackerTimeout)
		defer cancel()
		id := ""
		if issue != nil {
			id = issue.ID
		} else if got, err := s.tracker.FetchIssueByIdentifier(ctx, p.Identifier); err == nil && got != nil {
			id = got.ID
		}
		if id == "" {
			s.logger.Warn("planner: could not close the plan's tracker questions: the issue could not be read", "identifier", p.Identifier)
			return
		}
		s.postPlanNote(ctx, id, note)
	}()
}

// How a plan's open questions were closed (the plan_answered outcome).
const (
	planAnswered  = "answered"
	planApproved  = "approved"
	planSplit     = "split"
	planDiscarded = "discarded"
	planRedrafted = "redrafted"
)

// announcePlanClosed tells the hub that p's open questions were closed
// (outcome; via for an answer), so it marks its Slack posts of them. Only
// when p was a draft that asked something: a plan with no open questions
// has no post to mark.
func (s *planService) announcePlanClosed(p issueplan.Plan, outcome, via string) {
	if s.orch == nil || p.Status != issueplan.StatusDraft || len(p.Questions) == 0 {
		return
	}
	s.orch.RecordFeedEvent(orchestrator.FeedEvent{Kind: orchestrator.FeedPlanAnswered, Identifier: p.Identifier,
		Payload: orchestrator.FeedPayload{Outcome: outcome, Via: via}})
}

// ensureReplyWatcher starts the watcher of plan replies in the tracker
// once; it runs until Close (joined by repliesWg).
func (s *planService) ensureReplyWatcher() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.stopReplies != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.baseCtx())
	s.stopReplies = cancel
	every := time.Duration(s.cfg.Polling.IntervalMs) * time.Millisecond // load-time
	if every < 10*time.Second {
		every = 30 * time.Second
	}
	s.repliesWg.Add(1)
	go func() {
		defer orchestrator.RecoverGoroutine("planner-replies", "", nil)
		defer s.repliesWg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.checkPlanReplies(ctx)
			}
		}
	}()
}

// resumeReplyWatch starts the watcher at startup when a saved plan still
// waits on a tracker reply.
func (s *planService) resumeReplyWatch() {
	plans, _ := s.store.List()
	for _, p := range plans {
		if waitsOnTrackerReply(p) {
			s.ensureReplyWatcher()
			return
		}
	}
}

// waitsOnTrackerReply reports whether p's current questions were asked in
// the tracker and are still open.
func waitsOnTrackerReply(p issueplan.Plan) bool {
	post := p.QuestionsPost
	return post != nil && post.Revision == p.Revision && post.CommentID != "" &&
		p.Status == issueplan.StatusDraft && len(p.Questions) > 0
}

// checkPlanReplies is one watcher pass: each plan whose questions wait on
// a tracker reply (planReplyMax at most) is continued with the first one.
func (s *planService) checkPlanReplies(ctx context.Context) {
	if s.orch == nil || !s.orch.InlineInputCfg() {
		return // agent.inline_input off: plans are answered in the dashboard
	}
	plans, _ := s.store.List()
	read := 0
	for _, p := range plans {
		if !waitsOnTrackerReply(p) || s.running(p.Identifier) || s.waitsOnWorkerQuestion(p.Identifier) {
			continue
		}
		if read == planReplyMax {
			return
		}
		read++
		s.takePlanReply(ctx, p)
	}
}

// takePlanReply continues p with the first reply to its questions comment.
func (s *planService) takePlanReply(ctx context.Context, p issueplan.Plan) {
	rctx, cancel := context.WithTimeout(ctx, planTrackerTimeout)
	defer cancel()
	issue, err := s.tracker.FetchIssueByIdentifier(rctx, p.Identifier)
	if err != nil || issue == nil {
		s.logger.Debug("planner: could not read the issue for plan replies", "identifier", p.Identifier, "error", err)
		return
	}
	reply, ok := planQuestionReply(issue.Comments, p.QuestionsPost.CommentID)
	if !ok {
		return
	}
	answers, message := planreply.Parse(replyQuestions(p.Questions), reply.Body) // bounded to the plan's limits
	_, err = s.ContinuePlan(ctx, p.Identifier, server.PlanContinueRequest{
		Answers: answers, Message: message, Revision: p.Revision, Via: issueplan.ViaTracker})
	switch {
	case err == nil:
		who := "you"
		if name := strings.TrimSpace(reply.AuthorName); name != "" {
			who = name
		}
		s.logger.Info("planner: a tracker reply answered the plan's questions", "identifier", p.Identifier, "revision", p.Revision)
		s.postPlanNote(rctx, issue.ID, "Thanks, "+who+": these questions are answered, and the planner is drafting the next revision. "+
			"Any new questions get a new comment. Approving the plan stays on its Plan tab.")
	case errors.Is(err, issueplan.ErrRevisionChanged), errors.Is(err, issueplan.ErrNotDraft),
		errors.Is(err, issueplan.ErrDrafting), errors.Is(err, issueplan.ErrNoPlan):
		// The plan moved on meanwhile: its own closing note says so.
	case errors.Is(err, issueplan.ErrRunLive), errors.Is(err, server.ErrDraining), errors.Is(err, server.ErrHalted),
		errors.Is(err, server.ErrBackendLimited):
		// Not admitted now (a run is live, the daemon drains or is halted):
		// the reply waits for a later pass.
		s.logger.Debug("planner: a tracker reply to the plan's questions waits", "identifier", p.Identifier, "reason", err)
	default:
		s.logger.Warn("planner: a tracker reply to the plan's questions could not continue the plan; it is tried again",
			"identifier", p.Identifier, "error", err)
	}
}

// planQuestionReply is the first person's reply to the questions comment
// postID: a comment after it that Itervox did not write, by someone other
// than the comment's author, and before any worker question (a reply after
// one is the worker's). An empty comment is no reply.
func planQuestionReply(comments []domain.Comment, postID string) (domain.Comment, bool) {
	at := -1
	for i, c := range comments {
		if c.ID == postID {
			at = i
			break
		}
	}
	if at < 0 {
		return domain.Comment{}, false
	}
	post := comments[at]
	for _, c := range comments[at+1:] {
		if strings.HasPrefix(c.Body, workerQuestionPrefix) {
			return domain.Comment{}, false
		}
		if tracker.IsManagedComment(c) || strings.Contains(c.Body, planreply.Marker) || sameAuthor(c, post) ||
			strings.TrimSpace(c.Body) == "" {
			continue
		}
		return c, true
	}
	return domain.Comment{}, false
}

// sameAuthor reports whether two comments have the same known author: by
// ID, else by name (the orchestrator's reply finder uses the same rule).
func sameAuthor(a, b domain.Comment) bool {
	if a.AuthorID != "" && b.AuthorID != "" {
		return a.AuthorID == b.AuthorID
	}
	return a.AuthorName != "" && b.AuthorName != "" && strings.EqualFold(a.AuthorName, b.AuthorName)
}
