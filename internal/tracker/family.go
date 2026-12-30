package tracker

import (
	"context"
	"errors"

	"github.com/vnovick/itervox/internal/domain"
)

// ErrFamilyUnsupported is returned by a FamilyReader that forwards to an
// adapter which cannot read parent issues.
var ErrFamilyUnsupported = errors.New("tracker: this tracker cannot read parent issues")

// FamilyMaxChildren bounds the sub-issues an adapter reads for one parent;
// a parent with more is an error, never a partial list.
const FamilyMaxChildren = 250

// FamilyReader is an optional interface implemented by tracker adapters
// that can read an issue's parent and the parent's sub-issues (#398:
// merge_pr's agent.merge_pr.same_parent). Linear, GitHub and the local
// tracker (an issue file's parent) implement it.
//
// FetchIssueFamily is a network read: call it off the event loop. It
// reads the tracker now (never a cached copy) and returns every
// sub-issue of the parent or an error: a caller deciding a merge must
// not be handed part of the list.
type FamilyReader interface {
	FetchIssueFamily(ctx context.Context, identifier string) (domain.IssueFamily, error)
}

// ErrBlockersUnsupported is returned by a BlockerReader that forwards to
// an adapter which cannot read an issue's blockers completely.
var ErrBlockersUnsupported = errors.New("tracker: this tracker cannot read an issue's complete blocker list")

// BlockerReader is an optional interface implemented by tracker adapters
// that can read an issue's blockers completely, for a decision that must
// not rest on a partial list (#398: merge_pr's
// agent.merge_pr.blockers_first). Unlike the blockers on a fetched issue,
// whose relation lists may be cut at a page, FetchIssueBlockers returns
// every blocker with its state or an error: a relation list with more
// pages, any error in the answer, or a blocker whose state could not be
// read. A blocker the adapter can name but not read (GitHub: one in
// another repository) is returned with Origin domain.BlockerOriginCrossRepo
// and no state.
//
// It reads the tracker now (never a cached copy): call it off the event
// loop.
type BlockerReader interface {
	FetchIssueBlockers(ctx context.Context, identifier string) ([]domain.BlockerRef, error)
}
