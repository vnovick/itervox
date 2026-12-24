package linear

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/tracker"
)

// queryIssueLabelContext reads what a label edit needs (#368): the labels
// the issue carries, its team's labels and the workspace labels.
const queryIssueLabelContext = `
query ItervoxIssueLabelContext($id: String!) {
  issue(id: $id) {
    id
    labels(first: 250) { nodes { id name } }
    team { id labels(first: 250) { nodes { id name } } }
  }
  issueLabels(first: 250, filter: {team: {null: true}}) { nodes { id name } }
}`

// mutationIssueEditLabels adds and removes labels by id in one issueUpdate,
// leaving the issue's other labels alone.
const mutationIssueEditLabels = `
mutation ItervoxIssueEditLabels($id: String!, $input: IssueUpdateInput!) {
  issueUpdate(id: $id, input: $input) { success }
}`

var _ tracker.LabelEditor = (*Client)(nil)

// EditIssueLabels implements tracker.LabelEditor (#368). The names resolve
// to label ids, ignoring case: a removed name among the labels the issue
// carries, an added one among its team's and the workspace's labels. An add
// that resolves to nothing fails with *tracker.LabelNotFoundError before
// any write. Labels the issue already has (added) or lacks (removed) are
// left out, and an edit with nothing left makes no write.
func (c *Client) EditIssueLabels(ctx context.Context, issueID string, add, remove []string) error {
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	resp, err := c.graphql(ctx, queryIssueLabelContext, map[string]any{"id": issueID})
	if err != nil {
		return fmt.Errorf("linear_edit_labels: read issue: %w", err)
	}
	data, _ := resp["data"].(map[string]any)
	issue, _ := data["issue"].(map[string]any)
	if issue == nil {
		return fmt.Errorf("linear_edit_labels: issue %q not read: %v", issueID, resp["errors"])
	}
	current, _ := nodesOf(issue, "labels")
	team, _ := issue["team"].(map[string]any)
	teamLabels, _ := nodesOf(team, "labels")
	wsLabels, _ := nodesOf(data, "issueLabels")
	known := slices.Concat(teamLabels, wsLabels)

	var addIDs, removeIDs, missing []string
	for _, name := range add {
		if findByName(current, name) != "" {
			continue // already on the issue
		}
		id := findByName(known, name)
		if id == "" {
			missing = append(missing, strings.TrimSpace(name))
			continue
		}
		if !slices.Contains(addIDs, id) {
			addIDs = append(addIDs, id)
		}
	}
	if len(missing) > 0 {
		return &tracker.LabelNotFoundError{Adapter: "linear", Labels: missing}
	}
	for _, name := range remove {
		if id := findByName(current, name); id != "" && !slices.Contains(removeIDs, id) && !slices.Contains(addIDs, id) {
			removeIDs = append(removeIDs, id)
		}
	}
	if len(addIDs) == 0 && len(removeIDs) == 0 {
		return nil
	}
	input := map[string]any{}
	if len(addIDs) > 0 {
		input["addedLabelIds"] = addIDs
	}
	if len(removeIDs) > 0 {
		input["removedLabelIds"] = removeIDs
	}
	resp, err = c.graphql(ctx, mutationIssueEditLabels, map[string]any{"id": issueID, "input": input})
	if err != nil {
		return fmt.Errorf("linear_edit_labels: issueUpdate: %w", err)
	}
	if !mutationOK(resp, "issueUpdate") {
		return fmt.Errorf("linear_edit_labels: issueUpdate returned non-success: %v", resp)
	}
	return nil
}
