package linear

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

var _ tracker.ProjectContextReader = (*Client)(nil)

// FetchProjectContext implements tracker.ProjectContextReader: one request
// for the project's overview, documents, initiatives and milestones.
func (c *Client) FetchProjectContext(ctx context.Context, slug string) (domain.ProjectContext, error) {
	slug = strings.TrimSpace(slug)
	if slug == "" || slug == noProjectSentinel {
		return domain.ProjectContext{}, &tracker.NotFoundError{Adapter: "linear", Identifier: slug}
	}
	body, err := c.graphql(ctx, QueryProjectContext, map[string]any{
		"slug": slug, "docsFirst": knowledgeDocsFirst,
		"initiativesFirst": knowledgeInitiativesFirst, "milestonesFirst": knowledgeMilestonesFirst,
	})
	if err != nil {
		return domain.ProjectContext{}, fmt.Errorf("linear_project_context: %w", err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return domain.ProjectContext{}, fmt.Errorf("linear_project_context: %w", decodeError(body))
	}
	projects, _ := data["projects"].(map[string]any)
	nodes, _ := projects["nodes"].([]any)
	if len(nodes) == 0 {
		return domain.ProjectContext{}, &tracker.NotFoundError{Adapter: "linear", Identifier: slug}
	}
	p, _ := nodes[0].(map[string]any)
	if p == nil {
		return domain.ProjectContext{}, fmt.Errorf("linear_project_context: malformed project node")
	}
	name := str(p, "name")
	overview := strings.TrimSpace(str(p, "description"))
	if content := strings.TrimSpace(str(p, "content")); content != "" {
		if overview != "" {
			overview += "\n\n"
		}
		overview += content
	}
	pc := domain.ProjectContext{
		Slug: cmp.Or(str(p, "slugId"), slug),
		Name: name,
		Project: domain.KnowledgeDoc{
			ID: str(p, "id"), Kind: domain.KnowledgeSourceProject, Title: name, Body: overview,
			URL: str(p, "url"), UpdatedAt: timeOf(p["updatedAt"]),
		},
	}
	for _, d := range connNodes(p, "documents") {
		if doc := knowledgeDoc(d, domain.KnowledgeSourceDocument, "title", "content"); doc.ID != "" {
			pc.Documents = append(pc.Documents, doc)
		}
	}
	for _, d := range connNodes(p, "initiatives") {
		if doc := knowledgeDoc(d, domain.KnowledgeSourceInitiative, "name", "description"); doc.ID != "" {
			pc.Initiatives = append(pc.Initiatives, doc)
		}
	}
	for _, d := range connNodes(p, "projectMilestones") {
		if doc := knowledgeDoc(d, domain.KnowledgeSourceMilestone, "name", "description"); doc.ID != "" {
			pc.Milestones = append(pc.Milestones, doc)
		}
	}
	return pc, nil
}

// FetchGoalChain implements tracker.ProjectContextReader: the issue's
// project slug, milestone and up to tracker.GoalChainMaxDepth parents.
func (c *Client) FetchGoalChain(ctx context.Context, issueID string) (domain.GoalChain, error) {
	body, err := c.graphql(ctx, QueryIssueGoalChain, map[string]any{"id": issueID})
	if err != nil {
		return domain.GoalChain{}, fmt.Errorf("linear_goal_chain: %w", err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return domain.GoalChain{}, fmt.Errorf("linear_goal_chain: %w", decodeError(body))
	}
	raw, ok := data["issue"].(map[string]any)
	if !ok {
		return domain.GoalChain{}, &tracker.NotFoundError{Adapter: "linear", Identifier: issueID}
	}
	var gc domain.GoalChain
	if p, ok := raw["project"].(map[string]any); ok {
		gc.ProjectSlug = str(p, "slugId")
	}
	if m, ok := raw["projectMilestone"].(map[string]any); ok && str(m, "name") != "" {
		gc.Milestone = &domain.GoalLink{Kind: domain.KnowledgeSourceMilestone, Title: str(m, "name"), Description: str(m, "description")}
	}
	parent, _ := raw["parent"].(map[string]any)
	for depth := 0; parent != nil && depth < tracker.GoalChainMaxDepth; depth++ {
		gc.Parents = append(gc.Parents, domain.GoalLink{
			Kind: "parent", Identifier: str(parent, "identifier"), Title: str(parent, "title"),
			Description: str(parent, "description"), URL: str(parent, "url"),
		})
		parent, _ = parent["parent"].(map[string]any)
	}
	return gc, nil
}

// knowledgeDoc reads one source node, titled by titleKey with its text in
// bodyKey.
func knowledgeDoc(raw map[string]any, kind, titleKey, bodyKey string) domain.KnowledgeDoc {
	return domain.KnowledgeDoc{
		ID: str(raw, "id"), Kind: kind, Title: str(raw, titleKey), Body: strings.TrimSpace(str(raw, bodyKey)),
		URL: str(raw, "url"), UpdatedAt: timeOf(raw["updatedAt"]),
	}
}

// connNodes returns the object nodes of the connection m[key].
func connNodes(m map[string]any, key string) []map[string]any {
	conn, _ := m[key].(map[string]any)
	raw, _ := conn["nodes"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, n := range raw {
		if node, ok := n.(map[string]any); ok {
			out = append(out, node)
		}
	}
	return out
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func timeOf(v any) time.Time {
	if t := tracker.ParseTime(v); t != nil {
		return *t
	}
	return time.Time{}
}
