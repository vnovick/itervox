package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/tracker"
)

const knowledgeSecret = "lin_api_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func knowledgeOnCfg() config.KnowledgeConfig {
	return config.KnowledgeConfig{
		Enabled: true, TokenBudget: config.DefaultKnowledgeTokenBudget,
		RefreshIntervalHours: config.DefaultKnowledgeRefreshIntervalHours,
		DraftProfile:         config.KnowledgeDraftProfileTemplate,
		DraftTokenBudget:     config.DefaultKnowledgeDraftTokenBudget, DraftTimeoutMs: config.DefaultKnowledgeDraftTimeoutMs,
	}
}

func knowledgeProjectContext() domain.ProjectContext {
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	return domain.ProjectContext{
		Slug: "checkout", Name: "Checkout",
		Project: domain.KnowledgeDoc{ID: "p1", Kind: domain.KnowledgeSourceProject, Title: "Checkout",
			Body: "PROJECT-WHY cut cart abandonment. " + knowledgeSecret, URL: "https://linear.app/x/project/checkout", UpdatedAt: t0},
		Documents: []domain.KnowledgeDoc{{ID: "d1", Kind: domain.KnowledgeSourceDocument, Title: "PRD",
			Body: "PRD-MARK one-page checkout.", URL: "https://linear.app/x/document/prd", UpdatedAt: t0}},
		Initiatives: []domain.KnowledgeDoc{{ID: "i1", Kind: domain.KnowledgeSourceInitiative, Title: "INITIATIVE-MARK Grow revenue", Body: "Q4.", UpdatedAt: t0}},
	}
}

// knowledgeFixture is a daemon with the feature on over a memory tracker
// that has one project's context.
type knowledgeFixture struct {
	o     *Orchestrator
	cfg   *config.Config
	mt    *tracker.MemoryTracker
	state State
	store knowledge.Store
	issue domain.Issue
}

func newKnowledgeFixture(t *testing.T, runner agent.Runner) *knowledgeFixture {
	t.Helper()
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	cfg := automationBaseCfg()
	cfg.WorkflowPath = wf
	cfg.Knowledge = knowledgeOnCfg()
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "Build the one-page form", State: "In Progress", ProjectSlug: "checkout"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	mt.SetProjectContext(knowledgeProjectContext())
	o := New(cfg, mt, runner, &stubWorkspaceProvider{path: t.TempDir()})
	o.events = make(chan OrchestratorEvent, 64)
	state := NewState(cfg)
	observeKnowledgeProjects(&state, []domain.Issue{issue}, time.Now())
	return &knowledgeFixture{o: o, cfg: cfg, mt: mt, state: state, store: knowledge.Store{WorkflowPath: wf}, issue: issue}
}

// awaitKnowledge waits for the refresh goroutine's report and applies it on
// the (test-driven) event loop.
func (f *knowledgeFixture) awaitKnowledge(t *testing.T) KnowledgeReport {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-f.o.events:
			if ev.Type != EventKnowledgeRefreshed {
				continue
			}
			f.state = f.o.handleEvent(t.Context(), f.state, ev)
			require.NotNil(t, ev.Knowledge)
			return *ev.Knowledge
		case <-deadline:
			t.Fatal("no EventKnowledgeRefreshed within 10s")
		}
	}
}

// briefRunner is a fake drafting backend: it records the prompt, the
// permission mode and the directory, waits for release, then answers with
// per-source summaries. It never runs a CLI.
type briefRunner struct {
	started  chan string
	release  chan struct{}
	finished atomic.Bool
	mode     atomic.Value
	dirEmpty atomic.Bool
	answer   string
}

func (b *briefRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, prompt, dir, _, _, _ string, _, _ int, mode agent.PermissionMode) (agent.TurnResult, error) {
	entries, _ := os.ReadDir(dir)
	b.dirEmpty.Store(len(entries) == 0)
	b.mode.Store(mode)
	b.started <- prompt
	defer b.finished.Store(true)
	select {
	case <-b.release:
	case <-ctx.Done():
		return agent.TurnResult{Failed: true}, ctx.Err()
	}
	return agent.TurnResult{ResultText: b.answer, InputTokens: 100, OutputTokens: 50}, nil
}

// TestKnowledgeDraftOverBudgetFallsBackToTemplate (project brief): a
// drafting call that passes knowledge.draft_token_budget is cancelled and
// the proposal is the deterministic template (still waiting for approval).
func TestKnowledgeDraftOverBudgetFallsBackToTemplate(t *testing.T) {
	g := newGateRunner()
	g.tokens = 10_000
	f := newKnowledgeFixture(t, g)
	f.cfg.Knowledge.DraftProfile = "writer"
	f.cfg.Knowledge.DraftTokenBudget = 1000
	f.cfg.Agent.Profiles["writer"] = config.AgentProfile{Command: "codex"}
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	rep := f.awaitKnowledge(t)
	require.NoError(t, rep.Err)
	assert.Equal(t, int64(1), g.calls.Load(), "the backend was called once")
	assert.Equal(t, knowledge.OutcomeProposed, rep.Outcome)
	assert.Equal(t, knowledge.DraftedByTemplate, rep.DraftedBy, "over budget: the template drafted it")
	brief, _ := f.store.Brief("checkout")
	assert.Empty(t, brief, "the template is not auto-approved without the opt-in")
}

// TestKnowledgeRefreshDraftsOffLoopAndProposesForApproval (project brief):
// the event loop only decides — the tracker read and the drafting call run
// on a goroutine (sandbox mode, empty temp dir), the handler returns while
// the call is in flight, the result comes back as EventKnowledgeRefreshed,
// and the outcome is a proposal: nothing becomes the brief until approved.
// Shutdown joins an in-flight refresh through knowledgeWg.
func TestKnowledgeRefreshDraftsOffLoopAndProposesForApproval(t *testing.T) {
	br := &briefRunner{started: make(chan string, 4), release: make(chan struct{}),
		answer: `{"sections": [{"source": "project:p1", "summary": "DRAFTED-SUMMARY the project exists to cut abandonment."}]}`}
	f := newKnowledgeFixture(t, br)
	f.cfg.Knowledge.DraftProfile = "writer"
	f.cfg.Agent.Profiles["writer"] = config.AgentProfile{Command: "claude"}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.o.runCtx.Store(&runCtx)

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		f.o.maybeRefreshKnowledge(&f.state, time.Now())
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the event loop blocked on the refresh")
	}
	assert.True(t, f.state.Knowledge.InFlight)
	assert.Equal(t, "checkout", f.state.Knowledge.InFlightSlug)
	var prompt string
	select {
	case prompt = <-br.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the drafting call never started")
	}
	assert.False(t, br.finished.Load(), "the loop returned while drafting was in flight")
	assert.Equal(t, agent.PermissionSandbox, br.mode.Load(), "drafting runs sandboxed")
	assert.True(t, br.dirEmpty.Load(), "drafting runs in an empty directory")
	assert.Contains(t, prompt, "PRD-MARK")
	assert.Contains(t, prompt, "<project-context>", "sources go to the drafter as delimited data")
	assert.NotContains(t, prompt, knowledgeSecret, "redacted before drafting")

	// A second tick while in flight starts nothing.
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	pcCalls, _ := f.mt.KnowledgeCalls()
	assert.Equal(t, 1, pcCalls)

	close(br.release)
	rep := f.awaitKnowledge(t)
	require.NoError(t, rep.Err)
	assert.Equal(t, knowledge.OutcomeProposed, rep.Outcome)
	assert.Equal(t, "profile:writer", rep.DraftedBy)
	assert.False(t, f.state.Knowledge.InFlight)
	brief, err := f.store.Brief("checkout")
	require.NoError(t, err)
	assert.Empty(t, brief, "an agent draft never becomes the brief without approval")
	prop, err := f.store.Proposal("checkout")
	require.NoError(t, err)
	require.NotNil(t, prop)
	assert.Contains(t, prop.Brief, "DRAFTED-SUMMARY")

	// Shutdown: an in-flight refresh ends with Run's context and is joined.
	br2 := &briefRunner{started: make(chan string, 4), release: make(chan struct{}), answer: "{}"}
	f.o.runner = br2
	changed := knowledgeProjectContext()
	changed.Documents[0].UpdatedAt = changed.Documents[0].UpdatedAt.Add(time.Hour) // a new revision to draft
	f.mt.SetProjectContext(changed)
	requestKnowledgeRefresh(&f.state, "checkout")
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	<-br2.started
	cancel()
	joined := make(chan struct{})
	go func() { f.o.knowledgeWg.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Fatal("knowledgeWg did not join the refresh after cancel")
	}
}

// TestKnowledgeRefreshPacingStaleReportsAndWatchdog: a project is refreshed
// at most once per interval unless an operator asks; a report whose Seq is
// not current (the watchdog reclaimed its refresh) changes nothing.
func TestKnowledgeRefreshPacingStaleReportsAndWatchdog(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	now := time.Now()
	f.o.maybeRefreshKnowledge(&f.state, now)
	rep := f.awaitKnowledge(t)
	require.NoError(t, rep.Err)
	assert.Equal(t, knowledge.OutcomeProposed, rep.Outcome)
	assert.Equal(t, knowledge.DraftedByTemplate, rep.DraftedBy)

	f.o.maybeRefreshKnowledge(&f.state, now.Add(time.Hour))
	assert.False(t, f.state.Knowledge.InFlight, "within the interval nothing starts")
	require.NoError(t, f.o.RequestKnowledgeRefresh("checkout"))
	f.state = f.o.handleEvent(t.Context(), f.state, <-f.o.events)
	f.o.maybeRefreshKnowledge(&f.state, now.Add(time.Hour))
	require.True(t, f.state.Knowledge.InFlight, "an operator's request refreshes now")
	seq := f.state.Knowledge.Seq

	// Watchdog: past the deadline the refresh is reclaimed and Seq moves on.
	f.o.maybeRefreshKnowledge(&f.state, now.Add(time.Hour+f.o.knowledgeRefreshDeadline()+time.Second))
	assert.Greater(t, f.state.Knowledge.Seq, seq)
	late := f.awaitKnowledge(t)
	assert.Equal(t, seq, late.Seq)
	assert.False(t, f.state.Knowledge.InFlight, "the stale report did not complete the current generation's bookkeeping")

	// A report with a foreign Seq is ignored outright.
	f.state.Knowledge.InFlight, f.state.Knowledge.Seq = true, 99
	f.o.applyKnowledgeRefreshed(&f.state, &KnowledgeReport{Seq: 3, Slug: "checkout", Outcome: knowledge.OutcomeProposed})
	assert.True(t, f.state.Knowledge.InFlight)
	assert.Equal(t, "", f.o.knowledgeDraftPlan().Command, "\"template\" never calls an agent")
	assert.Error(t, f.o.RequestKnowledgeRefresh("../etc"))
}

// TestKnowledgeOffOrUnsupportedReadsNothing: with the feature off, or a
// tracker that cannot read project context, no refresh starts.
func TestKnowledgeOffOrUnsupportedReadsNothing(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	f.cfg.Knowledge.Enabled = false
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	assert.False(t, f.state.Knowledge.InFlight)
	pc, gc := f.mt.KnowledgeCalls()
	assert.Zero(t, pc+gc)

	f.cfg.Knowledge.Enabled = true
	f.o.tracker = noKnowledgeTracker{f.mt}
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	assert.False(t, f.state.Knowledge.InFlight, "a tracker without the reader is skipped")

	f.o.tracker = unsupportedKnowledgeTracker{f.mt}
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	rep := f.awaitKnowledge(t)
	assert.True(t, rep.Unsupported)
	assert.True(t, f.state.Knowledge.Unsupported)
	f.state.Knowledge.Requested = map[string]bool{"checkout": true}
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	assert.False(t, f.state.Knowledge.InFlight, "unsupported: no further refresh this session")
}

// noKnowledgeTracker hides the memory tracker's ProjectContextReader.
type noKnowledgeTracker struct{ tracker.Tracker }

// unsupportedKnowledgeTracker answers like the store over an adapter
// without project context.
type unsupportedKnowledgeTracker struct{ tracker.Tracker }

func (unsupportedKnowledgeTracker) FetchProjectContext(context.Context, string) (domain.ProjectContext, error) {
	return domain.ProjectContext{}, tracker.ErrProjectContextUnsupported
}

func (unsupportedKnowledgeTracker) FetchGoalChain(context.Context, string) (domain.GoalChain, error) {
	return domain.GoalChain{}, tracker.ErrProjectContextUnsupported
}

// renderKnowledgePrompt runs the real runWorker once under a dispatched run
// and returns the first turn's prompt and the run's entry.
func (f *knowledgeFixture) renderKnowledgePrompt(t *testing.T) (string, *RunEntry) {
	t.Helper()
	runner := &promptCapturingRunner{}
	f.o.runner = runner
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	ctx := f.o.startRun(t.Context(), &f.state, entry)
	f.o.workersWg.Add(f.issue.Identifier)
	f.o.runWorker(ctx, f.issue, 0, "", "claude", "claude", "implementer", true, nil, nil, nil)
	runner.mu.Lock()
	defer runner.mu.Unlock()
	require.NotEmpty(t, runner.prompts)
	return runner.prompts[0], entry
}

// TestProjectContextBlockInPromptAfterIssueAndInDigest (project brief): an
// approved brief plus the issue's goal chain reach the worker's prompt as
// one delimited untrusted-data block placed right after the WORKFLOW.md
// body and before the Operator Reply Channel and every trusted block
// (rules, SOUL.md, INSTRUCTIONS.md); it is redacted; the brief is a digest
// component only when present (a run without one keeps its digest);
// printing {{ project.* }} in the template suppresses the automatic block;
// ComposeEvalPrompt renders and digests the same brief.
func TestProjectContextBlockInPromptAfterIssueAndInDigest(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}"
	f.cfg.Agent.MaxTurns = 1
	f.cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude", Soul: "SOUL-MARK", Instructions: "INSTRUCTIONS-MARK"}
	f.mt.SetGoalChain("id1", domain.GoalChain{ProjectSlug: "checkout",
		Milestone: &domain.GoalLink{Kind: domain.KnowledgeSourceMilestone, Title: "MILESTONE-MARK Beta", Description: "Ship to 10%."},
		Parents:   []domain.GoalLink{{Kind: "parent", Identifier: "ENG-0", Title: "PARENT-MARK checkout v2"}}})

	// No approved brief yet (feature on): the digest is the pre-feature one,
	// checked against legacyDigest — an independent re-implementation of the
	// #186/#202 formula that has no knowledge field at all — not against a
	// second run of the same code.
	noBrief, partsNoBrief := (&provenanceFixture{o: f.o, cfg: f.cfg, state: f.state, issue: f.issue}).digestFor(t, "")
	assert.Empty(t, partsNoBrief.Knowledge)
	ruleSet := f.o.resolveRunRules("implementer", "claude")
	mem := f.o.resolveRunMemory(&RunEntry{Issue: f.issue, ProfileName: "implementer"}, ruleSet)
	assert.Equal(t, legacyDigest(profilePromptComponents(f.cfg, "implementer", "claude", false, ruleSet, mem, "")), noBrief,
		"without an approved brief the digest is the pre-feature formula")

	// Approve a template brief.
	_, err := f.store.Refresh(knowledge.RefreshInput{Context: knowledgeProjectContext(), Now: time.Now()})
	require.NoError(t, err)
	_, err = f.store.Approve("checkout")
	require.NoError(t, err)

	p, entry := f.renderKnowledgePrompt(t)
	at := func(s string) int {
		i := strings.Index(p, s)
		require.GreaterOrEqual(t, i, 0, "%q missing from prompt:\n%s", s, p)
		return i
	}
	tmpl, header, open := at("TEMPLATE-MARK ENG-1"), at(knowledge.BlockHeader), at("<project-context>")
	initiative, milestone, parent := at("INITIATIVE-MARK"), at("MILESTONE-MARK"), at("PARENT-MARK")
	why, closeTag, envelope := at("### Project brief"), at("</project-context>"), at("## Operator Reply Channel")
	assert.Contains(t, p[why:closeTag], "PROJECT-WHY", "the approved brief is inside the block")
	soul, instr := at("SOUL-MARK"), at("INSTRUCTIONS-MARK")
	assert.Less(t, tmpl, header, "the issue (template body) comes first")
	assert.Less(t, header, open)
	assert.Less(t, open, initiative)
	assert.Less(t, initiative, milestone, "goal chain outermost first")
	assert.Less(t, milestone, parent)
	assert.Less(t, parent, why, "goal chain before the brief")
	assert.Less(t, why, closeTag)
	assert.Less(t, closeTag, envelope, "the block closes before the daemon's blocks")
	assert.Less(t, envelope, soul, "trusted instructions come after the untrusted block")
	assert.Less(t, soul, instr)
	assert.Equal(t, 1, strings.Count(p, knowledge.BlockHeader))
	assert.NotContains(t, p, knowledgeSecret, "tracker text is redacted")
	require.NotEmpty(t, entry.PromptParts.Knowledge, "the approved brief is a digest component")
	assert.NotEqual(t, noBrief, entry.PromptDigest)

	// ComposeEvalPrompt renders the same brief (no goal chain) and digest.
	composed, err := ComposeEvalPrompt(EvalPromptInput{Config: f.cfg, ProfileName: "implementer", Backend: "claude", Issue: f.issue})
	require.NoError(t, err)
	assert.Equal(t, entry.PromptDigest, composed.Digest)
	assert.Contains(t, composed.Text, "PROJECT-WHY")
	assert.NotContains(t, composed.Text, "PARENT-MARK")

	// A template that prints the project binding places it itself.
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}\nWHY:{{ project.goal_chain }}"
	placed, _ := f.renderKnowledgePrompt(t)
	assert.NotContains(t, placed, knowledge.BlockHeader, "no automatic block")
	assert.Contains(t, placed, "WHY:- Initiative: INITIATIVE-MARK")

	// Off: no block, and {{ project.brief }} still renders (bound empty).
	f.cfg.Knowledge.Enabled = false
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }} [{{ project.brief }}]"
	offPrompt, _ := f.renderKnowledgePrompt(t)
	assert.Contains(t, offPrompt, "TEMPLATE-MARK ENG-1 []")
	assert.NotContains(t, offPrompt, knowledge.BlockHeader)
}

// TestGoalChainReadsAreCached: a second run within the TTL reads neither the
// goal chain nor the project context again.
func TestGoalChainReadsAreCached(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	f.cfg.Agent.MaxTurns = 1
	f.cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude"}
	f.mt.SetGoalChain("id1", domain.GoalChain{ProjectSlug: "checkout"})
	_, _ = f.renderKnowledgePrompt(t)
	pc1, gc1 := f.mt.KnowledgeCalls()
	assert.Equal(t, 1, pc1)
	assert.Equal(t, 1, gc1)
	_, _ = f.renderKnowledgePrompt(t)
	pc2, gc2 := f.mt.KnowledgeCalls()
	assert.Equal(t, pc1, pc2, "project context cached")
	assert.Equal(t, gc1, gc2, "goal chain cached")
}

// TestObserveKnowledgeProjectsIsBounded.
func TestObserveKnowledgeProjectsIsBounded(t *testing.T) {
	var s State
	now := time.Now()
	for i := range maxKnowledgeProjects + 10 {
		observeKnowledgeProjects(&s, []domain.Issue{{ProjectSlug: "p" + string(rune('a'+i%26)) + strings.Repeat("x", i)}}, now.Add(time.Duration(i)*time.Second))
	}
	observeKnowledgeProjects(&s, []domain.Issue{{ProjectSlug: "../bad"}, {ProjectSlug: ""}}, now)
	assert.Len(t, s.Knowledge.Projects, maxKnowledgeProjects)
	assert.NotContains(t, s.Knowledge.Projects, "../bad")
}

// TestKnowledgeDigestGoldenUnchangedWithoutBrief (project brief): a run
// without an approved brief keeps the digest the #186 formula gave before
// the feature existed — the golden value below was computed independently
// (a Python re-implementation of the length-prefixed SHA-256 over the
// version, soul, instructions, rules and template fields) — and a brief
// changes the digest only through its own part.
func TestKnowledgeDigestGoldenUnchangedWithoutBrief(t *testing.T) {
	c := promptComponents{soul: "S", instructions: "I", template: "T"}
	d, parts := c.digest()
	assert.Equal(t, "ca78fc439fa0abc3f7b1545787e510897ebc3f408c0f5a6242a8127a42d57039", d)
	assert.Equal(t, legacyDigest(c), d, "the pre-#218 formula")
	assert.Empty(t, parts.Knowledge)

	c.knowledge = "BRIEF"
	d2, parts2 := c.digest()
	assert.NotEqual(t, d, d2)
	assert.NotEmpty(t, parts2.Knowledge)
	parts2.Knowledge = ""
	assert.Equal(t, parts, parts2, "no other part moves")
}

// TestNoProjectWideTrackerTextWithoutApprovedBrief (project brief): project
// wide tracker text — the project overview, initiative and milestone
// descriptions — reaches a prompt ONLY through the approved brief. With no
// brief, and after the only proposal was rejected, the goal chain carries
// the initiative, project and milestone titles only; parent issues keep
// their (redacted) description, being issue data like the issue body.
func TestNoProjectWideTrackerTextWithoutApprovedBrief(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}"
	f.cfg.Agent.MaxTurns = 1
	f.cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude"}
	f.mt.SetGoalChain("id1", domain.GoalChain{ProjectSlug: "checkout",
		Milestone: &domain.GoalLink{Kind: domain.KnowledgeSourceMilestone, Title: "MILESTONE-MARK Beta", Description: "MILESTONE-DESC ship to 10%."},
		Parents:   []domain.GoalLink{{Kind: "parent", Identifier: "ENG-0", Title: "PARENT-MARK checkout v2", Description: "PARENT-DESC collapse the steps " + knowledgeSecret}}})

	// No approved brief, nothing proposed yet.
	p0, _ := f.renderKnowledgePrompt(t)
	// A refresh proposes; the operator rejects the only proposal.
	f.o.maybeRefreshKnowledge(&f.state, time.Now())
	rep := f.awaitKnowledge(t)
	require.Equal(t, knowledge.OutcomeProposed, rep.Outcome)
	_, err := f.store.Reject("checkout")
	require.NoError(t, err)
	brief, _ := f.store.Brief("checkout")
	require.Empty(t, brief, "precondition: no approved brief")
	p1, _ := f.renderKnowledgePrompt(t)

	for name, p := range map[string]string{"no brief": p0, "rejected proposal": p1} {
		for _, mark := range []string{"INITIATIVE-MARK", "Project: Checkout", "MILESTONE-MARK", "PARENT-MARK", "PARENT-DESC"} {
			assert.Contains(t, p, mark, "%s: the goal chain keeps %s", name, mark)
		}
		for _, leak := range []string{"PROJECT-WHY", "Q4.", "MILESTONE-DESC", "PRD-MARK", "### Project brief"} {
			assert.NotContains(t, p, leak, "%s: project-wide tracker text without an approved brief: %s", name, leak)
		}
		assert.NotContains(t, p, knowledgeSecret, "%s: a parent description is redacted", name)
	}
}
