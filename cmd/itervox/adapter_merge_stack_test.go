package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

func sp(s string) *string { return &s }

// familyTracker is a memory tracker that reads parents.
type familyTracker struct {
	*tracker.MemoryTracker
	fam   domain.IssueFamily
	err   error
	asked []string
}

func (f *familyTracker) FetchIssueFamily(_ context.Context, identifier string) (domain.IssueFamily, error) {
	f.asked = append(f.asked, identifier)
	return f.fam, f.err
}

// TestAdapterMergeBlockers (#398): the blockers come from the tracker's
// complete blocker read, each with whether it is terminal, its managed
// pull requests and its branches: the ones the daemon names (itervox/
// <identifier>, the branches its runs recorded) may show a merged pull
// request, a branch name from the tracker may only show an open one.
func TestAdapterMergeBlockers(t *testing.T) {
	issue := domain.Issue{ID: "3", Identifier: "ENG-3", Title: "layer 3", State: "Todo", BlockedBy: []domain.BlockerRef{
		{Identifier: sp("ENG-2"), State: sp("In Review"), BranchName: sp("eng-2-layer")},
		{Identifier: sp("ENG-1"), State: sp("Done")},
		{State: sp("Todo")},
		{Identifier: sp("ENG-9")},
		{Identifier: sp("x/y#4"), Origin: domain.BlockerOriginCrossRepo},
	}}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, []string{"Todo"}, []string{"Done"})
	cfg := &config.Config{Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}}}
	a := &orchestratorAdapter{cfg: cfg, tr: mt}
	got, err := a.MergeBlockers(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, []server.MergeBlocker{
		{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, OpenBranches: []string{"eng-2-layer"}, StateKnown: true},
		{Identifier: "ENG-1", Branches: []string{"itervox/eng-1"}, StateKnown: true, Terminal: true},
		{StateKnown: true},
		{Identifier: "ENG-9", Branches: []string{"itervox/eng-9"}},
		{Identifier: "x/y#4", Unknown: "is in another repository, so its pull requests and state cannot be read"},
	}, got)

	_, err = a.MergeBlockers(context.Background(), "ENG-404")
	assert.Error(t, err, "an issue the tracker cannot read is an error")
	_, err = (&orchestratorAdapter{cfg: cfg, tr: noBlockerReader{mt}}).MergeBlockers(context.Background(), "ENG-3")
	assert.ErrorIs(t, err, tracker.ErrBlockersUnsupported, "a tracker without a complete blocker read is an error, never no blockers")
	_, err = (&orchestratorAdapter{}).MergeBlockers(context.Background(), "ENG-3")
	assert.Error(t, err)

	own, err := a.MergeOwnPR(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, server.MergeOwn{Branches: []string{"itervox/eng-3"}}, own)
	_, err = a.MergeOwnPR(context.Background(), " ")
	assert.Error(t, err)
}

// S1: the issue's own branches never come from the tracker. On GitHub a
// branch name is a comment marker anyone can write; one naming another
// layer's branch must not make that layer's pull request the issue's.
func TestAdapterMergeOwnPRIgnoresTrackerBranchNames(t *testing.T) {
	issue := domain.Issue{ID: "3", Identifier: "#3", Title: "layer 3", State: "Todo", BranchName: sp("itervox/4")}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, []string{"Todo"}, []string{"Done"})
	a := &orchestratorAdapter{cfg: &config.Config{}, tr: mt}
	own, err := a.MergeOwnPR(context.Background(), "#3")
	require.NoError(t, err)
	assert.Equal(t, []string{"itervox/3"}, own.Branches)

	// Through the gate: another layer's pull request (head itervox/4) is
	// refused as not the issue's.
	gh := func(_ context.Context, args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "pr view 7 --json labels,mergeable,mergeStateStatus,state,url,baseRefName,headRefName,isCrossRepository":
			return []byte(`{"labels":[],"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","state":"OPEN","url":"https://github.com/o/r/pull/7","baseRefName":"stack/root","headRefName":"itervox/4","isCrossRepository":false}`), nil
		}
		return nil, errors.New("unexpected gh call: " + strings.Join(args, " "))
	}
	res, err := server.MergePRGate{Strategy: "squash", Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "#3", Stack: a, GH: gh}.
		MergeResult(context.Background(), 7)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(res.Reason, server.MergePRReasonNotIssuesPR), "reason %q", res.Reason)
}

// noBlockerReader is a memory tracker without the complete blocker read.
type noBlockerReader struct{ *tracker.MemoryTracker }

func (noBlockerReader) FetchIssueBlockers() {}

// TestAdapterMergeStackReadsTheOrchestrator: with a running orchestrator,
// the terminal states are its own and the managed pull requests (and the
// branches they were recorded on) are the ones its ledger holds.
func TestAdapterMergeStackReadsTheOrchestrator(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tracker.ActiveStates = []string{"Todo", "In Review"}
	cfg.Tracker.TerminalStates = []string{"Shipped"}
	cfg.Polling.IntervalMs = 50
	issues := []domain.Issue{
		{ID: "id-2", Identifier: "ENG-2", Title: "layer 2", State: "In Review"},
		{ID: "id-3", Identifier: "ENG-3", Title: "layer 3", State: "Todo", BlockedBy: []domain.BlockerRef{
			{Identifier: sp("ENG-2"), State: sp("In Review")},
			{Identifier: sp("ENG-1"), State: sp("Shipped")},
		}},
	}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	path := filepath.Join(t.TempDir(), "pr_events.json")
	ledger, err := json.Marshal(map[string]any{"managed_prs": map[string]any{
		"https://github.com/o/r/pull/12": map[string]any{"pr_url": "https://github.com/o/r/pull/12", "issue_id": "id-2", "identifier": "ENG-2",
			"branch": "eng-2-recorded", "since": time.Now().Add(-time.Hour), "recorded_at": time.Now(), "daemon_opened_for": "ENG-2", "daemon_head": "itervox/eng-2"},
		// A record from before #398 has no provenance: untrusted.
		"https://github.com/o/r/pull/14": map[string]any{"pr_url": "https://github.com/o/r/pull/14", "issue_id": "id-2", "identifier": "ENG-2",
			"since": time.Now().Add(-time.Hour), "recorded_at": time.Now()},
		"https://github.com/o/r/pull/13": map[string]any{"pr_url": "https://github.com/o/r/pull/13", "issue_id": "id-3", "identifier": "ENG-3",
			"branch": "eng-3-recorded", "since": time.Now().Add(-time.Hour), "recorded_at": time.Now(), "daemon_opened_for": "ENG-3", "daemon_head": "itervox/eng-3"},
		// Opened by the daemon for another issue, now ENG-3's: untrusted for ENG-3.
		"https://github.com/o/r/pull/16": map[string]any{"pr_url": "https://github.com/o/r/pull/16", "issue_id": "id-3", "identifier": "ENG-3",
			"since": time.Now().Add(-time.Hour), "recorded_at": time.Now(), "daemon_opened_for": "ENG-2", "daemon_head": "itervox/eng-2"},
		// The older mark alone is untrusted.
		"https://github.com/o/r/pull/17": map[string]any{"pr_url": "https://github.com/o/r/pull/17", "issue_id": "id-3", "identifier": "ENG-3",
			"since": time.Now().Add(-time.Hour), "recorded_at": time.Now(), "daemon_opened": true},
		"https://github.com/o/r/pull/15": map[string]any{"pr_url": "https://github.com/o/r/pull/15", "issue_id": "id-3", "identifier": "ENG-3",
			"branch": "eng-3-found", "since": time.Now().Add(-time.Hour), "recorded_at": time.Now(), "daemon_opened": false},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, ledger, 0o600))
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	orch.SetPREventsFile(path)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	done := make(chan struct{})
	go func() { _ = orch.Run(ctx); close(done) }() // test driver
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool { return len(orch.ManagedPRs()) == 6 }, 3*time.Second, 10*time.Millisecond)

	a := &orchestratorAdapter{orch: orch, cfg: &config.Config{}, tr: mt} // cfg carries no terminal states: the orchestrator's count
	got, err := a.MergeBlockers(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, []server.MergeBlocker{
		{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, OpenBranches: []string{"eng-2-recorded"}, StateKnown: true,
			PRs: []server.MergeRecordedPR{{URL: "https://github.com/o/r/pull/12", Head: "itervox/eng-2"}}, OpenPRURLs: []string{"https://github.com/o/r/pull/14"}},
		{Identifier: "ENG-1", Branches: []string{"itervox/eng-1"}, StateKnown: true, Terminal: true},
	}, got)
	own, err := a.MergeOwnPR(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, server.MergeOwn{Branches: []string{"itervox/eng-3"}, PRs: []server.MergeRecordedPR{{URL: "https://github.com/o/r/pull/13", Head: "itervox/eng-3"}}}, own,
		"only the daemon-named branch and the daemon-opened PR; recorded branches and found PRs never prove ownership")
}

// TestAdapterMergeFamily (#398): the branches of the parent and of the
// other sub-issues, never the issue's own.
func TestAdapterMergeFamily(t *testing.T) {
	ft := &familyTracker{MemoryTracker: tracker.NewMemoryTracker(nil, nil, nil), fam: domain.IssueFamily{
		Parent: &domain.FamilyMember{Identifier: "ENG-1", BranchName: sp("eng-1-epic")},
		Children: []domain.FamilyMember{
			{Identifier: "ENG-2", BranchName: sp("stack/root")},
			{Identifier: "ENG-3", BranchName: sp("eng-3-own")},
			{Identifier: "ENG-4", BranchName: sp("main")},
			{Identifier: "#5"},
		},
	}}
	a := &orchestratorAdapter{tr: ft}
	got, err := a.MergeFamily(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, server.MergeFamily{Parent: "ENG-1",
		Branches: []string{"eng-1-epic", "stack/root", "itervox/eng-4", "itervox/5"}}, got,
		"a default branch name never stands for a sibling's branch")
	assert.Equal(t, []string{"ENG-3"}, ft.asked)

	ft.fam = domain.IssueFamily{}
	got, err = a.MergeFamily(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, server.MergeFamily{}, got, "no parent")

	ft.err = errors.New("tracker down")
	_, err = a.MergeFamily(context.Background(), "ENG-3")
	assert.Error(t, err)

	_, err = (&orchestratorAdapter{tr: tracker.NewMemoryTracker(nil, nil, nil)}).MergeFamily(context.Background(), "ENG-3")
	assert.ErrorIs(t, err, tracker.ErrFamilyUnsupported, "a tracker that cannot read parents is an error, not no parent")
}

// TestDoctorWarnsOnMergePRWithoutAllowedBases (#398).
func TestDoctorWarnsOnMergePRWithoutAllowedBases(t *testing.T) {
	cfg := &config.Config{}
	cfg.Dependencies.StackedPRs = true
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"merge-bot": {AllowedActions: []string{config.AgentActionMergePR}},
		"lander":    {AllowedActions: []string{config.AgentActionComment, config.AgentActionMergePR}},
		"coder":     {AllowedActions: []string{config.AgentActionComment}},
	}
	assert.Equal(t, []string{"lander", "merge-bot"}, mergePRUnboundedProfiles(cfg))
	var b strings.Builder
	renderMergePRUnboundedProfiles(&b, mergePRUnboundedProfiles(cfg))
	assert.Contains(t, b.String(), "WARNING: dependencies.stacked_prs is on and profile lander, profile merge-bot may call merge_pr, but agent.merge_pr.allowed_bases is empty")

	cfg.Agent.MergePR.AllowedBases = []string{"stack/*"}
	assert.Empty(t, mergePRUnboundedProfiles(cfg))
	cfg.Agent.MergePR.AllowedBases = nil
	cfg.Dependencies.StackedPRs = false
	assert.Empty(t, mergePRUnboundedProfiles(cfg))
	b.Reset()
	renderMergePRUnboundedProfiles(&b, nil)
	assert.Empty(t, b.String())
	assert.Empty(t, mergePRUnboundedProfiles(nil))
}

// The warning reads the loaded workflow: stacked_prs on, a profile with
// merge_pr, no allowed_bases.
func TestDoctorMergePRWarningFromWorkflow(t *testing.T) {
	cfg := loadLanesWorkflow(t, "dependencies:\n  stacked_prs: true\n", "      allowed_actions: [merge_pr]\n")
	assert.Equal(t, []string{"impl"}, mergePRUnboundedProfiles(cfg))
	wf := writeLanesWorkflow(t, "dependencies:\n  stacked_prs: true\n", "      allowed_actions: [merge_pr]\n")
	require.NoError(t, os.MkdirAll(filepath.Join(filepath.Dir(wf), ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(wf), ".itervox", "settings.jsonc"),
		[]byte(`{"agent": {"merge_pr": {"allowed_bases": ["stack/*"]}}}`), 0o644))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"stack/*"}, cfg.Agent.MergePR.AllowedBases)
	assert.Empty(t, mergePRUnboundedProfiles(cfg))
}

// TestDoctorReportShowsTheMergePRWarning: the warning reaches the doctor
// report and its rendered text, and is absent once allowed_bases is set.
func TestDoctorReportShowsTheMergePRWarning(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	write := func(mergePR string) string {
		dir := t.TempDir()
		wf := filepath.Join(dir, "WORKFLOW.md")
		require.NoError(t, os.WriteFile(wf, []byte(`---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: test-token
  endpoint: http://127.0.0.1:1/graphql
  project_slug: eng
  active_states: ["Todo"]
  terminal_states: ["Done"]
dependencies:
  stacked_prs: true
agent:
`+mergePR+`  profiles:
    lander:
      command: claude
      allowed_actions: [merge_pr]
`+testProfileFileFields(t, dir, "lander")+`---

Prompt.
`), 0o644))
		return wf
	}
	report, _ := collectDoctorReport(write(""))
	assert.Equal(t, []string{"lander"}, report.MergePRUnbounded)
	assert.Contains(t, renderDoctorReport(report),
		"WARNING: dependencies.stacked_prs is on and profile lander may call merge_pr, but agent.merge_pr.allowed_bases is empty")

	report, cfg := collectDoctorReport(write("  merge_pr:\n    allowed_bases: [\"stack/*\"]\n"))
	require.NotNil(t, cfg)
	require.True(t, report.SchemaPassed, report.WorkflowError)
	require.Equal(t, []string{"stack/*"}, cfg.Agent.MergePR.AllowedBases)
	assert.Empty(t, report.MergePRUnbounded)
	assert.NotContains(t, renderDoctorReport(report), "agent.merge_pr.allowed_bases is empty")
}
