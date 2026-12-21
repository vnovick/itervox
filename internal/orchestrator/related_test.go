package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

// relatedForeignSecret is a token in another issue's description: it must
// reach no prompt, redacted or not.
const relatedForeignSecret = "lin_api_cccccccccccccccccccccccccccccccc"

// relatedForeignMarks are texts only other issues' descriptions, comments,
// plans and handoffs hold.
var relatedForeignMarks = []string{"FOREIGN-DESC-MARK", "FOREIGN-COMMENT-MARK", "FOREIGN-DESC3-MARK",
	"FOREIGN-PLAN-MARK", "FOREIGN-HANDOFF-MARK", relatedForeignSecret}

func relatedOnCfg() config.RelatedConfig {
	return config.RelatedConfig{Enabled: true, MaxItems: config.DefaultRelatedMaxItems,
		TokenBudget: config.DefaultRelatedTokenBudget, MaxAgeDays: config.DefaultRelatedMaxAgeDays}
}

// relatedIssues are ENG-1 (the run's issue, blocked by ENG-2), ENG-2 (its
// done blocker, whose description and comment are foreign text), ENG-3 (a
// text match with a foreign description), ENG-9 (sharing nothing with
// anyone) and unrelated filler.
func relatedIssues() []domain.Issue {
	at := time.Now().Add(-time.Hour)
	issues := []domain.Issue{
		{ID: "id1", Identifier: "ENG-1", Title: "Export orders as CSV", Description: strp("Add a CSV export to the orders page."),
			State: "In Progress", ProjectSlug: "checkout", UpdatedAt: &at,
			BlockedBy: []domain.BlockerRef{{ID: strp("id2"), Identifier: strp("ENG-2"), State: strp("Done")}}},
		{ID: "id2", Identifier: "ENG-2", Title: "Add CSV parser", State: "Done", URL: strp("https://linear.app/x/ENG-2"), UpdatedAt: &at,
			Description: strp("FOREIGN-DESC-MARK parse the CSV files; key " + relatedForeignSecret),
			Comments:    []domain.Comment{{Body: "FOREIGN-COMMENT-MARK the parser must stream"}}},
		{ID: "id3", Identifier: "ENG-3", Title: "CSV export for orders is slow", State: "Todo", UpdatedAt: &at,
			Description: strp("FOREIGN-DESC3-MARK the orders CSV export times out")},
		{ID: "id9", Identifier: "ENG-9", Title: "Rotate the TLS certificate", State: "Todo", ProjectSlug: "checkout", UpdatedAt: &at},
	}
	for i, title := range []string{"Onboarding email copy", "Dark mode toggle", "Login rate limit", "Avatar upload size",
		"Search box focus", "Billing address form"} {
		issues = append(issues, domain.Issue{ID: "f" + string(rune('a'+i)), Identifier: "FIL-" + string(rune('A'+i)),
			Title: title, State: "Todo", UpdatedAt: &at})
	}
	return issues
}

// relatedFixture is a daemon with related work on over a memory tracker
// holding relatedIssues, listing them as the tracker store would.
type relatedFixture struct {
	o     *Orchestrator
	cfg   *config.Config
	mt    *tracker.MemoryTracker
	state State
	issue domain.Issue
	wf    string
}

func newRelatedFixture(t *testing.T, withBrief bool) *relatedFixture {
	t.Helper()
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	cfg := automationBaseCfg()
	cfg.WorkflowPath = wf
	cfg.Related = relatedOnCfg()
	cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}"
	cfg.Agent.MaxTurns = 1
	// One profile: no sub-agent roster, whose order is not fixed.
	cfg.Agent.Profiles = map[string]config.AgentProfile{"implementer": {Command: "claude", Soul: "SOUL-MARK", Instructions: "INSTRUCTIONS-MARK"}}
	issues := relatedIssues()
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	if withBrief {
		cfg.Knowledge = knowledgeOnCfg()
		mt.SetProjectContext(knowledgeProjectContext())
		store := knowledge.Store{WorkflowPath: wf}
		_, err := store.Refresh(knowledge.RefreshInput{Context: knowledgeProjectContext(), Now: time.Now()})
		require.NoError(t, err)
		_, err = store.Approve("checkout")
		require.NoError(t, err)
	}
	o := New(cfg, mt, nil, &stubWorkspaceProvider{path: t.TempDir()})
	o.events = make(chan OrchestratorEvent, 64)
	states := append(append([]string{}, cfg.Tracker.ActiveStates...), cfg.Tracker.TerminalStates...)
	o.SetRelatedSources(RelatedSources{
		Issues: func(ctx context.Context) ([]domain.Issue, error) { return mt.FetchIssuesByStates(ctx, states) },
		Plans: func() []related.Plan {
			return []related.Plan{
				{Identifier: "ENG-1", StepTitles: []string{"Write the CSV writer"}, Files: []string{"src/export.ts"}, UpdatedAt: time.Now()},
				{Identifier: "ENG-3", StepTitles: []string{"FOREIGN-PLAN-MARK stream the export"}, Files: []string{"src/export.ts"}, UpdatedAt: time.Now()},
			}
		},
	})
	return &relatedFixture{o: o, cfg: cfg, mt: mt, state: NewState(cfg), issue: issues[0], wf: wf}
}

// build builds the index the way the index goroutine does.
func (f *relatedFixture) build(t *testing.T) {
	t.Helper()
	f.o.buildRelatedIndexOnce(t.Context())
	require.NotNil(t, f.o.relatedIdx.index())
}

// render runs the real runWorker once under a dispatched run of f.issue, in
// a fresh workspace, and returns the first turn's prompt and the run's
// entry.
func (f *relatedFixture) render(t *testing.T) (string, *RunEntry) {
	t.Helper()
	runner := &promptCapturingRunner{}
	f.o.runner = runner
	f.o.workspace = &stubWorkspaceProvider{path: t.TempDir()}
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	ctx := f.o.startRun(t.Context(), &f.state, entry)
	f.o.workersWg.Add(f.issue.Identifier)
	f.o.runWorker(ctx, f.issue, 0, "", "claude", "claude", "implementer", true, nil, nil, nil)
	runner.mu.Lock()
	defer runner.mu.Unlock()
	require.NotEmpty(t, runner.prompts)
	return runner.prompts[0], entry
}

// runTimestampRe matches a run's handoff timestamp, which differs per run.
var runTimestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}\.\d{3}Z`)

// sameRun masks what legitimately differs between two runs of one issue.
func sameRun(p string) string { return runTimestampRe.ReplaceAllString(p, "<run>") }

// TestRelatedBlockInPromptAfterProjectContextAndInDigest (manager.md §3.1):
// the `## Related work` block sits right after the project context block,
// before the Operator Reply Channel and every trusted block; it is a digest
// component when present; the run records the picked identifiers, and its
// history row carries them; a template that prints `{{ related }}` (or a
// field of it) places it itself and turns the automatic block off.
func TestRelatedBlockInPromptAfterProjectContextAndInDigest(t *testing.T) {
	f := newRelatedFixture(t, true)
	f.build(t)
	p, entry := f.render(t)
	at := func(s string) int {
		i := strings.Index(p, s)
		require.GreaterOrEqual(t, i, 0, "%q missing from prompt:\n%s", s, p)
		return i
	}
	tmpl, project, closeTag := at("TEMPLATE-MARK ENG-1"), at(knowledge.BlockHeader), at("</project-context>")
	block, envelope, soul, instr := at(related.Heading), at("## Operator Reply Channel"), at("SOUL-MARK"), at("INSTRUCTIONS-MARK")
	assert.Less(t, tmpl, project, "the issue first")
	assert.Less(t, closeTag, block, "related work right after the project context")
	assert.Equal(t, strings.TrimSpace(p[closeTag+len("</project-context>"):block]), "", "nothing between them")
	assert.Less(t, block, envelope, "before the daemon's blocks")
	assert.Less(t, envelope, soul)
	assert.Less(t, soul, instr)
	assert.Equal(t, 1, strings.Count(p, related.Heading))
	assert.Contains(t, p, "\n- ENG-2 · Add CSV parser · Done · https://linear.app/x/ENG-2 · blocks this\n")
	assert.Contains(t, p, "\n- ENG-3 · CSV export for orders is slow · Todo · plans to edit src/export.ts\n")

	require.Equal(t, []string{"ENG-2", "ENG-3"}, entry.RelatedIDs, "declared first, then file overlap")
	assert.Len(t, entry.PromptParts.Related, promptPartDigestLen, "the block is a digest component")
	withBlock := entry.PromptDigest

	// The run's history row names the items and the block's digest.
	f.state.Running[f.issue.ID] = entry
	attempt := 0
	f.state = f.o.handleEvent(t.Context(), f.state, OrchestratorEvent{
		Type: EventWorkerExited, IssueID: f.issue.ID, RunID: entry.RunID,
		RunEntry: &RunEntry{Issue: f.issue, TerminalReason: TerminalSucceeded, RetryAttempt: &attempt},
	})
	hist := f.o.RunHistory()
	require.NotEmpty(t, hist)
	assert.Equal(t, entry.RelatedIDs, hist[len(hist)-1].RelatedIDs)
	assert.Equal(t, entry.PromptParts.Related, hist[len(hist)-1].PromptParts.Related)

	// A template that prints a field of `related` places it: no automatic
	// block; the ids render where the template puts them.
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}\nRELATED:{{ related.ids | join: \",\" }}"
	placed, placedEntry := f.render(t)
	assert.NotContains(t, placed, related.Heading, "no automatic block")
	assert.Contains(t, placed, "RELATED:ENG-2,ENG-3")
	assert.Equal(t, entry.RelatedIDs, placedEntry.RelatedIDs)

	// A profile's INSTRUCTIONS.md printing {{ related }} places the whole
	// block once, where it stands.
	f.cfg.PromptTemplate = "TEMPLATE-MARK {{ issue.identifier }}"
	f.cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude", Soul: "SOUL-MARK", Instructions: "INSTRUCTIONS-MARK\n{{ related }}"}
	inInstr, _ := f.render(t)
	require.Equal(t, 1, strings.Count(inInstr, related.Heading))
	assert.Less(t, strings.Index(inInstr, "INSTRUCTIONS-MARK"), strings.Index(inInstr, related.Heading))

	// A changed related list is another prompt version.
	f.cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude", Soul: "SOUL-MARK", Instructions: "INSTRUCTIONS-MARK"}
	f.cfg.Related.MaxItems = 1
	_, one := f.render(t)
	assert.Equal(t, []string{"ENG-2"}, one.RelatedIDs)
	assert.NotEqual(t, withBlock, one.PromptDigest)
}

// TestNoRelatedBlockIsByteIdenticalToBefore (manager.md §3.1): with the
// feature off, with the index not built yet, and with an empty list, a run
// gets no block, no RelatedIDs and no related part, and its digest is the
// pre-feature formula (legacyDigest, an independent re-implementation with
// no related field); its prompt is byte for byte the prompt it gets with
// the feature off.
func TestNoRelatedBlockIsByteIdenticalToBefore(t *testing.T) {
	f := newRelatedFixture(t, false)
	ruleSet := f.o.resolveRunRules("implementer", "claude")
	check := func(name string, entry *RunEntry) {
		t.Helper()
		mem := f.o.resolveRunMemory(&RunEntry{Issue: f.issue, ProfileName: "implementer"}, ruleSet)
		assert.Equal(t, legacyDigest(profilePromptComponents(f.cfg, "implementer", "claude", false, ruleSet, mem, "")),
			entry.PromptDigest, "%s: the pre-feature digest", name)
		assert.Empty(t, entry.PromptParts.Related, name)
		assert.Empty(t, entry.RelatedIDs, name)
	}

	// Off: the index is not even built.
	f.cfg.Related.Enabled = false
	f.o.buildRelatedIndexOnce(t.Context()) // a stray build changes nothing while off
	off, offEntry := f.render(t)
	assert.NotContains(t, off, related.Heading)
	check("off", offEntry)

	// On, the index not built yet: no block, no wait.
	f.cfg.Related.Enabled = true
	f.o.relatedIdx.set(nil)
	notReady, entry := f.render(t)
	assert.Equal(t, sameRun(off), sameRun(notReady))
	check("not ready", entry)

	// On and built, for an issue nothing relates to: an empty list prints
	// no block.
	f.build(t)
	f.issue = relatedIssues()[3] // ENG-9
	f.cfg.Related.Enabled = false
	lonelyOff, _ := f.render(t)
	f.cfg.Related.Enabled = true
	lonely, entry := f.render(t)
	assert.Equal(t, sameRun(lonelyOff), sameRun(lonely))
	check("empty list", entry)

	// The digest golden for a run with no block is unchanged (computed by the
	// pre-feature algorithm; see TestKnowledgeDigestPositionIsPinned).
	c := goldenComponents()
	c.pack = "acme/secfix@1.2.0\nsha256:abc"
	c.skills = "## Skills\n\n- `secfix.x`"
	c.knowledge = "BRIEF"
	d, parts := c.digest()
	assert.Equal(t, goldenKnowledgeDigest, d)
	assert.Empty(t, parts.Related)
	c.related = "## Related work\nX"
	d2, parts2 := c.digest()
	assert.NotEqual(t, d, d2)
	assert.Len(t, parts2.Related, promptPartDigestLen)
	parts2.Related = ""
	assert.Equal(t, parts, parts2, "no other part moves")
}

// TestRelatedBlockHasNoForeignIssueText (manager.md §3.1, the goal-chain
// rule): another issue's description, comments, plan text, handoff titles
// and secrets never reach a run's prompt through related work, nor the
// dashboard's related route; the block names the issues by title and link
// only (ENG-3, picked, has all of them). The route
// serves what a run gets, the goal chain's parent (cached by the issue's
// tracker id) included, also for an issue that is not running.
func TestRelatedBlockHasNoForeignIssueText(t *testing.T) {
	f := newRelatedFixture(t, false)
	f.mt.AddHumanComment("id3", "FOREIGN-COMMENT-MARK on ENG-3")
	// ENG-3 has a finished run whose handoff the index reads.
	hd := filepath.Join(f.o.workspace.(*stubWorkspaceProvider).path, HandoffDirRelPath)
	require.NoError(t, os.MkdirAll(hd, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-12-01T10-00-00.000Z_implementer.md"),
		[]byte("# FOREIGN-HANDOFF-MARK streamed the export\n\nbody"), 0o644))
	f.o.addCompletedRun(CompletedRun{Identifier: "ENG-3", Title: "CSV export for orders is slow", Status: "succeeded"})
	f.o.knowledgeCache.putChain("id1", domain.GoalChain{Parents: []domain.GoalLink{
		{Kind: "parent", Identifier: "ENG-50", URL: "https://linear.app/x/ENG-50"}}}, time.Now())
	f.build(t)
	p, entry := f.render(t)
	require.Contains(t, p, related.Heading)
	require.Contains(t, entry.RelatedIDs, "ENG-2")
	require.Contains(t, entry.RelatedIDs, "ENG-3")
	require.Contains(t, entry.RelatedIDs, "ENG-50", "the goal chain's parent")
	assert.Contains(t, p, "Add CSV parser", "titles are printed")
	for _, mark := range relatedForeignMarks {
		assert.NotContains(t, p, mark, "foreign text reached the prompt")
	}

	res := f.o.RelatedWork(t.Context(), "ENG-1")
	require.True(t, res.Ready)
	got := make([]string, len(res.Items))
	for i, it := range res.Items {
		got[i] = it.Identifier
	}
	assert.Equal(t, entry.RelatedIDs, got, "the route serves what a run gets")
	blob, err := json.Marshal(res)
	require.NoError(t, err)
	for _, mark := range relatedForeignMarks {
		assert.NotContains(t, string(blob), mark, "foreign text reached the related route")
	}
}

// TestRelatedIndexBuildsOffTheLoopAndStartRunNeverWaits (manager.md §3.3):
// the index goroutine builds on a nudge, off the loop; while a build is
// still reading (a slow issue listing), startRun gives no block at once
// instead of waiting; once built, runs get the block; the goroutine ends
// with Run's context and is joined by relatedWg.
func TestRelatedIndexBuildsOffTheLoopAndStartRunNeverWaits(t *testing.T) {
	f := newRelatedFixture(t, false)
	gap := relatedRebuildGap
	relatedRebuildGap = 10 * time.Millisecond
	t.Cleanup(func() { relatedRebuildGap = gap })
	release := make(chan struct{})
	var listed atomic.Int32
	states := append(append([]string{}, f.cfg.Tracker.ActiveStates...), f.cfg.Tracker.TerminalStates...)
	f.o.SetRelatedSources(RelatedSources{Issues: func(ctx context.Context) ([]domain.Issue, error) {
		listed.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return f.mt.FetchIssuesByStates(ctx, states)
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.o.startRelatedIndex(ctx)
	require.Eventually(t, func() bool { return listed.Load() == 1 }, 5*time.Second, 5*time.Millisecond, "the first build starts on its own")

	began := time.Now()
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Less(t, time.Since(began), time.Second, "startRun never waits for the index")
	assert.Empty(t, entry.RelatedIDs, "an index that is not built gives no block")

	close(release)
	require.Eventually(t, func() bool { return f.o.relatedIdx.index() != nil }, 5*time.Second, 5*time.Millisecond)
	entry = &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, entry.RelatedIDs, "the declared blocker, then a text match")

	// A nudge rebuilds; nudges made meanwhile coalesce into one build.
	for range 5 {
		f.o.NoteRelatedWorkChanged()
	}
	require.Eventually(t, func() bool { return listed.Load() >= 2 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.LessOrEqual(t, listed.Load(), int32(3), "five nudges, at most two more builds")

	cancel()
	done := make(chan struct{})
	go func() { f.o.relatedWg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the index goroutine did not end with its context")
	}
}

// TestRelatedOffStartsNothing: with related.enabled off no index goroutine
// starts, nudges are no-ops and the route reports the feature off.
func TestRelatedOffStartsNothing(t *testing.T) {
	f := newRelatedFixture(t, false)
	f.cfg.Related.Enabled = false
	var listed atomic.Int32
	f.o.SetRelatedSources(RelatedSources{Issues: func(context.Context) ([]domain.Issue, error) {
		listed.Add(1)
		return nil, nil
	}})
	f.o.startRelatedIndex(t.Context())
	f.o.NoteRelatedWorkChanged()
	f.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, Issues: relatedIssues()})
	f.o.relatedWg.Wait()
	assert.Zero(t, listed.Load())
	assert.Nil(t, f.o.relatedIdx.index())
	assert.Equal(t, RelatedWorkResult{}, f.o.RelatedWork(t.Context(), "ENG-1"))

	// Off, cmd/itervox wires no sources at all, so no listing holds the
	// issues: a successful poll's issues are still not kept.
	f.o.SetRelatedSources(RelatedSources{})
	f.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, Issues: relatedIssues()})
	assert.Empty(t, f.o.relatedIdx.polledIssues(), "off: a poll's issues are not kept")

	f.cfg.Related.Enabled = true
	assert.Equal(t, RelatedWorkResult{Enabled: true}, f.o.RelatedWork(t.Context(), "ENG-1"), "on, not built yet")
}

// TestRelatedQueryDeclaredLinksFromState: the declared links event-loop
// state knows — the dependency audit's issues blocked by this one (a
// sub-issue blocker makes the blocked issue the parent), inferred edges at
// or above their confidence threshold in both directions, the goal chain's
// parent — and the live runs.
func TestRelatedQueryDeclaredLinksFromState(t *testing.T) {
	o := New(automationBaseCfg(), tracker.NewMemoryTracker(nil, nil, nil), nil, nil)
	now := time.Now()
	state := State{
		DependencyAudit: map[string]*DependencyAuditEntry{
			"idA": {Identifier: "ENG-5", IssueState: "Todo", BlockedBy: []domain.BlockerRef{{Identifier: strp("ENG-1")}}},
			"idB": {Identifier: "ENG-6", BlockedBy: []domain.BlockerRef{{Identifier: strp("ENG-1"), Origin: domain.BlockerOriginSubIssue}}},
			"idC": {Identifier: "ENG-13", BlockedBy: []domain.BlockerRef{{Identifier: strp("ENG-99")}}},
		},
		InferredDeps: map[string][]InferredDepEntry{
			"ENG-1":  {{Source: "ENG-7"}, {Source: "ENG-8", BelowThreshold: true}},
			"ENG-9":  {{Source: "ENG-1"}},
			"ENG-10": {{Source: "ENG-1", BelowThreshold: true}},
		},
		Running: map[string]*RunEntry{"idL": {Issue: domain.Issue{Identifier: "ENG-11"}}},
	}
	o.knowledgeCache.putChain("id1", domain.GoalChain{Parents: []domain.GoalLink{{Kind: "parent", Identifier: "ENG-12", URL: "https://linear.app/x/ENG-12"}}}, now)
	q := o.relatedQueryFor(state, "id1", related.Query{Identifier: "ENG-1", Title: "Export"}, now)
	reasons := map[string]string{}
	for _, l := range q.Links {
		reasons[l.Identifier] = l.Reason
	}
	assert.Equal(t, map[string]string{
		"ENG-5": related.ReasonBlockedByThis, "ENG-6": related.ReasonParentOfThis,
		"ENG-7": related.ReasonInferredBlocks, "ENG-9": related.ReasonInferredBlockedBy,
		"ENG-12": related.ReasonParentOfThis,
	}, reasons)
	assert.Equal(t, map[string]bool{"ENG-11": true}, q.Live)
	assert.Equal(t, related.ReasonBlockedByThis, q.Links[0].Reason, "strongest reason first")
	assert.Equal(t, "Todo", q.Links[0].State)
}

// TestRelatedCorpusReadsPlansDiffsHandoffsAndPRs (manager.md §3.2-3.3): a
// build reads the live and continuing runs' worktree diffs and the plans
// (both without Itervox's own files and lockfiles), the handoff titles of
// worktrees with a run and the PR outcome ledger; a retry's own diff and a
// live run's diff overlap into "also edits"; a handoff title picks its
// issue but never reaches the block.
func TestRelatedCorpusReadsPlansDiffsHandoffsAndPRs(t *testing.T) {
	root := t.TempDir()
	cfg := automationBaseCfg()
	cfg.Workspace.Root = root
	cfg.Workspace.BaseBranch = "main"
	cfg.Related = relatedOnCfg()
	at := time.Now().Add(-time.Hour)
	issues := []domain.Issue{
		{ID: "id1", Identifier: "ENG-1", Title: "Paginate the orders list", State: "In Progress", UpdatedAt: &at},
		{ID: "id2", Identifier: "ENG-2", Title: "Retry the export", State: "Todo", UpdatedAt: &at},
		{ID: "id3", Identifier: "ENG-3", Title: "Done work", State: "Done", UpdatedAt: &at},
	}
	o := New(cfg, tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, workspace.NewManager(cfg))
	o.SetRelatedSources(RelatedSources{Plans: func() []related.Plan {
		return []related.Plan{{Identifier: "ENG-2", StepTitles: []string{"Bump the parser"}, UpdatedAt: at,
			Files: []string{"go.sum", ".itervox/handoff/x.md", "web/pnpm-lock.yaml", "src/retry.ts"}}}
	}})
	worktree := func(id string, files map[string]string) {
		dir := filepath.Join(root, id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		gitRun(t, dir, "init", "-q", "-b", "main")
		gitRun(t, dir, "config", "user.email", "t@t")
		gitRun(t, dir, "config", "user.name", "t")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), []byte("base\n"), 0o644))
		gitRun(t, dir, "add", ".")
		gitRun(t, dir, "commit", "-q", "-m", "base")
		gitRun(t, dir, "checkout", "-q", "-b", "work")
		for name, body := range files {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
		}
	}
	worktree("ENG-1", map[string]string{"src/export.ts": "x", "go.sum": "x", ".itervox/handoff/plan-checks.json": "{}"})
	worktree("ENG-2", map[string]string{"src/export.ts": "y", "src/retry.ts": "y"})
	hd := filepath.Join(root, "ENG-3", ".itervox", "handoff")
	require.NoError(t, os.MkdirAll(hd, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-12-01T10-00-00.000Z_implementer.md"),
		[]byte("# FOREIGN-HANDOFF-MARK wired the CSV writer\n\nbody"), 0o644))
	// No heading: titled by its file name, which is not indexed.
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-12-02T10-00-00.000Z_implementer.md"),
		[]byte("> Synthesized handoff\n\nno summary"), 0o644))
	// A run that did not finish.
	require.NoError(t, os.WriteFile(filepath.Join(hd, "2026-12-03T10-00-00.000Z_implementer.partial.md"),
		[]byte("# half done"), 0o644))

	state := NewState(cfg)
	state.Running["id1"] = &RunEntry{Issue: issues[0]}
	state.RetryAttempts["id2"] = &RetryEntry{IssueID: "id2", Identifier: "ENG-2", Attempt: 1}
	state.PROutcomes = map[string]PROutcome{"https://github.com/o/r/pull/87": {
		PRURL: "https://github.com/o/r/pull/87", Identifier: "ENG-3", State: PROutcomeMerged, UpdatedAt: at}}
	o.storeSnap(state)
	o.addCompletedRun(CompletedRun{Identifier: "ENG-3", Title: "Done work", Status: "succeeded"})
	o.relatedIdx.setPolled(issues)

	c, err := o.relatedCorpus(t.Context(), time.Now())
	require.NoError(t, err)
	assert.Equal(t, []string{"src/export.ts"}, c.Diffs["ENG-1"], "no .itervox files, no lockfiles")
	assert.ElementsMatch(t, []string{"src/export.ts", "src/retry.ts"}, c.Diffs["ENG-2"], "a retry's own diff")
	assert.Equal(t, []string{"FOREIGN-HANDOFF-MARK wired the CSV writer"}, c.Handoffs["ENG-3"])
	require.Len(t, c.Plans, 1, "the plans are read")
	assert.Equal(t, []string{"src/retry.ts"}, c.Plans[0].Files, "a plan's .itervox files and lockfiles are left out too")
	require.Len(t, c.PRs, 1)
	assert.Equal(t, 87, c.PRs[0].Number)
	assert.Len(t, c.Issues, 3)
	for _, is := range c.Issues {
		if is.Identifier == "ENG-3" {
			assert.True(t, is.Terminal)
		}
	}

	idx := related.Build(c)
	items := idx.Select(o.relatedQueryFor(state, "id2", related.Query{Identifier: "ENG-2", Title: "Retry the export"}, time.Now()), 5)
	b := related.NewBlock(items, config.DefaultRelatedTokenBudget)
	require.NotEmpty(t, b.Items)
	assert.Equal(t, "ENG-1", b.Items[0].Identifier)
	assert.Equal(t, "also edits src/export.ts", b.Items[0].Reason)
	assert.True(t, b.Items[0].Live)
	assert.Contains(t, b.Text, "In Progress, an agent is running · also edits src/export.ts")

	// ENG-3 is picked by its handoff title alone, which is not printed.
	byHandoff := related.NewBlock(idx.Select(related.Query{Identifier: "ENG-4", Title: "Wire the CSV writer"}, 5), config.DefaultRelatedTokenBudget)
	require.Contains(t, byHandoff.IDs(), "ENG-3", "picked by what its run did")
	assert.Contains(t, byHandoff.Text, "- ENG-3 · Done work · Done · PR #87 (merged) · shares: ")
	assert.NotContains(t, byHandoff.Text, "FOREIGN-HANDOFF-MARK", "handoff titles are indexed, never printed")
}

// TestRelatedIssueFallsBackToCreatedAt: an issue whose tracker sends no
// update time (the demo tracker, a hand-written local issue file) is as
// old as its creation, the way research dates it; the update time wins
// when there is one.
func TestRelatedIssueFallsBackToCreatedAt(t *testing.T) {
	created, updated := time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour)
	is := domain.Issue{ID: "id7", Identifier: "ITX-7", Title: "CSV export rounding", State: "Done", CreatedAt: &created}
	assert.Equal(t, created, relatedIssue(is, []string{"Done"}).UpdatedAt)
	is.UpdatedAt = &updated
	assert.Equal(t, updated, relatedIssue(is, []string{"Done"}).UpdatedAt)
	assert.True(t, relatedIssue(domain.Issue{Identifier: "ITX-9"}, nil).UpdatedAt.IsZero(), "no time at all")
}

// TestStalledRunKeepsRelatedIDs: the stall exit built by ReconcileStalls
// carries the run's related ids into history.
func TestStalledRunKeepsRelatedIDs(t *testing.T) {
	f := newRelatedFixture(t, false)
	f.build(t)
	f.cfg.Agent.StallTimeoutMs = 1
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now().Add(-time.Minute)}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	require.NotEmpty(t, entry.RelatedIDs)
	f.state.Running[f.issue.ID] = entry
	f.state.Claimed[f.issue.ID] = struct{}{}
	events := make(chan OrchestratorEvent, 4)
	f.state = ReconcileStalls(f.state, f.cfg, nil, time.Now(), events, nil)
	f.state = f.o.handleEvent(t.Context(), f.state, <-events)
	hist := f.o.RunHistory()
	require.NotEmpty(t, hist)
	got := hist[len(hist)-1]
	assert.Equal(t, "stalled", got.Status)
	assert.Equal(t, entry.RelatedIDs, got.RelatedIDs)
	assert.Equal(t, entry.PromptParts.Related, got.PromptParts.Related)
}

// TestRelatedPollFeedsTheIndexWithoutAListing: with no issue listing wired
// (a remote tracker without the store), a successful poll's issues are the
// index's corpus; a failed poll changes nothing; with a listing, polls only
// ask for a build.
func TestRelatedPollFeedsTheIndexWithoutAListing(t *testing.T) {
	f := newRelatedFixture(t, false)
	f.o.SetRelatedSources(RelatedSources{})
	f.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, FetchErr: context.DeadlineExceeded, Issues: relatedIssues()})
	assert.Empty(t, f.o.relatedIdx.polledIssues(), "a failed poll is not kept")
	f.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, Issues: relatedIssues()[:3]})
	require.Len(t, f.o.relatedIdx.polledIssues(), 3)
	select {
	case <-f.o.relatedIdx.nudgeCh():
	default:
		t.Fatal("a successful poll asks for a build")
	}
	f.build(t)
	assert.Equal(t, 3, f.o.relatedIdx.index().Len())
	entry := &RunEntry{Issue: f.issue, ProfileName: "implementer", Backend: "claude", StartedAt: time.Now()}
	_ = f.o.startRun(t.Context(), &f.state, entry)
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, entry.RelatedIDs)

	g := newRelatedFixture(t, false) // a listing is wired
	g.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, Issues: relatedIssues()})
	assert.Empty(t, g.o.relatedIdx.polledIssues(), "the listing holds them already")
}

// TestRelatedCorpusMaxAgeNeverWraps: a huge related.max_age_days never
// wraps the age limit into a negative or tiny duration.
func TestRelatedCorpusMaxAgeNeverWraps(t *testing.T) {
	f := newRelatedFixture(t, false)
	maxAge := func() time.Duration {
		c, err := f.o.relatedCorpus(t.Context(), time.Now())
		require.NoError(t, err)
		return c.MaxAge
	}
	for _, days := range []int{106752, 213504} {
		f.cfg.Related.MaxAgeDays = days
		assert.Equal(t, config.MaxRelatedMaxAgeDays*24*time.Hour, maxAge(), days)
	}
	f.cfg.Related.MaxAgeDays = 90
	assert.Equal(t, 90*24*time.Hour, maxAge())
}

// TestRelatedListingFailureKeepsTheLastIndex: a build whose issue listing
// fails keeps the last index instead of publishing one built from the
// running issues alone, and its log says so; a first build that cannot
// list leaves the index unbuilt (no block, never a wait); the next build
// that lists publishes again.
func TestRelatedListingFailureKeepsTheLastIndex(t *testing.T) {
	logs := captureSlog(t)
	f := newRelatedFixture(t, false)
	ids := func(res RelatedWorkResult) []string {
		var out []string
		for _, it := range res.Items {
			out = append(out, it.Identifier+" "+it.Title)
		}
		return out
	}

	f.mt.InjectError(errors.New("upstream: 503"))
	f.o.buildRelatedIndexOnce(t.Context())
	assert.Nil(t, f.o.relatedIdx.index(), "a first build that cannot list publishes nothing")

	f.mt.InjectError(nil)
	f.build(t)
	good := f.o.relatedIdx.index()
	require.Equal(t, 10, good.Len())
	want := []string{"ENG-2 Add CSV parser", "ENG-3 CSV export for orders is slow"}
	require.Equal(t, want, ids(f.o.RelatedWork(t.Context(), "ENG-1")))

	// A successful poll, then a build whose listing fails.
	f.o.noteRelatedPoll(&trackerPollResult{FetchRan: true, Issues: relatedIssues()})
	f.mt.InjectError(errors.New("upstream: 503"))
	f.o.buildRelatedIndexOnce(t.Context())
	assert.Same(t, good, f.o.relatedIdx.index(), "the last index is kept")
	assert.Equal(t, want, ids(f.o.RelatedWork(t.Context(), "ENG-1")))
	assert.Contains(t, logs.String(), "keeping the last index")
	assert.NotContains(t, logs.String(), "using the polled ones", "no fallback the build does not have")

	f.mt.InjectError(nil)
	f.build(t)
	assert.NotSame(t, good, f.o.relatedIdx.index(), "a build that lists publishes again")
	assert.Equal(t, 10, f.o.relatedIdx.index().Len())
}

// TestRelatedCorpusLogsUnexpectedDiffErrors: a live run's worktree diff
// that fails for a reason other than "no worktree yet" or "no base to diff
// against" (git failed, the diff timed out) is logged with the issue and
// the error, so a missing "also edits" signal can be traced; the two
// expected cases stay quiet.
func TestRelatedCorpusLogsUnexpectedDiffErrors(t *testing.T) {
	root := t.TempDir()
	cfg := automationBaseCfg()
	cfg.Workspace.Root = root
	cfg.Workspace.BaseBranch = "main"
	cfg.Related = relatedOnCfg()
	o := New(cfg, tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil, workspace.NewManager(cfg))
	repo := func(id, branch string) string {
		dir := filepath.Join(root, id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		gitRun(t, dir, "init", "-q", "-b", branch)
		gitRun(t, dir, "config", "user.email", "t@t")
		gitRun(t, dir, "config", "user.name", "t")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), []byte("base\n"), 0o644))
		gitRun(t, dir, "add", ".")
		gitRun(t, dir, "commit", "-q", "-m", "base")
		return dir
	}
	broken := repo("ENG-1", "main")
	// git diff fails on it: "index file smaller than expected".
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git", "index"), []byte("DIRC"), 0o644))
	repo("ENG-2", "trunk") // no base branch to diff against
	state := NewState(cfg)
	for _, id := range []string{"ENG-1", "ENG-2", "ENG-3"} { // ENG-3 has no worktree yet
		state.Running["id-"+id] = &RunEntry{Issue: domain.Issue{ID: "id-" + id, Identifier: id}}
	}
	o.storeSnap(state)

	logs := captureSlog(t)
	c, err := o.relatedCorpus(t.Context(), time.Now())
	require.NoError(t, err)
	assert.Empty(t, c.Diffs)
	out := logs.String()
	assert.Contains(t, out, "could not diff a worktree")
	assert.Contains(t, out, "identifier=ENG-1")
	assert.Contains(t, out, "diff --numstat")
	assert.NotContains(t, out, "identifier=ENG-2", "no base to diff against: nothing to say")
	assert.NotContains(t, out, "identifier=ENG-3", "no worktree yet: nothing to say")
}

// TestRelatedIssueTerminalMatchesDomainPredicate: related work calls an
// issue finished exactly when dispatch and the dashboard do
// (domain.IsTerminalState): both sides trimmed, any case, and a blank
// state never terminal.
func TestRelatedIssueTerminalMatchesDomainPredicate(t *testing.T) {
	for _, c := range []struct {
		state    string
		terminal []string
		want     bool
	}{
		{"Done", []string{"Done "}, true},
		{" Done", []string{"Done"}, true},
		{"done", []string{"Done"}, true},
		{"", []string{"Done", ""}, false},
		{"Todo", []string{"Done"}, false},
	} {
		got := relatedIssue(domain.Issue{Identifier: "ENG-1", State: c.state}, c.terminal).Terminal
		assert.Equal(t, c.want, got, "%q in %q", c.state, c.terminal)
		assert.Equal(t, domain.IsTerminalState(c.state, c.terminal), got, "%q in %q", c.state, c.terminal)
	}
}

// lateFirstListTracker answers its first candidate list read with what it
// read at the start, but only once released, ignoring its context (a read
// the poll watchdog gives up on); later reads answer at once.
type lateFirstListTracker struct {
	*tracker.MemoryTracker
	calls   atomic.Int32
	read    chan struct{}
	release chan struct{}
}

func (l *lateFirstListTracker) FetchCandidateIssues(ctx context.Context) ([]domain.Issue, error) {
	issues, err := l.MemoryTracker.FetchCandidateIssues(ctx)
	if l.calls.Add(1) == 1 {
		close(l.read)
		<-l.release
	}
	return issues, err
}

// TestRelatedPollKeepsTheAcceptedPollsIssues: with no issue listing wired,
// related work keeps the issues of the poll the event loop accepted, never
// those of a poll it dropped as stale (the watchdog released it and a newer
// poll finished first), so dispatch and related work go by the same poll.
func TestRelatedPollKeepsTheAcceptedPollsIssues(t *testing.T) {
	cfg := stallTestCfg()
	cfg.Related = relatedOnCfg()
	at := time.Now().Add(-time.Hour)
	tr := &lateFirstListTracker{read: make(chan struct{}), release: make(chan struct{}),
		MemoryTracker: tracker.NewMemoryTracker([]domain.Issue{
			{ID: "id1", Identifier: "ENG-1", Title: "Export orders as CSV", State: "Todo", UpdatedAt: &at},
			{ID: "id2", Identifier: "ENG-2", Title: "CSV export is slow", State: "Todo", UpdatedAt: &at},
		}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)}
	o := New(cfg, tr, nil, nil)
	o.SetRelatedSources(RelatedSources{}) // a remote tracker: the polls are the corpus
	o.trackerReadBudgetOverride = time.Second
	ctx := t.Context()
	state := NewState(cfg)
	state.DispatchPaused = DispatchPause{Active: true} // the test is about the list, not dispatch
	polled := func() []string {
		var ids []string
		for _, is := range o.relatedIdx.polledIssues() {
			ids = append(ids, is.Identifier)
		}
		return ids
	}

	// Poll A reads ENG-1 and ENG-2, then hangs past its deadline: the
	// watchdog releases it.
	reqA := o.planTrackerPoll(&state, time.Now())
	require.NotNil(t, reqA)
	o.startTrackerPoll(ctx, &state, reqA)
	<-tr.read
	o.reclaimStuckTrackerReads(&state, time.Now().Add(time.Second+trackerReadWatchdogGrace+time.Second))
	require.False(t, state.TrackerPoll.InFlight)

	// ENG-2 is finished meanwhile; poll B reads ENG-1 alone and is accepted.
	tr.SetIssueState("id2", "Done")
	reqB := o.planTrackerPoll(&state, time.Now())
	require.NotNil(t, reqB)
	o.startTrackerPoll(ctx, &state, reqB)
	state = o.applyTrackerPoll(ctx, state, (<-o.events).TrackerPoll, claimsOffLoop)
	require.Equal(t, []string{"ENG-1"}, polled())

	// Poll A answers late: the loop drops it, and so does related work.
	close(tr.release)
	before := state.TrackerPoll.LastFinishedAt
	state = o.applyTrackerPoll(ctx, state, (<-o.events).TrackerPoll, claimsOffLoop)
	require.Equal(t, before, state.TrackerPoll.LastFinishedAt, "the loop dropped the late poll")
	assert.Equal(t, []string{"ENG-1"}, polled(), "related work keeps the accepted poll's issues")
	o.trackerReadsWg.Wait()
}

// TestRelatedFilesFiltersTheCleanedPath: relatedFiles judges a path as the
// index cleans it (related.CleanFile), so a padded lockfile or .itervox path
// (a hand-edited plan file) is left out like a clean one instead of
// reaching the index as one every issue "plans to edit"; a directory keeps
// its trailing slash; a path that leaves the repository is dropped.
func TestRelatedFilesFiltersTheCleanedPath(t *testing.T) {
	got := relatedFiles([]string{" package-lock.json", " .itervox/plan-checks.json", "web/pnpm-lock.yaml ",
		"package-lock.json", ".itervox/handoff/x.md", "./src/a.go", " src/export/ ", "../outside.go", `src\win.go`})
	assert.Equal(t, []string{"src/a.go", "src/export/", "src/win.go"}, got)

	// Two hand-edited plans that both name a padded lockfile share nothing.
	f := newRelatedFixture(t, false)
	f.o.SetRelatedSources(RelatedSources{
		Issues: func(ctx context.Context) ([]domain.Issue, error) {
			return f.mt.FetchIssuesByStates(ctx, append(append([]string{}, f.cfg.Tracker.ActiveStates...), f.cfg.Tracker.TerminalStates...))
		},
		Plans: func() []related.Plan {
			return []related.Plan{
				{Identifier: "ENG-9", Files: []string{" package-lock.json", "src/tls.go"}, UpdatedAt: time.Now()},
				{Identifier: "FIL-A", Files: []string{" package-lock.json", "web/theme.css"}, UpdatedAt: time.Now()},
			}
		},
	})
	f.build(t)
	for _, it := range f.o.RelatedWork(t.Context(), "ENG-9").Items {
		assert.NotEqual(t, related.KindFiles, it.Kind, "%s: %s", it.Identifier, it.Reason)
	}
}
