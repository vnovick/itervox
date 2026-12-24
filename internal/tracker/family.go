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
// merge_pr's agent.merge_pr.same_parent). Linear and GitHub implement it;
// a local issue has no parent.
//
// FetchIssueFamily is a network read: call it off the event loop. It
// reads the tracker now (never a cached copy) and returns every
// sub-issue of the parent or an error: a caller deciding a merge must
// not be handed part of the list.
type FamilyReader interface {
	FetchIssueFamily(ctx context.Context, identifier string) (domain.IssueFamily, error)
}
