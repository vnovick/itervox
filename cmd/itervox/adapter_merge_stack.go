package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/workspace"
)

var _ server.MergeStackReader = (*orchestratorAdapter)(nil)

// MergeBlockers implements server.MergeStackReader (agent.merge_pr
// .blockers_first, #398): the issue's blockers from the tracker's complete
// blocker read (tracker.BlockerReader; a tracker without one is an
// error, never "no blockers"), each with whether its state is terminal,
// the managed pull requests its runs recorded, and its branches.
func (a *orchestratorAdapter) MergeBlockers(ctx context.Context, identifier string) ([]server.MergeBlocker, error) {
	br, ok := a.tr.(tracker.BlockerReader)
	if !ok || a.tr == nil {
		return nil, tracker.ErrBlockersUnsupported
	}
	refs, err := br.FetchIssueBlockers(ctx, identifier)
	if err != nil {
		return nil, fmt.Errorf("read the blockers of %s: %w", identifier, err)
	}
	var terminal []string
	var managed []orchestrator.ManagedPR
	if a.orch != nil {
		_, terminal, _ = a.orch.TrackerStatesCfg()
		managed = a.orch.ManagedPRs()
	} else if a.cfg != nil {
		terminal = a.cfg.Tracker.TerminalStates
	}
	return mergeBlockersOf(refs, terminal, managed), nil
}

// MergeOwnPR implements server.MergeStackReader: the branch the daemon
// itself names for the issue (itervox/<identifier>) and the pull requests
// the daemon itself opened for it (ManagedPR.DaemonOpened). A branch name
// from the tracker, a recorded branch, or a pull request merely found in
// agent output or issue text is never used: each can come from a comment
// or an agent.
func (a *orchestratorAdapter) MergeOwnPR(_ context.Context, identifier string) (server.MergeOwn, error) {
	if strings.TrimSpace(identifier) == "" {
		return server.MergeOwn{}, errors.New("no issue named")
	}
	var managed []orchestrator.ManagedPR
	if a.orch != nil {
		managed = a.orch.ManagedPRs()
	}
	return mergeOwnOf(identifier, managed), nil
}

// recordedBranches are the branches identifier's runs recorded with a
// managed pull request, other than its daemon-named one: they may name
// any branch (a PR found in the issue's text), so they only ever refuse.
func recordedBranches(identifier string, managed []orchestrator.ManagedPR) []string {
	own := workspace.ResolveWorktreeBranch(nil, identifier)
	var out []string
	for _, pr := range managed {
		if strings.EqualFold(pr.Identifier, identifier) && pr.Branch != "" && pr.Branch != own && !slices.Contains(out, pr.Branch) {
			out = append(out, pr.Branch)
		}
	}
	return out
}

// managedURLs are the managed pull requests recorded for identifier: the
// ones a run of identifier itself opened on its daemon-derived head (with
// that head), and the others (found in agent output or issue text, opened
// for another issue, or recorded before #398).
func managedURLs(identifier string, managed []orchestrator.ManagedPR) (daemonOpened []server.MergeRecordedPR, others []string) {
	for _, pr := range managed {
		if !strings.EqualFold(pr.Identifier, identifier) {
			continue
		}
		if strings.EqualFold(pr.DaemonOpenedFor, identifier) && pr.DaemonHead != "" {
			daemonOpened = append(daemonOpened, server.MergeRecordedPR{URL: pr.PRURL, Head: pr.DaemonHead})
		} else {
			others = append(others, pr.PRURL)
		}
	}
	return daemonOpened, others
}

// mergeOwnOf is MergeOwnPR for identifier.
func mergeOwnOf(identifier string, managed []orchestrator.ManagedPR) server.MergeOwn {
	opened, _ := managedURLs(identifier, managed)
	return server.MergeOwn{Branches: []string{workspace.ResolveWorktreeBranch(nil, identifier)}, PRs: opened}
}

// mergeBlockersOf is MergeBlockers for the blockers the tracker read.
func mergeBlockersOf(refs []domain.BlockerRef, terminal []string, managed []orchestrator.ManagedPR) []server.MergeBlocker {
	out := make([]server.MergeBlocker, 0, len(refs))
	for _, b := range refs {
		mb := server.MergeBlocker{}
		if b.Identifier != nil {
			mb.Identifier = strings.TrimSpace(*b.Identifier)
		}
		if b.Origin == domain.BlockerOriginCrossRepo {
			mb.Unknown = "is in another repository, so its pull requests and state cannot be read"
		}
		if mb.Identifier != "" && mb.Unknown == "" {
			mb.Branches = []string{workspace.ResolveWorktreeBranch(nil, mb.Identifier)}
			for _, br := range append([]string{workspace.ResolveWorktreeBranch(b.BranchName, mb.Identifier)}, recordedBranches(mb.Identifier, managed)...) {
				if !slices.Contains(mb.Branches, br) && !slices.Contains(mb.OpenBranches, br) {
					mb.OpenBranches = append(mb.OpenBranches, br)
				}
			}
			mb.PRs, mb.OpenPRURLs = managedURLs(mb.Identifier, managed)
		}
		if mb.Unknown == "" && b.State != nil && strings.TrimSpace(*b.State) != "" {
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
