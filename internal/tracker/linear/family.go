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
