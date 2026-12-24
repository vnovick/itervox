package linear_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker/linear"
)

func familyAnswer(parent any) map[string]any {
	return map[string]any{"data": map[string]any{"issue": map[string]any{"id": "u3", "identifier": "ENG-3", "parent": parent}}}
}

// TestLinearFetchIssueFamily (#398): one query by identifier; the parent
// and every sub-issue with their branch names.
func TestLinearFetchIssueFamily(t *testing.T) {
	srv, seen := captureServer(t, familyAnswer(map[string]any{
		"identifier": "ENG-1", "branchName": "eng-1-epic",
		"children": map[string]any{
			"nodes":    []any{map[string]any{"identifier": "ENG-2", "branchName": "stack/root"}, map[string]any{"identifier": "ENG-3", "branchName": ""}},
			"pageInfo": map[string]any{"hasNextPage": false},
		},
	}))
	c := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL})
	fam, err := c.FetchIssueFamily(context.Background(), "ENG-3")
	require.NoError(t, err)
	require.Len(t, *seen, 1)
	assert.Equal(t, linear.QueryIssueFamily, (*seen)[0]["query"])
	assert.Equal(t, map[string]any{"id": "ENG-3"}, (*seen)[0]["variables"])
	require.NotNil(t, fam.Parent)
	assert.Equal(t, "ENG-1", fam.Parent.Identifier)
	require.NotNil(t, fam.Parent.BranchName)
	assert.Equal(t, "eng-1-epic", *fam.Parent.BranchName)
	require.Len(t, fam.Children, 2)
	assert.Equal(t, "stack/root", *fam.Children[0].BranchName)
	assert.Nil(t, fam.Children[1].BranchName)
}

func TestLinearFetchIssueFamilyNoParent(t *testing.T) {
	srv, _ := captureServer(t, familyAnswer(nil))
	fam, err := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL}).FetchIssueFamily(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Nil(t, fam.Parent)
}

// Anything short of the whole list is an error, never a partial family.
func TestLinearFetchIssueFamilyFailsClosed(t *testing.T) {
	cases := map[string]map[string]any{
		"more pages": familyAnswer(map[string]any{"identifier": "ENG-1", "children": map[string]any{
			"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": true}}}),
		"no page info": familyAnswer(map[string]any{"identifier": "ENG-1", "children": map[string]any{"nodes": []any{}}}),
		"no children":  familyAnswer(map[string]any{"identifier": "ENG-1"}),
		"parent without identifier": familyAnswer(map[string]any{"children": map[string]any{
			"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}}),
		"child without identifier": familyAnswer(map[string]any{"identifier": "ENG-1", "children": map[string]any{
			"nodes": []any{map[string]any{"branchName": "x"}}, "pageInfo": map[string]any{"hasNextPage": false}}}),
		"graphql error":  {"errors": []any{map[string]any{"message": "rate limited"}}},
		"partial errors": {"data": familyAnswer(nil)["data"], "errors": []any{map[string]any{"message": "children: forbidden"}}},
		"other issue":    {"data": map[string]any{"issue": map[string]any{"identifier": "ENG-9"}}},
		"no issue":       {"data": map[string]any{"issue": nil}},
	}
	for name, resp := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := captureServer(t, resp)
			_, err := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL}).FetchIssueFamily(context.Background(), "ENG-3")
			assert.Error(t, err)
		})
	}
}

func blockersAnswer(inv, children map[string]any) map[string]any {
	issue := map[string]any{"id": "u3", "identifier": "ENG-3"}
	if inv != nil {
		issue["inverseRelations"] = inv
	}
	if children != nil {
		issue["children"] = children
	}
	return map[string]any{"data": map[string]any{"issue": issue}}
}

var (
	noMore = map[string]any{"hasNextPage": false}
	more   = map[string]any{"hasNextPage": true}
)

// TestLinearFetchIssueBlockers (#398): one query by identifier; "blocks"
// inverse relations and sub-issues, with their states and branches.
func TestLinearFetchIssueBlockers(t *testing.T) {
	srv, seen := captureServer(t, blockersAnswer(
		map[string]any{"nodes": []any{
			map[string]any{"type": "blocks", "issue": map[string]any{"id": "u2", "identifier": "ENG-2", "branchName": "eng-2-x", "state": map[string]any{"name": "In Review"}}},
			map[string]any{"type": "related", "issue": map[string]any{"id": "u9", "identifier": "ENG-9", "state": map[string]any{"name": "Todo"}}},
		}, "pageInfo": noMore},
		map[string]any{"nodes": []any{map[string]any{"id": "u4", "identifier": "ENG-4", "state": map[string]any{"name": "Done"}}}, "pageInfo": noMore},
	))
	refs, err := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL}).FetchIssueBlockers(context.Background(), "ENG-3")
	require.NoError(t, err)
	assert.Equal(t, linear.QueryIssueBlockers, (*seen)[0]["query"])
	require.Len(t, refs, 2)
	assert.Equal(t, "ENG-2", *refs[0].Identifier)
	assert.Equal(t, "In Review", *refs[0].State)
	assert.Equal(t, "eng-2-x", *refs[0].BranchName)
	assert.Equal(t, "ENG-4", *refs[1].Identifier)
}

// A list with more pages, an error, a blocker without state, or another
// issue's answer is an error, never a partial list.
func TestLinearFetchIssueBlockersFailsClosed(t *testing.T) {
	ok := map[string]any{"nodes": []any{}, "pageInfo": noMore}
	cases := map[string]map[string]any{
		"relations have more":   blockersAnswer(map[string]any{"nodes": []any{}, "pageInfo": more}, ok),
		"children have more":    blockersAnswer(ok, map[string]any{"nodes": []any{}, "pageInfo": more}),
		"no relations":          blockersAnswer(nil, ok),
		"no children":           blockersAnswer(ok, nil),
		"relations no pageinfo": blockersAnswer(map[string]any{"nodes": []any{}}, ok),
		"blocker without state": blockersAnswer(map[string]any{"nodes": []any{
			map[string]any{"type": "blocks", "issue": map[string]any{"id": "u2", "identifier": "ENG-2"}}}, "pageInfo": noMore}, ok),
		"partial errors": {"data": blockersAnswer(ok, ok)["data"], "errors": []any{map[string]any{"message": "inverseRelations: forbidden"}}},
		"other issue":    {"data": map[string]any{"issue": map[string]any{"identifier": "ENG-9", "inverseRelations": ok, "children": ok}}},
		"no issue":       {"data": map[string]any{"issue": nil}},
	}
	for name, resp := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := captureServer(t, resp)
			_, err := linear.NewClient(linear.ClientConfig{APIKey: "k", Endpoint: srv.URL}).FetchIssueBlockers(context.Background(), "ENG-3")
			assert.Error(t, err)
		})
	}
}
