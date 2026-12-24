package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
// read of the issue, each with the branch its worktree uses (the
// tracker's branch name, else itervox/<identifier>), whether it is
// terminal, and its managed pull requests.
func TestAdapterMergeBlockers(t *testing.T) {
	issue := domain.Issue{ID: "3", Identifier: "ENG-3", Title: "layer 3", State: "Todo", BlockedBy: []domain.BlockerRef{
		{Identifier: sp("ENG-2"), State: sp("In Review"), BranchName: sp("eng-2-layer")},
		{Identifier: sp("ENG-1"), State: sp("Done")},
		{State: sp("Todo")},
		{Identifier: sp("ENG-9")},
	}}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, []string{"Todo"}, []string{"Done"})
	cfg := &config.Config{Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}}}
	a := &orchestratorAdapter{cfg: cfg, tr: mt}
	got, err := a.MergeBlockers(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, []server.MergeBlocker{
		{Identifier: "ENG-2", Branch: "eng-2-layer", StateKnown: true},
		{Identifier: "ENG-1", Branch: "itervox/eng-1", StateKnown: true, Terminal: true},
		{StateKnown: true},
		{Identifier: "ENG-9", Branch: "itervox/eng-9"},
	}, got)

	_, err = a.MergeBlockers(context.Background(), "ENG-404")
	assert.Error(t, err, "an issue the tracker cannot read is an error")
	_, err = (&orchestratorAdapter{cfg: cfg, tr: otherIssueTracker{mt}}).MergeBlockers(context.Background(), "ENG-3")
	assert.Error(t, err, "an answer about another issue is no answer")
	_, err = (&orchestratorAdapter{}).MergeBlockers(context.Background(), "ENG-3")
	assert.Error(t, err)

	own, err := a.MergeOwnPR(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, server.MergeOwn{Branch: "itervox/eng-3"}, own)
	_, err = (&orchestratorAdapter{cfg: cfg, tr: otherIssueTracker{mt}}).MergeOwnPR(context.Background(), "ENG-3")
	assert.Error(t, err)
	_, err = a.MergeOwnPR(context.Background(), "ENG-404")
	assert.Error(t, err)

	withPRs := mergeBlockersOf(issue, []string{"Done"}, []orchestrator.ManagedPR{
		{PRURL: "https://github.com/o/r/pull/12", Identifier: "ENG-2"},
		{PRURL: "https://github.com/o/r/pull/99", Identifier: "ENG-3"},
	})
	assert.Equal(t, []string{"https://github.com/o/r/pull/12"}, withPRs[0].PRURLs)
	assert.Empty(t, withPRs[1].PRURLs)
	assert.Equal(t, server.MergeOwn{Branch: "itervox/eng-3", PRURLs: []string{"https://github.com/o/r/pull/99"}},
		mergeOwnOf(issue, []orchestrator.ManagedPR{{PRURL: "https://github.com/o/r/pull/12", Identifier: "ENG-2"},
			{PRURL: "https://github.com/o/r/pull/99", Identifier: "ENG-3"}}))
}

// otherIssueTracker answers every by-identifier read with another issue.
type otherIssueTracker struct{ *tracker.MemoryTracker }

func (otherIssueTracker) FetchIssueByIdentifier(context.Context, string) (*domain.Issue, error) {
	return &domain.Issue{ID: "9", Identifier: "ENG-9"}, nil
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
