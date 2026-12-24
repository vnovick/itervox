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
			// GitHub answers 404 both for "no parent" and for an issue that
			// is gone, transferred or out of reach: it is no parent only
			// when the issue itself reads as this repository's.
			if _, raw, ierr := c.fetchSingleIssueRaw(ctx, number); ierr != nil {
				return domain.IssueFamily{}, fmt.Errorf("github_issue_family: %s has no readable parent and could not be read itself: %w", identifier, ierr)
			} else if !c.isOwnIssue(raw, number) {
				return domain.IssueFamily{}, fmt.Errorf("github_issue_family: %s answered as another repository's issue", identifier)
			}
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
			if len(fam.Children) > tracker.FamilyMaxChildren {
				return domain.IssueFamily{}, fmt.Errorf("github_issue_family: %s has more than %d sub-issues", parent.Identifier, tracker.FamilyMaxChildren)
			}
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

var _ tracker.BlockerReader = (*Client)(nil)

// maxMergeBlockers bounds the blockers FetchIssueBlockers reads; more is
// an error.
const maxMergeBlockers = 50

// FetchIssueBlockers implements tracker.BlockerReader: the issue is read
// now, its "Blocked by" references are parsed as for BlockedBy, and each
// blocker in this repository is read for its state (any read failing, or
// answering with another repository's issue, is an error). A reference to
// another repository's issue is returned with Origin
// domain.BlockerOriginCrossRepo and no state.
func (c *Client) FetchIssueBlockers(ctx context.Context, identifier string) ([]domain.BlockerRef, error) {
	number := strings.TrimPrefix(strings.TrimSpace(identifier), "#")
	if _, err := strconv.Atoi(number); err != nil || number == "" {
		return nil, fmt.Errorf("github_issue_blockers: %q is not an issue number", identifier)
	}
	_, raw, err := c.fetchSingleIssueRaw(ctx, number)
	if err != nil {
		return nil, fmt.Errorf("github_issue_blockers: read %s: %w", identifier, err)
	}
	if !c.isOwnIssue(raw, number) {
		return nil, fmt.Errorf("github_issue_blockers: %s answered as another repository's issue", identifier)
	}
	refs, cross := extractBlockerRefs(raw)
	if len(refs)+len(cross) > maxMergeBlockers {
		return nil, fmt.Errorf("github_issue_blockers: %s names more than %d blockers", identifier, maxMergeBlockers)
	}
	out := make([]domain.BlockerRef, 0, len(refs)+len(cross))
	for _, r := range refs {
		if r.ID == nil {
			return nil, fmt.Errorf("github_issue_blockers: a blocker of %s has no number", identifier)
		}
		issue, braw, err := c.fetchSingleIssueRaw(ctx, *r.ID)
		if err != nil {
			return nil, fmt.Errorf("github_issue_blockers: read blocker #%s: %w", *r.ID, err)
		}
		if issue == nil || !c.isOwnIssue(braw, *r.ID) {
			return nil, fmt.Errorf("github_issue_blockers: blocker #%s answered as another repository's issue", *r.ID)
		}
		if issue.State != "" {
			st := issue.State
			r.State = &st
		}
		if issue.URL != nil {
			r.URL = issue.URL
		}
		out = append(out, r)
	}
	for _, x := range cross {
		ident := x
		out = append(out, domain.BlockerRef{Identifier: &ident, Origin: domain.BlockerOriginCrossRepo})
	}
	return out, nil
}
