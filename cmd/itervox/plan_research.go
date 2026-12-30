package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// The planner's read-only research (#412): before each draft the plan
// service searches the project's earlier work with the research action's
// own researcher and bounds, and the planner's turn gets the research
// grant, so it can look for an earlier answer before it asks a person.

// Earlier-work bounds: how many items the block lists, and how long the
// search may take before the draft goes on without it.
const (
	planEarlierWorkItems   = 5
	planEarlierWorkTimeout = 10 * time.Second
)

// actionGrantIssuer issues and revokes agent action grants
// (agentactions.Store).
type actionGrantIssuer interface {
	IssueWithScope(issueIdentifier, runSessionID string, allowedActions []string, scope agentactions.Scope, ttl time.Duration) (string, error)
	Revoke(token string)
}

// setResearcher gives the planner the research action's researcher.
func (s *planService) setResearcher(r server.WorkResearcher) {
	s.mu.Lock()
	s.research = r
	s.mu.Unlock()
}

// setActionBridge gives the planner's turns the daemon's action grants and
// API (agentActionBaseURL): with both, a turn gets the research grant.
func (s *planService) setActionBridge(tokens actionGrantIssuer, baseURL string) {
	s.mu.Lock()
	s.actionTokens, s.actionBaseURL = tokens, baseURL
	s.mu.Unlock()
}

// earlierWork is the `## Earlier work` block for the issue's planner: the
// project's records that best match the issue's title and description,
// searched as an agent's search-work is (leaving the issue's own records
// out) and bounded the same way, delimited as untrusted data. "" when there
// is no researcher, the search fails or nothing matches.
func (s *planService) earlierWork(ctx context.Context, identifier string, issue domain.Issue, profile string) string {
	s.mu.Lock()
	research := s.research
	s.mu.Unlock()
	if research == nil {
		return ""
	}
	query := strings.TrimSpace(issue.Title)
	if issue.Description != nil {
		query = strings.TrimSpace(query + "\n" + *issue.Description)
	}
	query = server.ResearchBound(query, server.ResearchMaxQueryBytes)
	if query == "" {
		return ""
	}
	sctx, cancel := context.WithTimeout(ctx, planEarlierWorkTimeout)
	defer cancel()
	v, err := research.SearchWork(sctx, server.WorkSearchRequest{Identifier: identifier, Profile: profile, Query: query, Limit: planEarlierWorkItems})
	if err != nil {
		s.logger.Warn("planner: earlier work unavailable; drafting without it", "issue_identifier", identifier, "error", err)
		return ""
	}
	v = server.BoundWorkSearch(v, planEarlierWorkItems)
	if len(v.Results) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Earlier work\n\n")
	b.WriteString("Items from this project's earlier issues, plans, handoffs, pull requests, memory and answered questions that match this issue, best first. ")
	b.WriteString(v.Untrusted)
	b.WriteString("\n\n" + server.ResearchOpenTag + "\n")
	for _, it := range v.Results {
		fmt.Fprintf(&b, "- %s (%s", it.ID, it.Kind)
		if it.State != "" {
			b.WriteString(", " + it.State)
		}
		b.WriteString(")")
		if it.Identifier != "" {
			b.WriteString(" " + it.Identifier + ":")
		}
		b.WriteString(" " + it.Title)
		if it.Snippet != "" {
			b.WriteString(" — " + it.Snippet)
		}
		b.WriteString("\n")
	}
	b.WriteString(server.ResearchCloseTag)
	if v.Partial {
		b.WriteString("\n\n(Some records could not be read: " + strings.Join(v.Unavailable, ", ") + ".)")
	}
	return b.String()
}

// planResearchBridge is a planner turn's research grant: the environment
// and PATH entry that let `itervox action search-work` / `read-work` reach
// the daemon, and close, which revokes the grant and removes the shim.
type planResearchBridge struct {
	ok          bool
	env         []string
	pathPrepend string
	baseURL     string
	close       func()
}

// researchBridge readies the read-only research grant for one planner
// turn of identifier: research only, scoped to the issue and the planner's
// profile, for the turn's timeout. Without the daemon's action grants (no
// API listener) the turn has none, and the planner works from the
// earlier-work block alone.
func (s *planService) researchBridge(identifier, profile string) planResearchBridge {
	none := planResearchBridge{close: func() {}}
	s.mu.Lock()
	tokens, baseURL := s.actionTokens, s.actionBaseURL
	s.mu.Unlock()
	if tokens == nil || baseURL == "" {
		return none
	}
	shimDir, token, err := orchestrator.PrepareAgentActionRuntime(tokens, identifier, "planner:"+identifier,
		[]string{config.AgentActionResearch}, agentactions.Scope{Profile: profile}, s.cfg.Agent.TurnTimeoutMs)
	if err != nil {
		s.logger.Warn("planner: research grant unavailable; drafting without it", "issue_identifier", identifier, "error", err)
		return none
	}
	return planResearchBridge{
		ok: true,
		env: []string{
			"ITERVOX_ACTION_TOKEN=" + token,
			"ITERVOX_DAEMON_URL=" + baseURL,
			"ITERVOX_ISSUE_IDENTIFIER=" + identifier,
		},
		pathPrepend: shimDir,
		baseURL:     baseURL,
		close: func() {
			tokens.Revoke(token)
			_ = os.RemoveAll(shimDir)
		},
	}
}
