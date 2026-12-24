package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

var _ tracker.FamilyReader = (*Client)(nil)

// FetchIssueFamily implements tracker.FamilyReader with GitHub's
// sub-issues: the issue's parent (GET …/issues/{n}/parent; a 404 is no
// parent) and the parent's sub-issues, page by page. A sub-issue or a
// parent in another repository is named owner/repo#N. A parent with more
// than tracker.FamilyMaxChildren sub-issues is an error.
func (c *Client) FetchIssueFamily(ctx context.Context, identifier string) (domain.IssueFamily, error) {
	number := strings.TrimPrefix(strings.TrimSpace(identifier), "#")
	if _, err := strconv.Atoi(number); err != nil || number == "" {
		return domain.IssueFamily{}, fmt.Errorf("github_issue_family: %q is not an issue number", identifier)
	}
	res, _, err := c.get(ctx, c.issuesURL(number)+"/parent")
	if err != nil {
		var nf *tracker.NotFoundError
		if errors.As(err, &nf) {
			return domain.IssueFamily{}, nil
		}
		return domain.IssueFamily{}, fmt.Errorf("github_issue_family: read the parent of %s: %w", identifier, err)
	}
	raw, _ := res.(map[string]any)
	if raw == nil {
		return domain.IssueFamily{}, errors.New("github_issue_family: unexpected parent shape")
	}
	parent, err := c.familyMember(raw)
	if err != nil {
		return domain.IssueFamily{}, err
	}
	apiURL, _ := raw["url"].(string)
	if !strings.HasPrefix(apiURL, strings.TrimSuffix(c.cfg.Endpoint, "/")+"/repos/") {
		return domain.IssueFamily{}, fmt.Errorf("github_issue_family: the parent of %s has no API address on this endpoint", identifier)
	}
	fam := domain.IssueFamily{Parent: &parent}
	pageSize := 100
	for page := 1; ; page++ {
		if (page-1)*pageSize >= tracker.FamilyMaxChildren {
			return domain.IssueFamily{}, fmt.Errorf("github_issue_family: %s has more than %d sub-issues", parent.Identifier, tracker.FamilyMaxChildren)
		}
		res, _, err := c.get(ctx, fmt.Sprintf("%s/sub_issues?per_page=%d&page=%d", apiURL, pageSize, page))
		if err != nil {
			return domain.IssueFamily{}, fmt.Errorf("github_issue_family: list the sub-issues of %s: %w", parent.Identifier, err)
		}
		items, ok := res.([]any)
		if !ok {
			return domain.IssueFamily{}, errors.New("github_issue_family: unexpected sub-issues shape")
		}
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m == nil {
				return domain.IssueFamily{}, errors.New("github_issue_family: unexpected sub-issue shape")
			}
			child, err := c.familyMember(m)
			if err != nil {
				return domain.IssueFamily{}, err
			}
			fam.Children = append(fam.Children, child)
		}
		if len(items) < pageSize {
			return fam, nil
		}
	}
}

// familyMember names an issue answer: #N in this client's repository,
// owner/repo#N in another.
func (c *Client) familyMember(raw map[string]any) (domain.FamilyMember, error) {
	n, ok := tracker.ToIntVal(raw["number"])
	if !ok {
		return domain.FamilyMember{}, errors.New("github_issue_family: an issue has no number")
	}
	num := strconv.Itoa(n)
	if c.isOwnIssue(raw, num) {
		return domain.FamilyMember{Identifier: "#" + num}, nil
	}
	repoURL, _ := raw["repository_url"].(string)
	_, repo, found := strings.Cut(repoURL, "/repos/")
	if !found || repo == "" {
		return domain.FamilyMember{}, errors.New("github_issue_family: an issue has no repository")
	}
	return domain.FamilyMember{Identifier: strings.TrimSuffix(repo, "/") + "#" + num}, nil
}
