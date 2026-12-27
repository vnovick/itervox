package local

import (
	"context"
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

var _ tracker.FamilyReader = (*Tracker)(nil)

// FetchIssueFamily implements tracker.FamilyReader (#398: merge_pr's
// agent.merge_pr.same_parent): the issue's parent (its `parent:`) and every
// issue whose parent is that parent, the issue itself among them, read from
// the files now. It never hands out part of a family: an issue or parent
// whose file is missing or does not parse, any issue file in the folder that
// does not parse now (it might name the parent), an issue that is its own
// parent, and more than tracker.FamilyMaxChildren sub-issues are errors.
func (t *Tracker) FetchIssueFamily(_ context.Context, identifier string) (domain.IssueFamily, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.refreshLocked(); err != nil {
		return domain.IssueFamily{}, err
	}
	ident, e := t.lookupLocked(identifier)
	if e == nil || !e.good {
		return domain.IssueFamily{}, &tracker.NotFoundError{Adapter: "local", Identifier: identifier}
	}
	for _, other := range t.entries {
		if other.problem != "" {
			return domain.IssueFamily{}, fmt.Errorf("local tracker: %s does not parse (%s), so the sub-issues of %s cannot all be read",
				other.path, other.problem, ident)
		}
	}
	if e.file.Parent == "" {
		return domain.IssueFamily{}, nil
	}
	parentID, pe := t.lookupLocked(e.file.Parent)
	if pe == nil || !pe.good {
		return domain.IssueFamily{}, fmt.Errorf("local tracker: %s's parent %s has no issue file", ident, e.file.Parent)
	}
	if parentID == ident {
		return domain.IssueFamily{}, fmt.Errorf("local tracker: %s is its own parent", ident)
	}
	fam := domain.IssueFamily{Parent: familyMember(parentID, pe)}
	for _, id := range t.sortedIdentifiersLocked(func(id, _ string) bool {
		return strings.EqualFold(t.entries[id].file.Parent, parentID)
	}) {
		if len(fam.Children) == tracker.FamilyMaxChildren {
			return domain.IssueFamily{}, fmt.Errorf("local tracker: %s has more than %d sub-issues", parentID, tracker.FamilyMaxChildren)
		}
		fam.Children = append(fam.Children, *familyMember(id, t.entries[id]))
	}
	return fam, nil
}

// lookupLocked resolves an identifier a file names (a parent, a blocker) to
// its issue file, ignoring case (identifiers are written as ITX-2 or itx-2,
// and macOS and Windows file names ignore case too): the identifier as the
// file is named, and its entry; nil when no file has it. Caller holds mu.
func (t *Tracker) lookupLocked(identifier string) (string, *entry) {
	identifier = strings.TrimSpace(identifier)
	if e := t.entries[identifier]; e != nil {
		return identifier, e
	}
	for id, e := range t.entries {
		if strings.EqualFold(id, identifier) {
			return id, e
		}
	}
	return identifier, nil
}

func familyMember(ident string, e *entry) *domain.FamilyMember {
	m := &domain.FamilyMember{Identifier: ident}
	if b := strings.TrimSpace(e.file.Branch); b != "" {
		m.BranchName = &b
	}
	return m
}
