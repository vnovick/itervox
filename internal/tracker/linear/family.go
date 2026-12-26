package linear

import (
	"context"
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

var _ tracker.FamilyReader = (*Client)(nil)

// QueryIssueFamily reads an issue's parent and every sub-issue of that
// parent (#398, merge_pr's same_parent), with their branch names.
const QueryIssueFamily = `
query ItervoxIssueFamily($id: String!) {
  issue(id: $id) {
    id
    identifier
    parent {
      identifier
      branchName
      children(first: 250) {
        nodes { identifier branchName }
        pageInfo { hasNextPage }
      }
    }
  }
}`

// FetchIssueFamily implements tracker.FamilyReader: one request. A parent
// with more sub-issues than one page holds is an error, never a partial
// list.
func (c *Client) FetchIssueFamily(ctx context.Context, identifier string) (domain.IssueFamily, error) {
	body, err := c.graphql(ctx, QueryIssueFamily, map[string]any{"id": identifier})
	if err != nil {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: %w", err)
	}
	if _, failed := body["errors"]; failed {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: %w", decodeError(body))
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: %w", decodeError(body))
	}
	raw, ok := data["issue"].(map[string]any)
	if !ok {
		return domain.IssueFamily{}, &tracker.NotFoundError{Adapter: "linear", Identifier: identifier}
	}
	if !strings.EqualFold(str(raw, "identifier"), identifier) {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: asked for %s, got %q", identifier, str(raw, "identifier"))
	}
	parent, ok := raw["parent"].(map[string]any)
	if !ok {
		return domain.IssueFamily{}, nil
	}
	fam := domain.IssueFamily{Parent: familyMember(parent)}
	if fam.Parent.Identifier == "" {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: the parent of %s has no identifier", identifier)
	}
	children, ok := parent["children"].(map[string]any)
	if !ok {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: the sub-issues of %s were not returned", fam.Parent.Identifier)
	}
	if pi, _ := children["pageInfo"].(map[string]any); pi == nil || pi["hasNextPage"] != false {
		return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: %s has more sub-issues than one read returns", fam.Parent.Identifier)
	}
	for _, n := range connNodes(parent, "children") {
		m := familyMember(n)
		if m.Identifier == "" {
			return domain.IssueFamily{}, fmt.Errorf("linear_issue_family: a sub-issue of %s has no identifier", fam.Parent.Identifier)
		}
		fam.Children = append(fam.Children, *m)
	}
	return fam, nil
}

func familyMember(m map[string]any) *domain.FamilyMember {
	fm := &domain.FamilyMember{Identifier: strings.TrimSpace(str(m, "identifier"))}
	if b := strings.TrimSpace(str(m, "branchName")); b != "" {
		fm.BranchName = &b
	}
	return fm
}

var _ tracker.BlockerReader = (*Client)(nil)

// QueryIssueBlockers reads every blocker of an issue (#398, merge_pr's
// blockers_first): the issues that block it ("blocks" inverse relations)
// and its sub-issues (which gate their parent), with their states and
// branch names, and whether either list has another page.
const QueryIssueBlockers = `
query ItervoxIssueBlockers($id: String!) {
  issue(id: $id) {
    id
    identifier
    inverseRelations(first: 250) {
      nodes {
        type
        issue { id identifier url branchName state { name } }
      }
      pageInfo { hasNextPage }
    }
    children(first: 250) {
      nodes { id identifier url branchName state { name } }
      pageInfo { hasNextPage }
    }
  }
}`

// FetchIssueBlockers implements tracker.BlockerReader: one request, read
// with the same rules as an issue's BlockedBy. A list with another page,
// any GraphQL error, or a blocker without a state is an error.
func (c *Client) FetchIssueBlockers(ctx context.Context, identifier string) ([]domain.BlockerRef, error) {
	body, err := c.graphql(ctx, QueryIssueBlockers, map[string]any{"id": identifier})
	if err != nil {
		return nil, fmt.Errorf("linear_issue_blockers: %w", err)
	}
	if _, failed := body["errors"]; failed {
		return nil, fmt.Errorf("linear_issue_blockers: %w", decodeError(body))
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_issue_blockers: %w", decodeError(body))
	}
	raw, ok := data["issue"].(map[string]any)
	if !ok {
		return nil, &tracker.NotFoundError{Adapter: "linear", Identifier: identifier}
	}
	if !strings.EqualFold(str(raw, "identifier"), identifier) {
		return nil, fmt.Errorf("linear_issue_blockers: asked for %s, got %q", identifier, str(raw, "identifier"))
	}
	for _, list := range []string{"inverseRelations", "children"} {
		conn, ok := raw[list].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("linear_issue_blockers: the %s of %s were not returned", list, identifier)
		}
		if pi, _ := conn["pageInfo"].(map[string]any); pi == nil || pi["hasNextPage"] != false {
			return nil, fmt.Errorf("linear_issue_blockers: %s has more %s than one read returns", identifier, list)
		}
	}
	refs := extractBlockers(raw)
	for _, r := range refs {
		if r.Identifier == nil || r.State == nil {
			return nil, fmt.Errorf("linear_issue_blockers: a blocker of %s came without its identifier or state", identifier)
		}
	}
	return refs, nil
}
