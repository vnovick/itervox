package linear_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/linear"
)

// labelFake answers the label edit's two operations and records them. The
// issue carries onIssue; the team has itervox-compatible and itervox-built,
// the workspace "urgent".
func labelFake(t *testing.T, onIssue []any) (*linear.Client, func(name string) []gqlRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []gqlRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req gqlRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		var data map[string]any
		switch {
		case strings.Contains(req.Query, "ItervoxIssueLabelContext"):
			data = map[string]any{
				"issue": map[string]any{"id": "uuid-1", "labels": map[string]any{"nodes": onIssue},
					"team": map[string]any{"id": "team-1", "labels": map[string]any{"nodes": []any{
						map[string]any{"id": "lbl-compat", "name": "itervox-compatible"},
						map[string]any{"id": "lbl-built", "name": "itervox-built"}}}}},
				"issueLabels": map[string]any{"nodes": []any{map[string]any{"id": "lbl-ws", "name": "urgent"}}},
			}
		case strings.Contains(req.Query, "ItervoxIssueEditLabels"):
			data = map[string]any{"issueUpdate": map[string]any{"success": true}}
		default:
			t.Errorf("unexpected query: %s", req.Query)
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
	}))
	t.Cleanup(srv.Close)
	named := func(name string) []gqlRequest {
		mu.Lock()
		defer mu.Unlock()
		var out []gqlRequest
		for _, r := range reqs {
			if strings.Contains(r.Query, name) {
				out = append(out, r)
			}
		}
		return out
	}
	return linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL}), named
}

// TestLinearEditIssueLabels (#368): names resolve to label ids (ignoring
// case) and go in one issueUpdate as addedLabelIds / removedLabelIds; the
// issue's other labels are not sent.
func TestLinearEditIssueLabels(t *testing.T) {
	c, named := labelFake(t, []any{
		map[string]any{"id": "lbl-compat", "name": "itervox-compatible"},
		map[string]any{"id": "lbl-other", "name": "frontend"}})
	require.NoError(t, c.EditIssueLabels(context.Background(), "uuid-1", []string{"Itervox-Built"}, []string{"itervox-compatible"}))
	edits := named("ItervoxIssueEditLabels")
	require.Len(t, edits, 1)
	assert.Equal(t, "uuid-1", edits[0].Variables["id"])
	input := edits[0].Variables["input"].(map[string]any)
	assert.Equal(t, []any{"lbl-built"}, input["addedLabelIds"])
	assert.Equal(t, []any{"lbl-compat"}, input["removedLabelIds"])
	assert.NotContains(t, input, "labelIds", "never replaces the whole label set")
}

// TestLinearEditIssueLabelsIdempotent: labels already swapped make no write.
func TestLinearEditIssueLabelsIdempotent(t *testing.T) {
	c, named := labelFake(t, []any{map[string]any{"id": "lbl-built", "name": "itervox-built"}})
	require.NoError(t, c.EditIssueLabels(context.Background(), "uuid-1", []string{"itervox-built"}, []string{"itervox-compatible"}))
	assert.Empty(t, named("ItervoxIssueEditLabels"))
}

// TestLinearEditIssueLabelsMissingLabel: an added label the team and
// workspace lack fails before any write (labels are never created, and
// the remove does not land alone).
func TestLinearEditIssueLabelsMissingLabel(t *testing.T) {
	c, named := labelFake(t, []any{map[string]any{"id": "lbl-compat", "name": "itervox-compatible"}})
	err := c.EditIssueLabels(context.Background(), "uuid-1", []string{"nope"}, []string{"itervox-compatible"})
	var nf *tracker.LabelNotFoundError
	require.True(t, errors.As(err, &nf), "got %v", err)
	assert.Equal(t, []string{"nope"}, nf.Labels)
	assert.Empty(t, named("ItervoxIssueEditLabels"))
}
