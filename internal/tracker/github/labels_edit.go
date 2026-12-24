package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/vnovick/itervox/internal/tracker"
)

var _ tracker.LabelEditor = (*Client)(nil)

// EditIssueLabels implements tracker.LabelEditor (#368) with GitHub's label
// names. GitHub would create a label it does not have when one is added to
// an issue, so each added name is looked up on the repository first and a
// missing one fails with *tracker.LabelNotFoundError before any write. The
// adds go in one POST (adding a label the issue has changes nothing); each
// removed name is a DELETE, where 404 means the issue does not carry it.
// The adds are written before the removes: a failure part-way never leaves
// the issue with neither label.
func (c *Client) EditIssueLabels(ctx context.Context, issueID string, add, remove []string) error {
	if c.owner == "" || c.repo == "" {
		return fmt.Errorf("github_edit_labels: tracker.project_slug must be owner/repo")
	}
	add, remove = trimmedNames(add), trimmedNames(remove)
	var missing []string
	for _, name := range add {
		exists, err := c.labelExists(ctx, name)
		if err != nil {
			return fmt.Errorf("github_edit_labels: look up label %q: %w", name, err)
		}
		if !exists {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return &tracker.LabelNotFoundError{Adapter: "github", Labels: missing}
	}
	if len(add) > 0 {
		u := c.issuesURL(issueID) + "/labels"
		body, err := json.Marshal(map[string][]string{"labels": add})
		if err != nil {
			return fmt.Errorf("github_edit_labels: marshal: %w", err)
		}
		status, err := c.do(ctx, http.MethodPost, u, body)
		if err != nil {
			return fmt.Errorf("github_edit_labels: add: %w", err)
		}
		if status != http.StatusOK {
			return fmt.Errorf("github_edit_labels: add: %w", &tracker.APIStatusError{Adapter: "github", Status: status})
		}
	}
	for _, name := range remove {
		if containsName(add, name) {
			continue
		}
		u := c.issuesURL(issueID) + "/labels/" + url.PathEscape(name)
		status, err := c.do(ctx, http.MethodDelete, u, nil)
		if err != nil {
			return fmt.Errorf("github_edit_labels: remove %q: %w", name, err)
		}
		if status != http.StatusOK && status != http.StatusNoContent && status != http.StatusNotFound {
			return fmt.Errorf("github_edit_labels: remove %q: %w", name, &tracker.APIStatusError{Adapter: "github", Status: status})
		}
	}
	return nil
}

// labelExists reports whether the repository has a label named name
// (GitHub matches label names ignoring case).
func (c *Client) labelExists(ctx context.Context, name string) (bool, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/labels/%s", c.cfg.Endpoint, c.owner, c.repo, url.PathEscape(name))
	status, err := c.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, &tracker.APIStatusError{Adapter: "github", Status: status}
}

// do sends a request (with a JSON body when body is not nil) and returns
// its status, draining the response body.
func (c *Client) do(ctx context.Context, method, u string, body []byte) (int, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := tracker.DoWithRateLimitRetry(ctx, c.httpClient, req, "github", tracker.GitHubRateLimitClassifier)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.snapshotRateLimit(resp)
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func trimmedNames(in []string) []string {
	var out []string
	for _, n := range in {
		if n = strings.TrimSpace(n); n != "" && !containsName(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func containsName(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
