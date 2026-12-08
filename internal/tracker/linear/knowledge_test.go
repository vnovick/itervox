package linear_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/linear"
)

// captureServer answers every request with resp and records the request
// bodies, so a test can assert which query and variables were sent.
func captureServer(t *testing.T, resp map[string]any) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(b, &req)
		seen = append(seen, req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

// TestLinearFetchProjectContextFixture (project brief): the project context
// query is sent once with the slug and bounds, and the fixture decodes into
// the overview (description + content), documents, initiatives and
// milestones with their URLs and revisions.
func TestLinearFetchProjectContextFixture(t *testing.T) {
	srv, seen := captureServer(t, map[string]any{"data": map[string]any{"projects": map[string]any{"nodes": []any{
		map[string]any{
			"id": "p1", "name": "Checkout", "slugId": "checkout-1a2b", "url": "https://linear.app/x/project/checkout-1a2b",
			"description": "Make checkout fast.", "content": "## Why\nCart abandonment is 40%.",
			"updatedAt": "2026-11-01T10:00:00.000Z",
			"documents": map[string]any{"nodes": []any{
				map[string]any{"id": "d1", "title": "PRD", "content": "Goals: one-page checkout.", "url": "https://linear.app/x/document/prd-d1", "updatedAt": "2026-11-02T10:00:00.000Z"},
				map[string]any{"title": "no id: dropped"},
			}},
			"initiatives": map[string]any{"nodes": []any{
				map[string]any{"id": "i1", "name": "Grow revenue", "description": "Q4 focus.", "url": "https://linear.app/x/initiative/i1", "updatedAt": "2026-10-01T10:00:00.000Z"},
			}},
			"projectMilestones": map[string]any{"nodes": []any{
				map[string]any{"id": "m1", "name": "Beta", "description": "Ship to 10% of users.", "updatedAt": "2026-11-03T10:00:00.000Z"},
			}},
		},
	}}}})
	c := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL})
	pc, err := c.FetchProjectContext(context.Background(), "checkout-1a2b")
	require.NoError(t, err)
	require.Len(t, *seen, 1, "one request")
	assert.Equal(t, linear.QueryProjectContext, (*seen)[0]["query"])
	assert.Equal(t, "checkout-1a2b", (*seen)[0]["variables"].(map[string]any)["slug"])

	assert.Equal(t, "Checkout", pc.Name)
	assert.Equal(t, "checkout-1a2b", pc.Slug)
	assert.Equal(t, domain.KnowledgeSourceProject, pc.Project.Kind)
	assert.Equal(t, "Make checkout fast.\n\n## Why\nCart abandonment is 40%.", pc.Project.Body)
	assert.Equal(t, time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), pc.Project.UpdatedAt.UTC())
	require.Len(t, pc.Documents, 1, "a node without an id is dropped")
	assert.Equal(t, "PRD", pc.Documents[0].Title)
	assert.Equal(t, "Goals: one-page checkout.", pc.Documents[0].Body)
	assert.Equal(t, "https://linear.app/x/document/prd-d1", pc.Documents[0].URL)
	require.Len(t, pc.Initiatives, 1)
	assert.Equal(t, "Grow revenue", pc.Initiatives[0].Title)
	require.Len(t, pc.Milestones, 1)
	assert.Equal(t, "Ship to 10% of users.", pc.Milestones[0].Body)
}

// TestLinearFetchProjectContextNotFoundAndErrors: an empty projects list is
// tracker.ErrNotFound; a GraphQL error (e.g. a wrong schema assumption) is
// returned as an error, never as an empty context.
func TestLinearFetchProjectContextNotFoundAndErrors(t *testing.T) {
	srv, _ := captureServer(t, map[string]any{"data": map[string]any{"projects": map[string]any{"nodes": []any{}}}})
	c := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL})
	_, err := c.FetchProjectContext(context.Background(), "nope")
	assert.True(t, errors.Is(err, tracker.ErrNotFound), "%v", err)

	srv2, _ := captureServer(t, map[string]any{"errors": []any{map[string]any{"message": "Cannot query field \"initiatives\""}}})
	c2 := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv2.URL})
	_, err = c2.FetchProjectContext(context.Background(), "checkout")
	require.Error(t, err)
	assert.False(t, errors.Is(err, tracker.ErrNotFound))

	_, err = c2.FetchProjectContext(context.Background(), "")
	assert.True(t, errors.Is(err, tracker.ErrNotFound), "an empty slug costs no request")
}

// TestLinearFetchGoalChainFixture: the goal chain query decodes the
// project slug, the milestone with its description and the parent chain,
// nearest first, cut at tracker.GoalChainMaxDepth.
func TestLinearFetchGoalChainFixture(t *testing.T) {
	deep := map[string]any{"id": "p4", "identifier": "ENG-4", "title": "too deep"}
	srv, seen := captureServer(t, map[string]any{"data": map[string]any{"issue": map[string]any{
		"id":               "i1",
		"project":          map[string]any{"slugId": "checkout-1a2b"},
		"projectMilestone": map[string]any{"id": "m1", "name": "Beta", "description": "Ship to 10%."},
		"parent": map[string]any{"id": "p1", "identifier": "ENG-1", "title": "One-page checkout", "description": "Collapse the steps.", "url": "https://linear.app/x/issue/ENG-1",
			"parent": map[string]any{"id": "p2", "identifier": "ENG-2", "title": "Checkout v2",
				"parent": map[string]any{"id": "p3", "identifier": "ENG-3", "title": "Revenue", "parent": deep}}},
	}}})
	c := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL})
	gc, err := c.FetchGoalChain(context.Background(), "i1")
	require.NoError(t, err)
	assert.Equal(t, linear.QueryIssueGoalChain, (*seen)[0]["query"])
	assert.Equal(t, "checkout-1a2b", gc.ProjectSlug)
	require.NotNil(t, gc.Milestone)
	assert.Equal(t, "Ship to 10%.", gc.Milestone.Description)
	require.Len(t, gc.Parents, tracker.GoalChainMaxDepth)
	assert.Equal(t, []string{"ENG-1", "ENG-2", "ENG-3"}, []string{gc.Parents[0].Identifier, gc.Parents[1].Identifier, gc.Parents[2].Identifier})
	assert.Equal(t, "Collapse the steps.", gc.Parents[0].Description)

	srvNil, _ := captureServer(t, map[string]any{"data": map[string]any{"issue": nil}})
	_, err = linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srvNil.URL}).FetchGoalChain(context.Background(), "gone")
	assert.True(t, errors.Is(err, tracker.ErrNotFound))
}
