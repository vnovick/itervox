package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

var _ server.MergeStackReader = (*orchestratorAdapter)(nil)

// MergeBlockers implements server.MergeStackReader (agent.merge_pr
// .blockers_first, #398): the issue's blockers as the tracker reports them
// now, each with the branch its worktree uses, whether its state is
// terminal, and the managed pull requests its runs recorded.
func (a *orchestratorAdapter) MergeBlockers(ctx context.Context, identifier string) ([]server.MergeBlocker, error) {
	if a.tr == nil {
		return nil, errors.New("no tracker")
	}
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", identifier, err)
	}
	if issue == nil || !strings.EqualFold(issue.Identifier, identifier) {
		return nil, fmt.Errorf("read %s: the tracker returned another issue", identifier)
	}
	var terminal []string
	var managed []orchestrator.ManagedPR
	if a.orch != nil {
		_, terminal, _ = a.orch.TrackerStatesCfg()
		managed = a.orch.ManagedPRs()
	} else if a.cfg != nil {
		terminal = a.cfg.Tracker.TerminalStates
	}
	return mergeBlockersOf(*issue, terminal, managed), nil
}

// MergeOwnPR implements server.MergeStackReader: the issue's branch, as
// its worktree names it, and the managed pull requests its runs recorded.
func (a *orchestratorAdapter) MergeOwnPR(ctx context.Context, identifier string) (server.MergeOwn, error) {
	if a.tr == nil {
		return server.MergeOwn{}, errors.New("no tracker")
	}
	issue, err := a.tr.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return server.MergeOwn{}, fmt.Errorf("read %s: %w", identifier, err)
	}
	if issue == nil || !strings.EqualFold(issue.Identifier, identifier) {
		return server.MergeOwn{}, fmt.Errorf("read %s: the tracker returned another issue", identifier)
	}
	var managed []orchestrator.ManagedPR
	if a.orch != nil {
		managed = a.orch.ManagedPRs()
	}
	return mergeOwnOf(*issue, managed), nil
}

// mergeOwnOf is MergeOwnPR for an issue the tracker returned.
func mergeOwnOf(issue domain.Issue, managed []orchestrator.ManagedPR) server.MergeOwn {
	own := server.MergeOwn{Branch: workspace.ResolveWorktreeBranch(issue.BranchName, issue.Identifier)}
	for _, pr := range managed {
		if strings.EqualFold(pr.Identifier, issue.Identifier) {
			own.PRURLs = append(own.PRURLs, pr.PRURL)
		}
	}
	return own
}

// mergeBlockersOf is MergeBlockers for an issue the tracker returned.
func mergeBlockersOf(issue domain.Issue, terminal []string, managedPRs []orchestrator.ManagedPR) []server.MergeBlocker {
	managed := map[string][]string{}
	for _, pr := range managedPRs {
		managed[pr.Identifier] = append(managed[pr.Identifier], pr.PRURL)
	}
	out := make([]server.MergeBlocker, 0, len(issue.BlockedBy))
	for _, b := range issue.BlockedBy {
		mb := server.MergeBlocker{}
		if b.Identifier != nil {
			mb.Identifier = strings.TrimSpace(*b.Identifier)
		}
		if mb.Identifier != "" {
			mb.Branch = workspace.ResolveWorktreeBranch(b.BranchName, mb.Identifier)
			mb.PRURLs = managed[mb.Identifier]
		}
		if b.State != nil && strings.TrimSpace(*b.State) != "" {
			mb.StateKnown = true
			mb.Terminal = domain.IsTerminalState(*b.State, terminal)
		}
		out = append(out, mb)
	}
	return out
}

// MergeFamily implements server.MergeStackReader (agent.merge_pr
// .same_parent, #398): the branches of the issue's parent and of the
// parent's other sub-issues, read from the tracker now.
func (a *orchestratorAdapter) MergeFamily(ctx context.Context, identifier string) (server.MergeFamily, error) {
	fr, ok := a.tr.(tracker.FamilyReader)
	if !ok || a.tr == nil {
		return server.MergeFamily{}, tracker.ErrFamilyUnsupported
	}
	fam, err := fr.FetchIssueFamily(ctx, identifier)
	if err != nil {
		return server.MergeFamily{}, err
	}
	if fam.Parent == nil {
		return server.MergeFamily{}, nil
	}
	out := server.MergeFamily{Parent: fam.Parent.Identifier}
	members := append([]domain.FamilyMember{*fam.Parent}, fam.Children...)
	for _, m := range members {
		if m.Identifier == "" || strings.EqualFold(m.Identifier, identifier) {
			continue
		}
		out.Branches = append(out.Branches, workspace.ResolveWorktreeBranch(m.BranchName, m.Identifier))
	}
	return out, nil
}
