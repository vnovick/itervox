package tracker

import (
	"context"
	"errors"

	"github.com/vnovick/itervox/internal/domain"
)

// ErrProjectContextUnsupported is returned by a ProjectContextReader that
// forwards to an adapter which cannot read project context (the tracker
// store over an adapter without it). Callers treat it as "this tracker has
// no project context", never as a failure to report.
var ErrProjectContextUnsupported = errors.New("tracker: project context is not supported by this tracker")

// GoalChainMaxDepth bounds how many parent issues an adapter walks up from
// an issue.
const GoalChainMaxDepth = 3

// ProjectContextReader is an optional interface implemented by tracker
// adapters that can read the "why" behind an issue: its project's overview
// and documents, initiatives and milestones, and the issue's parent chain
// (the project brief). Callers type-assert Tracker to it and fall back to no
// project context when the assertion fails or a method returns
// ErrProjectContextUnsupported. Linear implements it; GitHub and the local
// tracker do not.
//
// Both methods are network reads: call them off the event loop.
type ProjectContextReader interface {
	// FetchProjectContext reads one project's context by slug.
	// tracker.ErrNotFound (wrapped) when the project does not exist.
	FetchProjectContext(ctx context.Context, slug string) (domain.ProjectContext, error)
	// FetchGoalChain reads an issue's project slug, milestone and parent
	// issues (at most GoalChainMaxDepth, nearest first).
	FetchGoalChain(ctx context.Context, issueID string) (domain.GoalChain, error)
}
