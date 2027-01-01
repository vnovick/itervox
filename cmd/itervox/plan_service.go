package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/planreply"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// planService backs the /api/v1/issues/{identifier}/plan routes
// (internal/issueplan). Drafting runs the planner agent in a throwaway
// checkout on its own goroutine, never the event loop; the plan file is
// the only state it writes.
type planService struct {
	ctx     context.Context
	orch    *orchestrator.Orchestrator
	cfg     *config.Config
	tracker tracker.Tracker
	runner  agent.Runner
	store   *issueplan.Store
	// attach holds the files attached to tasks and plan rounds; nil
	// refuses attachments.
	attach      *attachments.Store
	agentLogDir string
	logger      *slog.Logger

	mu sync.Mutex
	// jobs holds the cancel of each draft running in this process.
	jobs map[string]context.CancelFunc
	// splitting marks the plans being split now.
	splitting map[string]bool
	// splitsMu is read-held by each split in progress; the plan-required
	// hook takes it to wait for them, so it never drafts a plan for a
	// sub-issue a split is still recording (#388).
	splitsMu sync.RWMutex
	// holdMu serialises refreshSplitHold (the split hold's decision and
	// its send) and guards holdWriteFailed: the parents whose owed hold
	// write a failed plan-store write could not record (#388).
	holdMu          sync.Mutex
	holdWriteFailed map[string]bool
	// holdDecided, when set (tests), sees each split-hold decision under
	// holdMu, before it is sent.
	holdDecided func(identifier string, held bool)
	// closed is set by Close: the plan gate's hook starts nothing after.
	closed bool
	// stopReplies ends the reply watcher (plan_questions.go); nil when it
	// is not running. repliesWg joins it: it runs until Close, so it is
	// not in wg, which joins the drafts.
	stopReplies context.CancelFunc
	repliesWg   sync.WaitGroup
	// workerQuestion, when set (tests), replaces the snapshot's answer to
	// "does the issue wait on a worker's question?" (plan_questions.go).
	workerQuestion func(identifier string) bool
	// research, actionTokens and actionBaseURL are the planner's read-only
	// research (#412, plan_research.go), set once wired; guarded by mu.
	research      server.WorkResearcher
	actionTokens  actionGrantIssuer
	actionBaseURL string
	// draft is the drafting call; tests replace it.
	draft func(ctx context.Context, in issueplan.DraftInput) (issueplan.Content, issueplan.Tokens, error)
	// checkout makes the planner's directory; tests replace it.
	checkout func(ctx context.Context, projectDir string) (issueplan.Checkout, func(), error)
	// wg joins the drafting goroutines (tests).
	wg sync.WaitGroup
}

// planner is the resolved planner: a profile, or agent.command.
type planner struct {
	name    string // "" for agent.command
	profile config.AgentProfile
}

func (p planner) draftedBy() string {
	if p.name == "" {
		return "agent.command"
	}
	return "profile:" + p.name
}

// newPlanService wires the plan service; plans live under
// <WORKFLOW.md dir>/.itervox/plans/.
func newPlanService(ctx context.Context, orch *orchestrator.Orchestrator, cfg *config.Config, tr tracker.Tracker,
	runner agent.Runner, workflowPath, agentLogDir string) *planService {
	// A daemon stopped mid-draft (killed, or past its grace period) leaves
	// its throwaway checkout registered with the repository.
	if n := issueplan.SweepStaleCheckouts(ctx, filepath.Dir(workflowPath)); n > 0 {
		slog.Info("planner: removed checkouts a stopped daemon left behind", "count", n)
	}
	return &planService{
		ctx: ctx, orch: orch, cfg: cfg, tracker: tr, runner: runner,
		store:       planStoreFor(workflowPath),
		agentLogDir: agentLogDir,
		logger:      slog.Default().With("component", "planner"),
		jobs:        map[string]context.CancelFunc{},
		draft:       issueplan.Draft,
		checkout:    issueplan.TempCheckout,
	}
}

var _ server.PlanService = (*planService)(nil)

// Plan implements server.PlanService. A plan left "drafting" with no draft
// running in this process (the daemon stopped or reloaded meanwhile) is
// reported, and saved, as failed.
func (s *planService) Plan(identifier string) (issueplan.Plan, bool, error) {
	p, ok, err := s.store.Load(identifier)
	if err != nil || !ok || p.Status != issueplan.StatusDrafting || s.running(identifier) {
		return p, ok, err
	}
	p, err = s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists {
			return issueplan.ErrNoPlan
		}
		if cur.Status == issueplan.StatusDrafting && !s.running(identifier) {
			cur.Status = issueplan.StatusFailed
			cur.Error = "drafting was interrupted (the daemon stopped or reloaded): draft it again"
			cur.UpdatedAt = time.Now().UTC()
		}
		return nil
	})
	if errors.Is(err, issueplan.ErrNoPlan) {
		return issueplan.Plan{}, false, nil
	}
	return p, err == nil, err
}

func (s *planService) running(identifier string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.jobs[identifier]
	return ok
}

// resolvePlanner: agent.planner_profile, else the reviewer profile, else
// agent.command. A named profile that is missing or disabled is an error,
// not a silent fallback.
func (s *planService) resolvePlanner() (planner, error) {
	name := strings.TrimSpace(s.cfg.Agent.PlannerProfile) // load-time only
	if name == "" && s.orch != nil {
		name, _ = s.orch.ReviewerCfg()
		name = strings.TrimSpace(name)
	}
	if name != "" {
		if s.orch != nil {
			if p, ok := s.orch.AgentProfileCfg(name); ok && config.ProfileEnabled(p) && p.Command != "" {
				return planner{name: name, profile: p}, nil
			}
		}
		if p, ok := s.cfg.Agent.Profiles[name]; ok && config.ProfileEnabled(p) && p.Command != "" {
			return planner{name: name, profile: p}, nil
		}
		return planner{}, fmt.Errorf("%w: profile %q is not configured or is disabled", issueplan.ErrNoPlanner, name)
	}
	if strings.TrimSpace(s.cfg.Agent.Command) == "" {
		return planner{}, issueplan.ErrNoPlanner
	}
	return planner{profile: config.AgentProfile{Command: s.cfg.Agent.Command, Backend: s.cfg.Agent.Backend}}, nil
}

// issueHasLiveRun reports whether the snapshot shows a run of identifier.
func (s *planService) issueHasLiveRun(identifier string) bool {
	if s.orch == nil {
		return false
	}
	for _, e := range s.orch.Snapshot().Running {
		if e != nil && e.Issue.Identifier == identifier {
			return true
		}
	}
	return false
}

// admitDraft checks what every planner turn needs: a valid identifier, an
// open daemon, no live run, a planner whose backend is not limited, and
// the issue, which it returns with the planner.
func (s *planService) admitDraft(ctx context.Context, identifier string) (planner, *domain.Issue, error) {
	if !issueplan.ValidIdentifier(identifier) {
		return planner{}, nil, issueplan.ErrInvalidIdentifier
	}
	if s.orch != nil && s.orch.AdmissionClosed() {
		return planner{}, nil, server.ErrDraining
	}
	if s.orch != nil && s.orch.Halted() { // #375: a draft runs the planner's agent
		return planner{}, nil, server.ErrHalted
	}
	if s.issueHasLiveRun(identifier) {
		return planner{}, nil, issueplan.ErrRunLive
	}
	pl, err := s.resolvePlanner()
	if err != nil {
		return planner{}, nil, err
	}
	if pl.name != "" && s.orch != nil {
		if backend, until, limited := s.orch.BackendLimitedForProfile(pl.name, time.Now()); limited {
			return planner{}, nil, fmt.Errorf("%w: %s is limited until %s", server.ErrBackendLimited, backend, until.UTC().Format(time.RFC3339))
		}
	}
	issue, err := s.tracker.FetchIssueByIdentifier(ctx, identifier)
	if errors.Is(err, tracker.ErrNotFound) || (err == nil && issue == nil) {
		return planner{}, nil, issueplan.ErrIssueNotFound
	}
	if err != nil {
		return planner{}, nil, fmt.Errorf("fetch issue: %w", err)
	}
	return pl, issue, nil
}

// planRequest is what the planner is asked for revision p: the issue, a
// task's instructions and files, the operator's guidance with its files,
// and, when p continues a conversation, the plan so far and its rounds.
func (s *planService) planRequest(issue *domain.Issue, p issueplan.Plan) issueplan.Request {
	req := issueplan.Request{Identifier: p.Identifier, Title: issue.Title, Labels: issue.Labels,
		Note: p.Note, Attachments: p.Attachments}
	if issue.Description != nil {
		req.Description = *issue.Description
	}
	for _, c := range issue.Comments {
		if strings.Contains(c.Body, planreply.Marker) {
			continue // the plan's own questions (#409)
		}
		req.Comments = append(req.Comments, c.Body)
	}
	if s.orch != nil {
		if spec, ok := s.orch.TaskSpec(p.Identifier); ok {
			req.TaskInstructions = spec.Instructions
			req.TaskAttachments = attachmentRefs(s.orch.TaskAttachments(p.Identifier))
		}
	}
	if len(p.Rounds) > 0 {
		prev := p.Content()
		req.Previous, req.Rounds = &prev, p.Rounds
	}
	limit := s.cfg.Agent.PlanMaxQuestions // load-time
	req.QuestionLimit = &limit
	return req
}

// attachmentRefs are the plan's references to claimed files.
func attachmentRefs(list []attachments.Attachment) []issueplan.AttachmentRef {
	if len(list) == 0 {
		return nil
	}
	out := make([]issueplan.AttachmentRef, len(list))
	for i, a := range list {
		out[i] = issueplan.AttachmentRef{ID: a.ID, Name: a.Name, File: a.File, Type: a.Type, Size: a.Size}
	}
	return out
}

// claimAttachments claims a request's uploads into the issue; none needs
// no store.
func (s *planService) claimAttachments(identifier string, ids []string) ([]issueplan.AttachmentRef, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if s.attach == nil {
		return nil, errors.New("attachments are not available")
	}
	if err := s.attach.CheckStaged(identifier, ids); err != nil {
		return nil, err
	}
	list, err := s.attach.Claim(identifier, ids)
	if err != nil {
		return nil, err
	}
	return attachmentRefs(list), nil
}

// beginJob registers identifier's draft, or reports one running.
func (s *planService) beginJob(identifier string) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.jobs[identifier]; busy {
		return nil, nil, issueplan.ErrDrafting
	}
	jctx, cancel := context.WithCancel(s.ctx)
	s.jobs[identifier] = cancel
	return jctx, cancel, nil
}

// launch runs the draft of p on its own goroutine.
func (s *planService) launch(jctx context.Context, cancel context.CancelFunc, p issueplan.Plan, pl planner, issue *domain.Issue) {
	req := s.planRequest(issue, p)
	s.wg.Add(1)
	go func() {
		defer orchestrator.RecoverGoroutine("planner", p.Identifier, func() {
			s.fail(p.Identifier, p.Revision, "the planner stopped unexpectedly")
		})
		defer s.wg.Done()
		defer cancel()
		defer s.finish(p.Identifier)
		s.runDraft(jctx, p, pl, req, *issue)
	}()
}

// StartPlan implements server.PlanService: a fresh conversation, the
// operator's guidance and files its first message.
func (s *planService) StartPlan(ctx context.Context, identifier string, in server.PlanDraftRequest) (issueplan.Plan, error) {
	pl, issue, err := s.admitDraft(ctx, identifier)
	if err != nil {
		return issueplan.Plan{}, err
	}
	if cur, ok, err := s.store.Load(identifier); err != nil {
		return issueplan.Plan{}, err
	} else if ok && cur.Status == issueplan.StatusSplit {
		return issueplan.Plan{}, issueplan.ErrAlreadySplit
	}
	jctx, cancel, err := s.beginJob(identifier)
	if err != nil {
		return issueplan.Plan{}, err
	}
	abort := func(err error) (issueplan.Plan, error) {
		s.finish(identifier)
		cancel()
		return issueplan.Plan{}, err
	}
	refs, err := s.claimAttachments(identifier, in.Attachments)
	if err != nil {
		return abort(err)
	}
	now := time.Now().UTC()
	var asked issueplan.Plan // the plan redrafted, for closeQuestions
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if exists && cur.Status == issueplan.StatusSplit {
			return issueplan.ErrAlreadySplit
		}
		asked = *cur
		rev := cur.Revision + 1
		created := cur.CreatedAt
		if !exists || created.IsZero() {
			created = now
		}
		*cur = issueplan.Plan{Identifier: identifier, Status: issueplan.StatusDrafting, Revision: rev,
			CreatedAt: created, UpdatedAt: now, DraftedBy: pl.draftedBy(), Note: issueplan.CleanMessage(in.Note), Attachments: refs}
		return nil
	})
	if err != nil {
		return abort(err)
	}
	s.syncPlanApproval(p) // a redraft takes an approval back
	s.closeQuestions(asked, issue, "The plan was redrafted, so replies here are no longer read.")
	s.announcePlanClosed(asked, planRedrafted, "")
	s.launch(jctx, cancel, p, pl, issue)
	return p, nil
}

// ContinuePlan implements server.PlanService: the operator's answers,
// message and files become a round of the conversation, and the planner
// drafts the next revision with all of it. The plan keeps its content
// while the planner works (and if it fails). Retry drafts a failed round
// again with nothing new.
func (s *planService) ContinuePlan(ctx context.Context, identifier string, in server.PlanContinueRequest) (issueplan.Plan, error) {
	pl, issue, err := s.admitDraft(ctx, identifier)
	if err != nil {
		return issueplan.Plan{}, err
	}
	// Refuse a plan that cannot take a round before claiming any file.
	if cur, ok, err := s.store.Load(identifier); err != nil {
		return issueplan.Plan{}, err
	} else if err := canContinue(cur, ok, in.Retry, in.Revision); err != nil {
		return issueplan.Plan{}, err
	}
	jctx, cancel, err := s.beginJob(identifier)
	if err != nil {
		return issueplan.Plan{}, err
	}
	abort := func(err error) (issueplan.Plan, error) {
		s.finish(identifier)
		cancel()
		return issueplan.Plan{}, err
	}
	var refs []issueplan.AttachmentRef
	if !in.Retry {
		if refs, err = s.claimAttachments(identifier, in.Attachments); err != nil {
			return abort(err)
		}
	}
	now := time.Now().UTC()
	var asked issueplan.Plan // the revision answered, for closeQuestions
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if err := canContinue(*cur, exists, in.Retry, in.Revision); err != nil {
			return err
		}
		asked = *cur
		if !in.Retry {
			cur.Rounds = append(cur.Rounds, issueplan.Round{Revision: cur.Revision, Reply: cur.Reply, Summary: cur.Summary,
				Questions: cur.Questions, Answers: issueplan.NormalizeAnswers(*cur, in.Answers),
				Message: issueplan.CleanMessage(in.Message), Attachments: refs, At: now, Via: in.Via})
		}
		cur.Revision++
		cur.Status, cur.Error, cur.Answers, cur.UpdatedAt = issueplan.StatusDrafting, "", nil, now
		cur.QuestionsPost = nil // asked of the revision before
		cur.DraftedBy = pl.draftedBy()
		return nil
	})
	if err != nil {
		return abort(err)
	}
	if in.Via != issueplan.ViaTracker { // a tracker reply is acknowledged where it was written
		s.closeQuestions(asked, issue, answeredNote(in.Via))
	}
	if !in.Retry {
		s.announcePlanClosed(asked, planAnswered, cmp.Or(in.Via, "dashboard"))
	}
	s.launch(jctx, cancel, p, pl, issue)
	return p, nil
}

// canContinue reports whether p can take the conversation's next round: a
// draft below MaxRounds, or, to retry, a plan whose last round failed.
func canContinue(p issueplan.Plan, exists, retry bool, revision int) error {
	switch {
	case !exists:
		return issueplan.ErrNoPlan
	case revision != 0 && revision != p.Revision:
		return issueplan.ErrRevisionChanged // answers to questions it no longer asks (#409)
	case p.Status == issueplan.StatusSplit:
		return issueplan.ErrAlreadySplit
	case retry:
		if p.Status != issueplan.StatusFailed || len(p.Rounds) == 0 {
			return issueplan.ErrNothingToRetry
		}
	case p.Status != issueplan.StatusDraft:
		return issueplan.ErrNotDraft
	case len(p.Rounds) >= issueplan.MaxRounds:
		return issueplan.ErrTooManyRounds
	}
	return nil
}

func (s *planService) finish(identifier string) {
	s.mu.Lock()
	delete(s.jobs, identifier)
	s.mu.Unlock()
}

// runDraft drafts revision p.Revision and saves the result, unless the
// plan was discarded or redrafted meanwhile.
func (s *planService) runDraft(ctx context.Context, p issueplan.Plan, pl planner, req issueplan.Request, issue domain.Issue) {
	projectDir := filepath.Dir(s.cfg.WorkflowPath)
	co, cleanup, err := s.checkout(ctx, projectDir)
	if err != nil {
		s.fail(p.Identifier, p.Revision, err.Error())
		return
	}
	defer cleanup()
	req.Grounded = co.Grounded
	// The files attached to the task and the conversation, where the
	// prompt says they are.
	if s.attach != nil {
		if files, ferr := s.attach.Files(p.Identifier); ferr != nil {
			s.logger.Warn("planner: attachments unreadable", "issue_identifier", p.Identifier, "error", ferr)
		} else if got, derr := s.attach.Deliver(co.Dir, files); derr != nil {
			s.logger.Warn("planner: attachments not delivered", "issue_identifier", p.Identifier, "delivered", len(got), "error", derr)
		}
	}
	req.RulesBlock = analyzerRulesBlock(s.cfg, cmp.Or(pl.name, "planner"), pl.profile, s.logger)
	// Earlier work and the research grant (#412): what was decided before,
	// so the planner does not ask it again.
	req.EarlierWork = s.earlierWork(ctx, p.Identifier, issue, cmp.Or(pl.name, "planner"))
	bridge := s.researchBridge(p.Identifier, cmp.Or(pl.name, "planner"))
	defer bridge.close()
	req.ResearchCommands = bridge.ok
	// What a worker run of the issue would know about the project: the
	// approved brief and goal chain, the memory selection and the playbook.
	if s.orch != nil {
		pc := s.orch.PlannerContextFor(ctx, issue, cmp.Or(pl.name, "planner"), req.RulesBlock)
		req.ProjectBlock, req.MemoryBlock, req.PlaybookBlock = pc.Project, pc.Memory, pc.Playbook
		if pc.Project != "" || pc.Memory != "" || pc.Playbook != "" {
			s.logger.Info("planner: project context", "issue_identifier", p.Identifier,
				"brief", pc.Project != "", "memory_ids", pc.MemoryIDs, "playbook", pc.Playbook != "")
		}
	}
	logDir := ""
	if s.agentLogDir != "" {
		logDir = filepath.Join(s.agentLogDir, "planner")
	}
	egressIn := agent.EgressInputsFor(config.ResolveEgress(pl.profile, s.cfg.Agent.EgressSettings(), pl.profile.Backend,
		pl.profile.Command, config.EnvModelServerURLs()), "planner")
	if bridge.ok {
		orchestrator.AllowDaemonAPI(egressIn, bridge.baseURL)
	}
	content, tokens, err := s.draft(ctx, issueplan.DraftInput{
		Runner: s.runner, Profile: pl.profile, Request: req, Dir: co.Dir, LogDir: logDir,
		Logger:        s.logger.With("issue_identifier", p.Identifier),
		ReadTimeoutMs: s.cfg.Agent.ReadTimeoutMs, TurnTimeoutMs: s.cfg.Agent.TurnTimeoutMs,
		DefaultIsolation: s.cfg.Agent.Isolation, ProjectDir: projectDir,
		Egress: egressIn, Env: bridge.env, PathPrepend: bridge.pathPrepend,
	})
	if err != nil {
		if ctx.Err() != nil {
			s.fail(p.Identifier, p.Revision, "drafting was cancelled")
		} else {
			s.fail(p.Identifier, p.Revision, err.Error())
		}
		return
	}
	saved, err := s.store.Update(p.Identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists || cur.Revision != p.Revision || cur.Status != issueplan.StatusDrafting {
			return issueplan.ErrRevisionChanged
		}
		cur.Apply(content)
		cur.Status = issueplan.StatusDraft
		cur.BaseCommit, cur.Grounded = co.BaseCommit, co.Grounded
		cur.Tokens = &tokens
		cur.Error = ""
		cur.UpdatedAt = time.Now().UTC()
		return nil
	})
	switch {
	case errors.Is(err, issueplan.ErrRevisionChanged):
		s.logger.Info("planner: plan changed while drafting; result dropped", "issue_identifier", p.Identifier)
	case err != nil:
		s.logger.Warn("planner: cannot save the plan", "issue_identifier", p.Identifier, "error", err)
	default:
		s.logger.Info("planner: plan drafted", "issue_identifier", p.Identifier, "revision", p.Revision,
			"steps", len(content.Steps), "input_tokens", tokens.Input, "output_tokens", tokens.Output)
		s.orch.NoteRelatedWorkChanged() // related work reads the plan's steps and files
		s.announcePlanQuestions(saved, issue)
	}
}

// fail records why drafting revision failed, if it is still the draft.
func (s *planService) fail(identifier string, revision int, reason string) {
	reason = issueplan.Cut(logging.RedactString(reason), 500)
	_, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists || cur.Revision != revision || cur.Status != issueplan.StatusDrafting {
			return issueplan.ErrRevisionChanged
		}
		cur.Status, cur.Error, cur.UpdatedAt = issueplan.StatusFailed, reason, time.Now().UTC()
		return nil
	})
	if err == nil {
		s.logger.Warn("planner: drafting failed", "issue_identifier", identifier, "error", reason)
	}
}

// ApprovePlan implements server.PlanService.
func (s *planService) ApprovePlan(identifier string, answers map[string]string) (issueplan.Plan, error) {
	var asked issueplan.Plan
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists {
			return issueplan.ErrNoPlan
		}
		if cur.Status != issueplan.StatusDraft {
			return issueplan.ErrNotDraft
		}
		asked = *cur
		now := time.Now().UTC()
		cur.Status, cur.ApprovedAt, cur.UpdatedAt = issueplan.StatusApproved, &now, now
		cur.Answers = issueplan.NormalizeAnswers(*cur, answers)
		cur.QuestionsPost = nil // its replies are no longer read (#409)
		return nil
	})
	if err == nil {
		s.syncPlanApproval(p)
		s.closeQuestions(asked, nil, "The plan was approved, so replies here are no longer read.")
		s.announcePlanClosed(asked, planApproved, "")
	}
	return p, err
}

// RevertApproval implements server.PlanService.
func (s *planService) RevertApproval(identifier string, revision int) error {
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists || cur.Revision != revision || cur.Status != issueplan.StatusApproved {
			return issueplan.ErrRevisionChanged
		}
		cur.Status, cur.ApprovedAt, cur.UpdatedAt = issueplan.StatusDraft, nil, time.Now().UTC()
		return nil
	})
	if errors.Is(err, issueplan.ErrRevisionChanged) {
		return nil
	}
	if err == nil {
		s.syncPlanApproval(p)
	}
	return err
}

// planCloseWait bounds how long Close waits for drafts to clean up.
const planCloseWait = 10 * time.Second

// Close cancels every draft in progress and waits, at most planCloseWait,
// for their goroutines to remove their checkouts and record the
// cancellation. Called when the daemon's generation ends.
func (s *planService) Close() {
	s.mu.Lock()
	s.closed = true
	for _, cancel := range s.jobs {
		cancel()
	}
	if s.stopReplies != nil {
		s.stopReplies()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer orchestrator.RecoverGoroutine("planner-close", "", nil)
		s.wg.Wait()
		s.repliesWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(planCloseWait):
		s.logger.Warn("planner: a draft did not stop in time; its checkout is removed at the next start")
	}
}

// DiscardPlan implements server.PlanService.
func (s *planService) DiscardPlan(identifier string) error {
	if !issueplan.ValidIdentifier(identifier) {
		return issueplan.ErrInvalidIdentifier
	}
	s.mu.Lock()
	if cancel, ok := s.jobs[identifier]; ok {
		cancel()
	}
	s.mu.Unlock()
	asked, _, _ := s.store.Load(identifier)
	if err := s.store.Delete(identifier); err != nil {
		return err
	}
	s.closeQuestions(asked, nil, "The plan was discarded, so replies here are no longer read.")
	s.announcePlanClosed(asked, planDiscarded, "")
	s.setHoldWriteFailed(identifier, false) // the operator dropped the plan and its split
	s.syncPlanApproval(issueplan.Plan{Identifier: identifier})
	s.orch.NoteRelatedWorkChanged()
	return nil
}

// planSplitter is the tracker surface a split needs.
type planSplitter interface {
	FetchIssueByIdentifier(ctx context.Context, identifier string) (*domain.Issue, error)
	CreateIssue(ctx context.Context, sourceIssueID string, in tracker.NewIssue) (*domain.Issue, error)
	UpdateIssueState(ctx context.Context, issueID, stateName string) error
	CreateComment(ctx context.Context, issueID, body string) (*domain.Comment, error)
}

// SplitPlan implements server.PlanService: one sub-issue per step, created
// in step order. A step's sub-issue is created from the sub-issue of the
// last step it depends on, with that one as its tracker blocker, so the
// dispatch gate holds it until that step lands; an independent step is
// created from the parent and can run at once. dispatch creates them in
// the first active state, else the first backlog state. The parent is not
// run as a whole as well: agent.plan_split.parent_after_split hold (the
// default, #388) keeps it where it is with each sub-issue as its blocker,
// so the dispatch gate holds it until they are done; run moves a parent in
// an active state to the first backlog state, as before #388. What each
// sub-issue takes from the parent (the labels the dispatch filter needs,
// the assignee, the parent link) is splitInheritance. A split that stops
// part way keeps the sub-issues it made (Plan.Children, Error); splitting
// again continues from there.
func (s *planService) SplitPlan(ctx context.Context, identifier string, answers map[string]string, dispatch bool) (issueplan.Plan, error) {
	if !issueplan.ValidIdentifier(identifier) {
		return issueplan.Plan{}, issueplan.ErrInvalidIdentifier
	}
	if s.issueHasLiveRun(identifier) {
		return issueplan.Plan{}, issueplan.ErrRunLive
	}
	s.mu.Lock()
	if s.splitting == nil {
		s.splitting = map[string]bool{}
	}
	if s.splitting[identifier] {
		s.mu.Unlock()
		return issueplan.Plan{}, issueplan.ErrSplitting
	}
	s.splitting[identifier] = true
	s.mu.Unlock()
	s.splitsMu.RLock()
	defer s.splitsMu.RUnlock()
	defer func() {
		s.mu.Lock()
		delete(s.splitting, identifier)
		s.mu.Unlock()
		s.refreshSplitHold(identifier)
	}()

	tr, ok := s.tracker.(planSplitter)
	if !ok || tr == nil {
		return issueplan.Plan{}, errors.New("the tracker cannot create issues")
	}
	active, _, _ := s.trackerStates()
	backlog := s.cfg.Tracker.BacklogStates // load-time only
	state := ""
	switch {
	case dispatch && len(active) > 0:
		state = active[0]
	case !dispatch && len(backlog) > 0:
		state = backlog[0]
	}
	if state == "" {
		return issueplan.Plan{}, issueplan.ErrNoSplitState
	}
	parent, err := tr.FetchIssueByIdentifier(ctx, identifier)
	if errors.Is(err, tracker.ErrNotFound) || (err == nil && parent == nil) {
		return issueplan.Plan{}, issueplan.ErrIssueNotFound
	}
	if err != nil {
		return issueplan.Plan{}, fmt.Errorf("fetch issue: %w", err)
	}
	hold := s.cfg.Agent.PlanSplit.HoldParent()
	parentActive := slices.ContainsFunc(active, func(a string) bool { return strings.EqualFold(a, parent.State) })
	moveParent := parentActive && !hold
	if moveParent && len(backlog) == 0 {
		return issueplan.Plan{}, issueplan.ErrParentActive
	}
	inherit := s.splitInheritance(parent)
	// #388: under hold, the parent is held before any write (splitting is
	// set, so refreshSplitHold decides held). A hold the loop cannot
	// record (it has not started, or has stopped) refuses the split.
	if hold && !s.refreshSplitHold(identifier) {
		return issueplan.Plan{}, errSplitHoldUnavailable
	}
	// Mark the plan split before any tracker write: approve and redraft
	// refuse it from here, and a retry resumes it. The parent is already
	// held under parent_after_split: hold (above); the deferred
	// refreshSplitHold releases it when the split ends owing no hold write.
	var asked issueplan.Plan
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists {
			return issueplan.ErrNoPlan
		}
		switch {
		case cur.Status == issueplan.StatusDraft:
			if len(cur.Steps) < 2 {
				return issueplan.ErrNothingToSplit
			}
			asked = *cur
			now := time.Now().UTC()
			cur.Status, cur.ApprovedAt, cur.UpdatedAt = issueplan.StatusSplit, &now, now
			cur.Answers = issueplan.NormalizeAnswers(*cur, answers)
			cur.QuestionsPost = nil // its replies are no longer read (#409)
		case cur.Status == issueplan.StatusSplit && (len(cur.Children) < len(cur.Steps) || cur.Error != "" || issueplan.ChildrenPending(*cur)):
			// Resume a split that stopped part way; the answers stay.
		default:
			return issueplan.ErrNotDraft
		}
		return nil
	})
	if err != nil {
		return issueplan.Plan{}, err
	}
	s.syncPlanApproval(p)
	s.closeQuestions(asked, parent, "The plan was split into sub-issues, so replies here are no longer read.")
	s.announcePlanClosed(asked, planSplit, "")

	children := map[string]issueplan.Child{}
	for _, c := range p.Children {
		children[c.StepID] = c
	}
	subs := issueplan.SplitPlan(p, parent.Title)
	for i, sub := range subs {
		source, blocked := parent.ID, false
		if sub.BlockerStepID != "" {
			b, ok := children[sub.BlockerStepID]
			if !ok || b.IssueID == "" {
				return s.splitStopped(identifier, len(children), len(subs), errors.New("a step's blocker has no sub-issue"))
			}
			source, blocked = b.IssueID, true
		}
		in := inherit
		in.Labels, in.Assignees = slices.Clone(inherit.Labels), slices.Clone(inherit.Assignees)
		in.Title, in.Body, in.State, in.BlockedBySource = sub.Title, sub.Body, state, blocked
		if have, done := children[sub.StepID]; done {
			// Made by an earlier attempt: redo the writes it still owes
			// (its blocker, the parent link, the parent's hold, #388).
			if len(have.Pending) == 0 {
				continue
			}
			var lerr error
			if p, lerr = s.finishChild(ctx, identifier, have, source, in); lerr != nil {
				return s.splitStopped(identifier, len(children), len(subs), lerr)
			}
			children[sub.StepID] = childByStep(p, sub.StepID)
			continue
		}
		created, cerr := tr.CreateIssue(ctx, source, in)
		made := created != nil && created.Identifier != "" && created.ID != ""
		if cerr == nil && !made {
			cerr = errors.New("the tracker did not return the new issue")
		}
		if cerr != nil && !made {
			return s.splitStopped(identifier, len(children), len(subs), cerr)
		}
		// From here the sub-issue exists. A follow-up write that failed
		// is kept as Pending, so splitting again redoes it rather than
		// creating the sub-issue twice; until then Error stays.
		child := issueplan.Child{StepID: sub.StepID, IssueID: created.ID, Identifier: created.Identifier}
		if created.URL != nil {
			child.URL = *created.URL
		}
		if cerr != nil {
			child.Pending = failedFollowUps(cerr, in)
		}
		children[sub.StepID] = child
		if p, err = s.store.Update(identifier, func(cur *issueplan.Plan, _ bool) error {
			cur.Children = append(cur.Children, child)
			cur.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			if slices.Contains(child.Pending, issueplan.PendingBlocks) {
				s.setHoldWriteFailed(identifier, true) // the plan file cannot say the hold is owed
			}
			return issueplan.Plan{}, errors.Join(err, cerr)
		}
		s.syncPlanApproval(p)
		if cerr != nil {
			return s.splitStopped(identifier, len(children), len(subs), cerr)
		}
		s.logger.Info("planner: sub-issue created", "issue_identifier", identifier, "step", i+1, "sub_issue", child.Identifier, "blocked", blocked)
	}
	for _, c := range p.Children {
		if len(c.Pending) > 0 { // defensive: never report a split done with writes owed
			return s.splitStopped(identifier, len(children), len(subs), fmt.Errorf("%s still needs its %s write", c.Identifier, strings.Join(c.Pending, ", ")))
		}
	}

	if moveParent {
		if err := tr.UpdateIssueState(ctx, parent.ID, backlog[0]); err != nil {
			return s.splitStopped(identifier, len(children), len(subs), fmt.Errorf("move the parent to %q: %w", backlog[0], err))
		}
	}
	var ids []string
	for _, c := range p.Children {
		ids = append(ids, c.Identifier)
	}
	note := "Itervox split this issue's approved plan into " + strings.Join(ids, ", ") + "."
	if hold {
		note += " This issue waits until they are done."
	}
	if _, err := tr.CreateComment(ctx, parent.ID, note); err != nil {
		s.logger.Warn("planner: cannot comment the split on the parent", "issue_identifier", identifier, "error", err)
	}
	p, err = s.store.Update(identifier, func(cur *issueplan.Plan, _ bool) error {
		cur.Error, cur.UpdatedAt = "", time.Now().UTC()
		return nil
	})
	if err == nil {
		s.setHoldWriteFailed(identifier, false) // the split finished and recorded owing nothing
	}
	return p, err
}

// errSplitHoldUnavailable refuses a split under parent_after_split: hold
// when the orchestrator cannot record the parent's hold (#388).
var errSplitHoldUnavailable = errors.New("the parent's hold cannot be recorded now (the daemon is starting or stopping); split again in a moment")

// splitStopped records why a split stopped and returns ErrSplitIncomplete.
func (s *planService) splitStopped(identifier string, made, total int, cause error) (issueplan.Plan, error) {
	reason := issueplan.Cut(logging.RedactString(fmt.Sprintf("split stopped after %d of %d sub-issues: %v", made, total, cause)), 500)
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, _ bool) error {
		cur.Error, cur.UpdatedAt = reason, time.Now().UTC()
		return nil
	})
	if err != nil {
		// The store failed too: keep the tracker cause beside it.
		return issueplan.Plan{}, errors.Join(err, cause)
	}
	s.logger.Warn("planner: split stopped", "issue_identifier", identifier, "error", reason)
	return p, fmt.Errorf("%w: %s", issueplan.ErrSplitIncomplete, reason)
}

// trackerStates reads the active, terminal and completion states (cfgMu
// fields, through the orchestrator's getter).
func (s *planService) trackerStates() (active, terminal []string, completion string) {
	if s.orch != nil {
		return s.orch.TrackerStatesCfg()
	}
	return s.cfg.Tracker.ActiveStates, s.cfg.Tracker.TerminalStates, s.cfg.Tracker.CompletionState
}
