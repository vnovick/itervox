package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// planService backs the /api/v1/issues/{identifier}/plan routes
// (internal/issueplan). Drafting runs the planner agent in a throwaway
// checkout on its own goroutine, never the event loop; the plan file is
// the only state it writes.
type planService struct {
	ctx         context.Context
	orch        *orchestrator.Orchestrator
	cfg         *config.Config
	tracker     tracker.Tracker
	runner      agent.Runner
	store       *issueplan.Store
	agentLogDir string
	logger      *slog.Logger

	mu sync.Mutex
	// jobs holds the cancel of each draft running in this process.
	jobs map[string]context.CancelFunc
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
		store:       issueplan.NewStore(filepath.Join(filepath.Dir(workflowPath), ".itervox", issueplan.DirName)),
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

// StartPlan implements server.PlanService.
func (s *planService) StartPlan(ctx context.Context, identifier, note string) (issueplan.Plan, error) {
	if !issueplan.ValidIdentifier(identifier) {
		return issueplan.Plan{}, issueplan.ErrInvalidIdentifier
	}
	if s.orch != nil && s.orch.AdmissionClosed() {
		return issueplan.Plan{}, server.ErrDraining
	}
	if s.issueHasLiveRun(identifier) {
		return issueplan.Plan{}, issueplan.ErrRunLive
	}
	pl, err := s.resolvePlanner()
	if err != nil {
		return issueplan.Plan{}, err
	}
	if pl.name != "" && s.orch != nil {
		if backend, until, limited := s.orch.BackendLimitedForProfile(pl.name, time.Now()); limited {
			return issueplan.Plan{}, fmt.Errorf("%w: %s is limited until %s", server.ErrBackendLimited, backend, until.UTC().Format(time.RFC3339))
		}
	}
	issue, err := s.tracker.FetchIssueByIdentifier(ctx, identifier)
	if errors.Is(err, tracker.ErrNotFound) || (err == nil && issue == nil) {
		return issueplan.Plan{}, issueplan.ErrIssueNotFound
	}
	if err != nil {
		return issueplan.Plan{}, fmt.Errorf("fetch issue: %w", err)
	}
	req := issueplan.Request{Identifier: identifier, Title: issue.Title, Labels: issue.Labels, Note: note}
	if issue.Description != nil {
		req.Description = *issue.Description
	}
	for _, c := range issue.Comments {
		req.Comments = append(req.Comments, c.Body)
	}

	s.mu.Lock()
	if _, busy := s.jobs[identifier]; busy {
		s.mu.Unlock()
		return issueplan.Plan{}, issueplan.ErrDrafting
	}
	jctx, cancel := context.WithCancel(s.ctx)
	s.jobs[identifier] = cancel
	s.mu.Unlock()

	now := time.Now().UTC()
	p, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		rev := cur.Revision + 1
		created := cur.CreatedAt
		if !exists || created.IsZero() {
			created = now
		}
		*cur = issueplan.Plan{Identifier: identifier, Status: issueplan.StatusDrafting, Revision: rev,
			CreatedAt: created, UpdatedAt: now, DraftedBy: pl.draftedBy(), Note: issueplan.Cut(logging.RedactString(note), issueplan.MaxNoteBytes)}
		return nil
	})
	if err != nil {
		s.finish(identifier)
		cancel()
		return issueplan.Plan{}, err
	}
	s.wg.Add(1)
	go func() {
		defer orchestrator.RecoverGoroutine("planner", identifier, func() {
			s.fail(identifier, p.Revision, "the planner stopped unexpectedly")
		})
		defer s.wg.Done()
		defer cancel()
		defer s.finish(identifier)
		s.runDraft(jctx, p, pl, req)
	}()
	return p, nil
}

func (s *planService) finish(identifier string) {
	s.mu.Lock()
	delete(s.jobs, identifier)
	s.mu.Unlock()
}

// runDraft drafts revision p.Revision and saves the result, unless the
// plan was discarded or redrafted meanwhile.
func (s *planService) runDraft(ctx context.Context, p issueplan.Plan, pl planner, req issueplan.Request) {
	projectDir := filepath.Dir(s.cfg.WorkflowPath)
	co, cleanup, err := s.checkout(ctx, projectDir)
	if err != nil {
		s.fail(p.Identifier, p.Revision, err.Error())
		return
	}
	defer cleanup()
	req.Grounded = co.Grounded
	req.RulesBlock = analyzerRulesBlock(s.cfg, cmp.Or(pl.name, "planner"), pl.profile, s.logger)
	logDir := ""
	if s.agentLogDir != "" {
		logDir = filepath.Join(s.agentLogDir, "planner")
	}
	content, tokens, err := s.draft(ctx, issueplan.DraftInput{
		Runner: s.runner, Profile: pl.profile, Request: req, Dir: co.Dir, LogDir: logDir,
		Logger:        s.logger.With("issue_identifier", p.Identifier),
		ReadTimeoutMs: s.cfg.Agent.ReadTimeoutMs, TurnTimeoutMs: s.cfg.Agent.TurnTimeoutMs,
		DefaultIsolation: s.cfg.Agent.Isolation, ProjectDir: projectDir,
		Egress: agent.EgressInputsFor(config.ResolveEgress(pl.profile, s.cfg.Agent.EgressSettings(), pl.profile.Backend,
			pl.profile.Command, config.EnvModelServerURLs()), "planner"),
	})
	if err != nil {
		if ctx.Err() != nil {
			s.fail(p.Identifier, p.Revision, "drafting was cancelled")
		} else {
			s.fail(p.Identifier, p.Revision, err.Error())
		}
		return
	}
	_, err = s.store.Update(p.Identifier, func(cur *issueplan.Plan, exists bool) error {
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
	return s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists {
			return issueplan.ErrNoPlan
		}
		if cur.Status != issueplan.StatusDraft {
			return issueplan.ErrNotDraft
		}
		now := time.Now().UTC()
		cur.Status, cur.ApprovedAt, cur.UpdatedAt = issueplan.StatusApproved, &now, now
		cur.Answers = issueplan.NormalizeAnswers(*cur, answers)
		return nil
	})
}

// RevertApproval implements server.PlanService.
func (s *planService) RevertApproval(identifier string, revision int) error {
	_, err := s.store.Update(identifier, func(cur *issueplan.Plan, exists bool) error {
		if !exists || cur.Revision != revision || cur.Status != issueplan.StatusApproved {
			return issueplan.ErrRevisionChanged
		}
		cur.Status, cur.ApprovedAt, cur.UpdatedAt = issueplan.StatusDraft, nil, time.Now().UTC()
		return nil
	})
	if errors.Is(err, issueplan.ErrRevisionChanged) {
		return nil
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
	for _, cancel := range s.jobs {
		cancel()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer orchestrator.RecoverGoroutine("planner-close", "", nil)
		s.wg.Wait()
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
	return s.store.Delete(identifier)
}
