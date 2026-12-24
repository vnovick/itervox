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

// MergeOwnPR implements server.MergeStackReader: the branches the daemon
// itself names for the issue (itervox/<identifier> and the branches its
// runs recorded) and the pull requests its runs recorded. A branch name
// from the tracker is never used: on GitHub it comes from a comment
// marker anyone can write.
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

// daemonBranches are the branches the daemon names for identifier: its
// deterministic worktree branch and the branches its runs recorded with a
// managed pull request.
func daemonBranches(identifier string, managed []orchestrator.ManagedPR) []string {
	out := []string{workspace.ResolveWorktreeBranch(nil, identifier)}
	for _, pr := range managed {
		if strings.EqualFold(pr.Identifier, identifier) && pr.Branch != "" && !slices.Contains(out, pr.Branch) {
			out = append(out, pr.Branch)
		}
	}
	return out
}

// managedURLs are the managed pull requests recorded for identifier.
func managedURLs(identifier string, managed []orchestrator.ManagedPR) []string {
	var out []string
	for _, pr := range managed {
		if strings.EqualFold(pr.Identifier, identifier) {
			out = append(out, pr.PRURL)
		}
	}
	return out
}

// mergeOwnOf is MergeOwnPR for identifier.
func mergeOwnOf(identifier string, managed []orchestrator.ManagedPR) server.MergeOwn {
	return server.MergeOwn{Branches: daemonBranches(identifier, managed), PRURLs: managedURLs(identifier, managed)}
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
			mb.Branches = daemonBranches(mb.Identifier, managed)
			if tb := workspace.ResolveWorktreeBranch(b.BranchName, mb.Identifier); !slices.Contains(mb.Branches, tb) {
				mb.OpenBranches = []string{tb}
			}
			mb.PRURLs = managedURLs(mb.Identifier, managed)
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
