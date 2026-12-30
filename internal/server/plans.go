package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
)

// plans.go — an issue's plan (internal/issueplan): a planner agent drafts
// what will change before a worker starts; the operator answers its open
// questions and approves it, which queues it as the first handoff of the
// issue's next worker run and dispatches the issue through the same path
// as review-continue (every gate a tick applies).
//
// The plan is a conversation: the operator answers the planner's questions
// (an option, or their own words), writes back and attaches files
// (attachments.go), and asks for the next revision with plan/continue,
// round after round, until they approve. The task stays where it is
// meanwhile: an issue the plan gate holds (a labelled issue, or a task
// created with "Create and plan") waits for the approval.
//
// GET is viewer; drafting, continuing, approving and discarding are
// operator (route_scopes.go). Plan text is never logged and never put on
// the feed.
// Every answer carries the plan with the failure hotspots its steps touch
// (plan_hotspots.go).

// CapabilityIssuePlan is advertised in StateSnapshot.Capabilities when the
// daemon serves the plan routes.
const CapabilityIssuePlan = "issue_plan"

// PlanService drafts and keeps issues' plans. cmd/itervox implements it;
// safe off the event loop.
type PlanService interface {
	// Plan returns identifier's plan; false when it has none.
	Plan(identifier string) (issueplan.Plan, bool, error)
	// StartPlan saves a drafting plan (a fresh conversation) and starts the
	// planner. It returns issueplan.ErrDrafting, issueplan.ErrRunLive,
	// issueplan.ErrNoPlanner, issueplan.ErrIssueNotFound, ErrDraining,
	// ErrHalted, ErrBackendLimited or an attachments error.
	StartPlan(ctx context.Context, identifier string, req PlanDraftRequest) (issueplan.Plan, error)
	// ContinuePlan records the operator's answers, message and files as a
	// round of the conversation and starts the next revision (or, with
	// Retry, drafts a round that failed again): StartPlan's errors, and
	// issueplan.ErrNotDraft, issueplan.ErrTooManyRounds or
	// issueplan.ErrNothingToRetry.
	ContinuePlan(ctx context.Context, identifier string, req PlanContinueRequest) (issueplan.Plan, error)
	// ApprovePlan marks the draft approved with the operator's answers
	// (issueplan.ErrNotDraft, issueplan.ErrNoPlan).
	ApprovePlan(identifier string, answers map[string]string) (issueplan.Plan, error)
	// RevertApproval gives revision back its draft status when it could
	// not be queued.
	RevertApproval(identifier string, revision int) error
	// DiscardPlan cancels a draft in progress and deletes the plan.
	DiscardPlan(identifier string) error
	// SplitPlan turns a draft into one tracker sub-issue per step (or
	// resumes a split that stopped part way); dispatch creates them in the
	// first active state, else the first backlog state.
	SplitPlan(ctx context.Context, identifier string, answers map[string]string, dispatch bool) (issueplan.Plan, error)
}

// PlanSplitRequest is POST /api/v1/issues/{identifier}/plan/split.
type PlanSplitRequest struct {
	Answers map[string]string `json:"answers,omitempty"`
	// Dispatch creates the sub-issues in the first active state, so the
	// tick starts the independent ones; false creates them in the first
	// backlog state. Defaults to true.
	Dispatch *bool `json:"dispatch,omitempty"`
}

// PlanDraftRequest is POST /api/v1/issues/{identifier}/plan: a fresh
// draft, with the operator's guidance and the ids of files they uploaded
// (POST /api/v1/attachments).
type PlanDraftRequest struct {
	Note        string   `json:"note,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
}

// PlanContinueRequest is POST /api/v1/issues/{identifier}/plan/continue:
// the operator's answers to the current questions (an option or their own
// words), what they write to the planner and the files they attach.
// Retry drafts the last round again after it failed, with nothing new.
type PlanContinueRequest struct {
	Answers     map[string]string `json:"answers,omitempty"`
	Message     string            `json:"message,omitempty"`
	Attachments []string          `json:"attachments,omitempty"`
	Retry       bool              `json:"retry,omitempty"`
	// Revision, when set, is the revision whose questions this round
	// answers: a plan that has moved on since refuses it
	// (issueplan.ErrRevisionChanged, a 409), so a late answer from Slack
	// or the tracker never lands on the next round (#409).
	Revision int `json:"revision,omitempty"`
	// Via is where the answer was written: "" (the dashboard, the CLI,
	// the API) or issueplan.ViaSlack (the hub). The daemon's own tracker
	// reply watcher sets issueplan.ViaTracker. Recorded on the round.
	Via string `json:"via,omitempty"`
}

// PlanApproveRequest is POST /api/v1/issues/{identifier}/plan/approve.
type PlanApproveRequest struct {
	Answers map[string]string `json:"answers,omitempty"`
	// MoveToActive moves an issue outside the active states to the first
	// active state (the board's Dispatch). Defaults to true.
	MoveToActive *bool `json:"moveToActive,omitempty"`
}

// PlanApproveResponse is the 200 body of POST .../plan/approve.
type PlanApproveResponse struct {
	Plan     PlanResponse `json:"plan"`
	QueuedAt string       `json:"queuedAt"`
	MovedTo  string       `json:"movedTo,omitempty"`
	Resumed  bool         `json:"resumed,omitempty"`
}

func (s *Server) planIdentifier(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.plans == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "planning is not available")
		return "", false
	}
	id := chi.URLParam(r, "identifier")
	if !issueplan.ValidIdentifier(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid issue identifier")
		return "", false
	}
	return id, true
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	p, found, err := s.plans.Plan(id)
	switch {
	case err != nil:
		writeClientError(w, "plan_unreadable", issueError(id, err))
	case !found:
		writeError(w, http.StatusNotFound, "no_plan", "the issue has no plan")
	default:
		writeJSON(w, http.StatusOK, s.planResponse(r.Context(), p))
	}
}

func (s *Server) handleDraftPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	var req PlanDraftRequest
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}
	req.Note = strings.TrimSpace(req.Note)
	if len(req.Note) > issueplan.MaxNoteBytes {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "note exceeds 16 KiB", "note")
		return
	}
	if len(req.Attachments) > issueplan.MaxAttachmentsPerRound {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "too many attachments", "attachments")
		return
	}
	if s.issueRunID(id) != "" {
		writeError(w, http.StatusConflict, "run_live", "the issue has a live run: plan it once the run ends")
		return
	}
	p, err := s.plans.StartPlan(r.Context(), id, req)
	if err != nil {
		writePlanError(w, id, err)
		return
	}
	slog.Info("plans: drafting started", "identifier", id, "revision", p.Revision, "attachments", len(req.Attachments))
	writeJSON(w, http.StatusAccepted, s.planResponse(r.Context(), p))
}

func (s *Server) handleContinuePlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	var req PlanContinueRequest
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}
	req.Message = strings.TrimSpace(req.Message)
	if len(req.Message) > issueplan.MaxNoteBytes {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "message exceeds 16 KiB", "message")
		return
	}
	if !validPlanAnswers(w, req.Answers) {
		return
	}
	if req.Via != "" && req.Via != issueplan.ViaSlack {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", `via must be "slack" or left out`, "via")
		return
	}
	if req.Revision < 0 {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "revision must be a plan revision", "revision")
		return
	}
	if len(req.Attachments) > issueplan.MaxAttachmentsPerRound {
		writeErrorWithField(w, http.StatusBadRequest, "bad_request", "too many attachments", "attachments")
		return
	}
	if s.issueRunID(id) != "" {
		writeError(w, http.StatusConflict, "run_live", "the issue has a live run: plan it once the run ends")
		return
	}
	p, err := s.plans.ContinuePlan(r.Context(), id, req)
	if err != nil {
		writePlanError(w, id, err)
		return
	}
	slog.Info("plans: planning continued", "identifier", id, "revision", p.Revision, "rounds", len(p.Rounds),
		"answers", len(req.Answers), "attachments", len(req.Attachments), "retry", req.Retry)
	writeJSON(w, http.StatusAccepted, s.planResponse(r.Context(), p))
}

// validPlanAnswers refuses an answer map a plan could not keep.
func validPlanAnswers(w http.ResponseWriter, answers map[string]string) bool {
	for k, v := range answers {
		if len(k) > 64 || len(v) > issueplan.MaxAnswerBytes {
			writeErrorWithField(w, http.StatusBadRequest, "bad_request", "an answer exceeds 4 KiB", "answers")
			return false
		}
	}
	return true
}

func (s *Server) handleApprovePlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	var req PlanApproveRequest
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}
	if !validPlanAnswers(w, req.Answers) {
		return
	}
	cont, okc := s.changeReview.(ReviewContinueClient)
	if s.changeReview == nil || !okc {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "dispatching a plan is not available")
		return
	}
	if s.issueRunID(id) != "" {
		writeError(w, http.StatusConflict, "run_live", "the issue has a live run")
		return
	}
	p, err := s.plans.ApprovePlan(id, req.Answers)
	if err != nil {
		writePlanError(w, id, err)
		return
	}
	moveToActive := req.MoveToActive == nil || *req.MoveToActive
	matches, hotspots := s.planHotspotMatches(r.Context(), p)
	out, err := cont.ContinueFromReview(r.Context(), id, ReviewContinueInput{
		Plan: issueplan.RenderHandoff(p, matches), PlanChecks: p.Checks, MoveToActive: moveToActive})
	if err != nil {
		if rerr := s.plans.RevertApproval(id, p.Revision); rerr != nil {
			slog.Warn("plans: could not give the plan back its draft status", "identifier", id, "error", rerr)
		}
		switch {
		case errors.Is(err, ErrReviewContinueRunLive):
			writeError(w, http.StatusConflict, "run_live", "the issue has a live run")
		case errors.Is(err, ErrReviewContinueInputRequired):
			writeError(w, http.StatusConflict, "input_required", "the agent is waiting for input")
		case errors.Is(err, ErrReviewContinueIssueClosed):
			writeError(w, http.StatusConflict, "issue_closed", "the issue is in a terminal state: approve with moveToActive to reopen it")
		case errors.Is(err, ErrReviewContinueNoActiveState):
			writeError(w, http.StatusConflict, "no_active_state", "no active state is configured to move the issue to")
		case errors.Is(err, ErrReviewContinueIssueNotFound):
			writeError(w, http.StatusNotFound, "issue_not_found", "issue not found")
		default:
			writeClientError(w, "plan_approve_failed", issueError(id, err))
		}
		return
	}
	slog.Info("plans: plan approved and queued for the next run", "identifier", id,
		"revision", p.Revision, "answers", len(p.Answers), "moved_to", out.MovedTo)
	writeJSON(w, http.StatusOK, PlanApproveResponse{Plan: newPlanResponse(p, matches, hotspots),
		QueuedAt: out.QueuedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"), MovedTo: out.MovedTo, Resumed: out.Resumed})
}

func (s *Server) handleSplitPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	var req PlanSplitRequest
	if r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}
	if !validPlanAnswers(w, req.Answers) {
		return
	}
	if s.issueRunID(id) != "" {
		writeError(w, http.StatusConflict, "run_live", "the issue has a live run")
		return
	}
	dispatch := req.Dispatch == nil || *req.Dispatch
	p, err := s.plans.SplitPlan(r.Context(), id, req.Answers, dispatch)
	if err != nil {
		if errors.Is(err, issueplan.ErrSplitIncomplete) {
			// The sub-issues made so far are on the plan; the caller shows
			// them with the error and can split again to continue.
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error": map[string]string{"code": "split_incomplete", "message": err.Error()}, "plan": s.planResponse(r.Context(), p)})
			return
		}
		writePlanError(w, id, err)
		return
	}
	slog.Info("plans: plan split into sub-issues", "identifier", id, "sub_issues", len(p.Children), "dispatch", dispatch)
	// Poll now, so the new sub-issues reach the board without waiting for
	// the next tick.
	select {
	case s.refreshChan <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": s.planResponse(r.Context(), p)})
}

func (s *Server) handleDiscardPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := s.planIdentifier(w, r)
	if !ok {
		return
	}
	if err := s.plans.DiscardPlan(id); err != nil {
		writeClientError(w, "plan_discard_failed", issueError(id, err))
		return
	}
	slog.Info("plans: plan discarded", "identifier", id)
	w.WriteHeader(http.StatusNoContent)
}

// writePlanError maps a PlanService error to a response. An attachments
// error keeps its field.
func writePlanError(w http.ResponseWriter, id string, err error) {
	if writeAttachmentError(w, err) {
		return
	}
	status, code, msg := planErrorInfo(id, err)
	if status == 0 {
		writeClientError(w, "plan_failed", issueError(id, err))
		return
	}
	writeError(w, status, code, msg)
}

// planErrorInfo is the status, code and message a plan error is written
// with; status 0 for an error writeClientError words (its message is then
// err's, redacted).
func planErrorInfo(id string, err error) (int, string, string) {
	switch {
	case errors.Is(err, issueplan.ErrNoPlan):
		return http.StatusNotFound, "no_plan", "the issue has no plan"
	case errors.Is(err, issueplan.ErrDrafting):
		return http.StatusConflict, "plan_drafting", "a plan is already being drafted"
	case errors.Is(err, issueplan.ErrNotDraft):
		return http.StatusConflict, "plan_not_draft", "only a finished draft can be approved"
	case errors.Is(err, issueplan.ErrRevisionChanged):
		return http.StatusConflict, "plan_changed", "the plan changed meanwhile: reload it"
	case errors.Is(err, issueplan.ErrRunLive):
		return http.StatusConflict, "run_live", "the issue has a live run"
	case errors.Is(err, issueplan.ErrNoPlanner):
		return http.StatusBadRequest, "no_planner", "no planner is configured: set agent.planner_profile, agent.reviewer_profile or agent.command"
	case errors.Is(err, issueplan.ErrIssueNotFound):
		return http.StatusNotFound, "issue_not_found", "issue not found"
	case errors.Is(err, issueplan.ErrSplitting):
		return http.StatusConflict, "plan_splitting", "the plan is already being split"
	case errors.Is(err, issueplan.ErrAlreadySplit):
		return http.StatusConflict, "plan_split", "the plan was split into sub-issues: discard it to plan again"
	case errors.Is(err, issueplan.ErrNothingToSplit):
		return http.StatusBadRequest, "plan_too_small", "a plan needs at least two steps to split"
	case errors.Is(err, issueplan.ErrNoSplitState):
		return http.StatusConflict, "no_state", "no tracker state to create the sub-issues in (tracker.active_states, or tracker.backlog_states without dispatch)"
	case errors.Is(err, issueplan.ErrParentActive):
		return http.StatusConflict, "parent_active", "the issue is in an active state and tracker.backlog_states is empty: move it out of the active states first"
	case errors.Is(err, ErrDraining):
		return http.StatusConflict, "draining", "the daemon is shutting down"
	case errors.Is(err, ErrHalted):
		return http.StatusConflict, "halted", haltedMessage
	case errors.Is(err, ErrBackendLimited):
		return http.StatusServiceUnavailable, "backend_limited", err.Error()
	case errors.Is(err, issueplan.ErrTooManyRounds):
		return http.StatusConflict, "plan_rounds", "the planning conversation is at its limit: approve the plan or start over"
	case errors.Is(err, issueplan.ErrNothingToRetry):
		return http.StatusConflict, "plan_not_failed", "only a planning round that failed can be tried again"
	}
	if status, code, msg, _, ok := attachmentErrorInfo(err); ok {
		return status, code, msg
	}
	return 0, "plan_failed", logging.RedactString(issueError(id, err).Error())
}
