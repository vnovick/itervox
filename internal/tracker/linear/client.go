package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issuefilter"
	"github.com/vnovick/itervox/internal/tracker"
)

const defaultEndpoint = "https://api.linear.app/graphql"
const httpTimeout = 30 * time.Second

// ClientConfig holds configuration for the Linear GraphQL client.
type ClientConfig struct {
	APIKey         string
	ProjectSlug    string
	ActiveStates   []string
	TerminalStates []string
	Endpoint       string
	// Assignee is the assignee scope (#182): "me", a user id or an email.
	// ANDed with the project filter and Labels: the client reads the
	// issues assigned to that user (in ProjectSlug's project when set).
	Assignee string
	// Team narrows the assignee scope to one team, by key or id.
	Team string
	// Labels narrows the scope to issues carrying any of them (#182).
	Labels []string
	// Filter is tracker.filter (#198): when set it replaces the legacy
	// project/assignee/team/labels scope (config validation refuses both).
	Filter issuefilter.Filter
	// WorkingState is tracker.working_state: a filter's states condition
	// always admits it, so a dispatched issue stays in scope (#198).
	WorkingState string
}

// linearProject is the internal representation of a Linear project.
type linearProject struct {
	ID   string
	Name string
	Slug string
}

// rateLimitSnapshot holds the most recently observed API rate limit headers.
type rateLimitSnapshot struct {
	requestsLimit       int
	requestsRemaining   int
	requestsReset       *time.Time
	complexityLimit     int
	complexityRemaining int
}

// Client is the Linear GraphQL tracker adapter.
type Client struct {
	cfg           ClientConfig
	httpClient    *http.Client
	rateMu        sync.RWMutex
	lastRateLimit *rateLimitSnapshot

	// statesMu guards cfg.ActiveStates and cfg.TerminalStates, which
	// SetStateLists replaces at runtime (CORE-160).
	statesMu sync.RWMutex

	// projectFilterMu guards projectFilter.
	// nil = use cfg.ProjectSlug (WORKFLOW.md default, backward compat).
	// non-nil empty slice = all issues, no project filter.
	// non-nil with slugs = filter to those projects.
	projectFilterMu sync.RWMutex
	projectFilter   *[]string

	// assigneeOverride and labelsOverride are the runtime assignee and
	// label filters (#182), guarded by projectFilterMu like projectFilter;
	// nil means WORKFLOW.md's.
	assigneeOverride *string
	labelsOverride   *[]string
	// filterOverride is the runtime tracker filter (#198), guarded by
	// projectFilterMu: nil means WORKFLOW.md's (tracker.filter, else the
	// legacy keys); empty means the legacy scope.
	filterOverride *issuefilter.Filter

	// assigneeMu guards users, the assignee specs resolved so far (#182).
	assigneeMu sync.Mutex
	users      map[string]tracker.AssigneeUser

	// stateCacheMu guards teamOfIssue and statesOfTeam, the workflow-state
	// resolution cache used by UpdateIssueState.
	//
	// Every transition used to cost two requests: one to resolve the state
	// name to a UUID, one to apply it. The resolution is team-scoped and the
	// name -> UUID mapping is effectively static, so it is cached for the
	// life of the process: the first transition on an issue costs two
	// requests, every subsequent one costs a single mutation.
	//
	// Both maps grow with the number of distinct issues transitioned, which
	// is bounded by the tracker backlog the daemon polls — small strings,
	// no eviction needed.
	//
	// The cache is self-healing rather than merely long-lived. A lookup miss
	// on the state NAME refetches (so a state added or renamed in Linear is
	// picked up), and a failed issueUpdate drops the team's map (so a stale
	// UUID cannot be replayed by the retry path, which retries a completion
	// transition up to 4 times).
	stateCacheMu sync.RWMutex
	teamOfIssue  map[string]string            // issue ID -> team ID
	statesOfTeam map[string]map[string]string // team ID -> state name -> state UUID

	// commentPages caches full middle pages of ascending comment threads
	// (CORE-165); see completeComments.
	commentPages commentPageCache
}

// lookupStateID returns the cached workflow-state UUID for stateName on the
// team owning issueID. ok is false when either mapping is absent.
func (c *Client) lookupStateID(issueID, stateName string) (string, bool) {
	c.stateCacheMu.RLock()
	defer c.stateCacheMu.RUnlock()
	teamID, ok := c.teamOfIssue[issueID]
	if !ok {
		return "", false
	}
	// Indexing a missing (nil) inner map yields the zero value and false.
	id, ok := c.statesOfTeam[teamID][stateName]
	return id, ok
}

// storeTeamStates records the issue's team and that team's full state map.
func (c *Client) storeTeamStates(issueID, teamID string, states map[string]string) {
	c.stateCacheMu.Lock()
	defer c.stateCacheMu.Unlock()
	c.teamOfIssue[issueID] = teamID
	c.statesOfTeam[teamID] = states
}

// invalidateStateCache drops the cached mapping for the issue's team, forcing
// the next transition on any issue in that team to re-resolve from Linear.
func (c *Client) invalidateStateCache(issueID string) {
	c.stateCacheMu.Lock()
	defer c.stateCacheMu.Unlock()
	if teamID, ok := c.teamOfIssue[issueID]; ok {
		delete(c.statesOfTeam, teamID)
	}
	delete(c.teamOfIssue, issueID)
}

// NewClient creates a new Linear Client.
func NewClient(cfg ClientConfig) *Client {
	if cfg.Endpoint == "" {
		cfg.Endpoint = defaultEndpoint
	}
	return &Client{
		cfg:          cfg,
		httpClient:   &http.Client{Timeout: httpTimeout},
		teamOfIssue:  make(map[string]string),
		statesOfTeam: make(map[string]map[string]string),
		users:        make(map[string]tracker.AssigneeUser),
	}
}

// SetProjectFilter updates the runtime project filter.
// Pass nil to revert to the WORKFLOW.md project_slug default.
// Pass an empty slice to fetch all issues with no project restriction.
// Pass slug strings to restrict to specific projects; use the noProjectSentinel
// constant ("__no_project__") to include issues that have no project assigned.
func (c *Client) SetProjectFilter(slugs []string) {
	c.projectFilterMu.Lock()
	defer c.projectFilterMu.Unlock()
	if slugs == nil {
		c.projectFilter = nil
		return
	}
	copy := append([]string{}, slugs...)
	c.projectFilter = &copy
}

// GetProjectFilter returns the current runtime project filter.
// nil means "using WORKFLOW.md default"; empty slice means "all issues".
func (c *Client) GetProjectFilter() []string {
	c.projectFilterMu.RLock()
	defer c.projectFilterMu.RUnlock()
	if c.projectFilter == nil {
		return nil
	}
	return append([]string{}, *c.projectFilter...)
}

// FetchProjects returns all projects accessible to the API key.
// Used by the interactive project picker in the TUI and web dashboard.
// Implements tracker.ProjectManager.
func (c *Client) FetchProjects(ctx context.Context) ([]domain.Project, error) {
	body, err := c.graphql(ctx, QueryListProjects, nil)
	if err != nil {
		return nil, fmt.Errorf("linear_fetch_projects: %w", err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_fetch_projects: missing data")
	}
	projects, ok := data["projects"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_fetch_projects: missing projects block")
	}
	nodes, ok := projects["nodes"].([]any)
	if !ok {
		return nil, fmt.Errorf("linear_fetch_projects: missing nodes")
	}
	result := make([]linearProject, 0, len(nodes))
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		id, _ := node["id"].(string)
		name, _ := node["name"].(string)
		slug, _ := node["slugId"].(string)
		if id == "" || name == "" {
			continue
		}
		result = append(result, linearProject{ID: id, Name: name, Slug: slug})
	}
	out := make([]domain.Project, len(result))
	for i, p := range result {
		out[i] = domain.Project{ID: p.ID, Name: p.Name, Slug: p.Slug}
	}
	return out, nil
}

// RateLimits returns the last observed API rate limit snapshot, or nil if unknown.
func (c *Client) RateLimits() (reqLimit, reqRemaining int, reset *time.Time, complexLimit, complexRemaining int) {
	c.rateMu.RLock()
	defer c.rateMu.RUnlock()
	if c.lastRateLimit == nil {
		return 0, 0, nil, 0, 0
	}
	return c.lastRateLimit.requestsLimit, c.lastRateLimit.requestsRemaining, c.lastRateLimit.requestsReset,
		c.lastRateLimit.complexityLimit, c.lastRateLimit.complexityRemaining
}

// RateLimitSnapshot implements tracker.RateLimiter so callers can type-assert
// Tracker to tracker.RateLimiter without importing this concrete package.
func (c *Client) RateLimitSnapshot() *tracker.RateLimitSnapshot {
	reqLim, reqRem, reset, cplxLim, cplxRem := c.RateLimits()
	if reqLim == 0 && cplxLim == 0 {
		return nil
	}
	return &tracker.RateLimitSnapshot{
		RequestsLimit:       reqLim,
		RequestsRemaining:   reqRem,
		Reset:               reset,
		ComplexityLimit:     cplxLim,
		ComplexityRemaining: cplxRem,
	}
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

// SetStateLists implements tracker.StateListSetter (CORE-160).
func (c *Client) SetStateLists(active, terminal []string) {
	c.statesMu.Lock()
	defer c.statesMu.Unlock()
	c.cfg.ActiveStates = append([]string(nil), active...)
	c.cfg.TerminalStates = append([]string(nil), terminal...)
}

// FetchCandidateIssues returns paginated active-state issues respecting the
// current runtime project filter. If no runtime filter is set, it falls back
// to the WORKFLOW.md project_slug value (or all issues if that is also empty).
func (c *Client) FetchCandidateIssues(ctx context.Context) ([]domain.Issue, error) {
	c.statesMu.RLock()
	active := append([]string(nil), c.cfg.ActiveStates...)
	c.statesMu.RUnlock()
	return c.fetchWithProjectFilter(ctx, active)
}

// FetchIssuesByStates returns issues for the given state names, honoring the
// current runtime project filter the same way FetchCandidateIssues does. If
// no runtime filter is set, it falls back to the WORKFLOW.md project_slug
// value (or all issues if that is also empty). Empty stateNames returns
// empty slice without any API call.
//
// Fix round (analyzer-autonomy Task 4b, "project-filter amplifier"): before
// this fix, FetchIssuesByStates ignored the runtime filter entirely and used
// only the static ProjectSlug. The deps-analyzer's UNION fetch (active +
// terminal + backlog states — depsanalysis.FetchIssues, used to rebuild
// sidecar.Analyzed) called this method, so with a runtime filter narrower
// than "all projects" set, it would still scan every OTHER project's ACTIVE
// issues and record them in Analyzed. Combined with the CandidateSeen
// active-state scope fix above (rule 2 of autoAnalyzeSignalIdentifiers),
// those other-project issues would be permanent auto-analyze signals: rule 2
// treats a blank/active-state Analyzed entry absent from CandidateSeen as a
// signal, and FetchCandidateIssues DOES honor the runtime filter, so those
// issues never appear there. Mirroring FetchCandidateIssues' filter
// mechanism here closes that gap.
func (c *Client) FetchIssuesByStates(ctx context.Context, stateNames []string) ([]domain.Issue, error) {
	if len(stateNames) == 0 {
		return []domain.Issue{}, nil
	}
	return c.fetchWithProjectFilter(ctx, stateNames)
}

// fetchWithProjectFilter is the shared implementation behind
// FetchCandidateIssues and FetchIssuesByStates (#52): both need to fetch
// `states` while honoring the current runtime project filter the same way —
// nil filter falls back to the WORKFLOW.md project_slug default, an empty
// filter fetches all projects, and a populated filter fetches each
// slug/no-project bucket and merges, deduplicating by issue ID. Extracted so
// the merge semantics live in exactly one place instead of two near-identical
// copies that could silently drift apart.
func (c *Client) fetchWithProjectFilter(ctx context.Context, states []string) ([]domain.Issue, error) {
	sc := c.Scope()
	base := map[string]any{
		"stateNames":    states,
		"relationFirst": pageSize,
	}
	// #182/#198: a filter (or a legacy scope narrowed by an assignee or
	// labels) is one request over the compiled IssueFilter.
	groups, compiled, err := c.compiledScope(ctx)
	if err != nil {
		return nil, err
	}
	if compiled {
		return c.fetchByStatesPage(ctx, filteredPollQuery("ItervoxLinearPollScoped"),
			map[string]any{"filter": pollFilter(states, groups), "relationFirst": pageSize}, nil, nil)
	}
	var buckets []func() ([]domain.Issue, error)
	switch {
	case len(sc.Projects) == 0:
		return c.fetchByStatesPage(ctx, QueryCandidateIssuesAll, base, nil, nil)
	default:
		for _, slug := range sc.Projects {
			if slug == noProjectSentinel {
				buckets = append(buckets, func() ([]domain.Issue, error) {
					return c.fetchByStatesPage(ctx, QueryCandidateIssuesNoProject, base, nil, nil)
				})
				continue
			}
			buckets = append(buckets, func() ([]domain.Issue, error) { return c.fetchByProjectSlug(ctx, states, slug, nil, nil) })
		}
	}

	// Fetch each bucket and merge, deduplicating by issue ID.
	seen := make(map[string]struct{})
	var all []domain.Issue
	for _, fetch := range buckets {
		issues, err := fetch()
		if err != nil {
			return nil, err
		}
		for _, issue := range issues {
			if _, dup := seen[issue.ID]; !dup {
				seen[issue.ID] = struct{}{}
				all = append(all, issue)
			}
		}
	}
	return all, nil
}

// FetchIssueStatesByIDs returns current state for the given issue IDs.
// Empty issueIDs returns empty slice without any API call.
func (c *Client) FetchIssueStatesByIDs(ctx context.Context, issueIDs []string) ([]domain.Issue, error) {
	if len(issueIDs) == 0 {
		return []domain.Issue{}, nil
	}
	// Drop ids Linear's argument validation would reject. The batched
	// `issues(filter: {id: {in: [...]}})` query validates the WHOLE list and
	// fails the entire request if any element is malformed, so a single stale
	// or seeded id takes down every healthy row beside it — observed live as
	// a batch of 11 failing because 10 ids were malformed, including the one
	// real UUID.
	//
	// Omitting them is the right answer, not an error: callers treat an
	// absent id as "not in this response" and confirm it with a single-issue
	// fetch, which Linear answers with "Entity not found" and which finally
	// retires the row.
	valid, invalid := partitionValidIssueRefs(issueIDs)
	if len(invalid) > 0 {
		slog.Warn("linear: skipping malformed issue ids in batch fetch",
			"skipped", len(invalid), "kept", len(valid), "examples", firstN(invalid, 3))
	}
	if len(valid) == 0 {
		return []domain.Issue{}, nil
	}
	return c.fetchByIDsPage(ctx, valid, nil)
}

// FetchIssueDetailsByIDs returns full issue detail — including comments — for
// the given IDs in as few requests as pagination allows. It is the batched
// counterpart to FetchIssueDetail and satisfies tracker.DetailBatcher.
//
// This exists for issue #42. The audit path already batched through
// FetchIssueStatesByIDs, but three hot paths read Comments (the tracker-reply
// check, the pending-input resume, and the input-required replay) and so were
// stuck at one request per issue — together ~56% of the traffic measured in
// that incident. FetchIssueStatesByIDs cannot serve them: QueryIssuesByIDs
// deliberately omits comments.
//
// Absence is NOT deletion. An ID missing from the response means only "not in
// this response" — callers must confirm with a single-issue fetch before
// retiring anything, exactly as the dependency-audit refresh does. Malformed
// IDs are dropped rather than failing the batch, for the same reason
// FetchIssueStatesByIDs drops them: Linear validates the whole filter list and
// one bad ID would take down every healthy row beside it.
func (c *Client) FetchIssueDetailsByIDs(ctx context.Context, issueIDs []string) ([]domain.Issue, error) {
	if len(issueIDs) == 0 {
		return []domain.Issue{}, nil
	}
	valid, invalid := partitionValidIssueRefs(issueIDs)
	if len(invalid) > 0 {
		slog.Warn("linear: skipping malformed issue ids in batch detail fetch",
			"skipped", len(invalid), "kept", len(valid), "examples", firstN(invalid, 3))
	}
	if len(valid) == 0 {
		return []domain.Issue{}, nil
	}

	var acc []domain.Issue
	ids := valid
	for len(ids) > 0 {
		batch := ids
		if len(ids) > pageSize {
			batch = ids[:pageSize]
			ids = ids[pageSize:]
		} else {
			ids = nil
		}
		body, err := c.graphql(ctx, QueryIssueDetailsByIDs, map[string]any{
			"ids":           batch,
			"first":         len(batch),
			"relationFirst": pageSize,
		})
		if err != nil {
			return nil, fmt.Errorf("linear_fetch_details_by_ids: %w", err)
		}
		issues, err := c.decodeDetailResponse(ctx, body)
		if err != nil {
			return nil, err
		}
		acc = append(acc, issues...)
	}
	return acc, nil
}

// decodeDetailResponse decodes a batched issues payload, attaching comments.
// It is deliberately separate from decodeResponse: that one backs
// FetchIssueStatesByIDs, whose query has no comments block, so routing this
// through it would silently return every issue with an empty comment list —
// which the reply-check callers would read as "no reply yet", forever.
//
// Comments beyond the first page are read per issue (completeComments). An
// issue whose follow-up page fails is left OUT of the result rather than
// returned with a partial thread: absence sends the caller to the
// single-issue fetch, which retries the pages and surfaces the error.
func (c *Client) decodeDetailResponse(ctx context.Context, body map[string]any) ([]domain.Issue, error) {
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, decodeError(body)
	}
	issuesBlock, ok := data["issues"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_unknown_payload: missing issues block")
	}
	nodesRaw, ok := issuesBlock["nodes"].([]any)
	if !ok {
		return nil, fmt.Errorf("linear_unknown_payload: missing nodes")
	}
	var result []domain.Issue
	for _, n := range nodesRaw {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		issue := normalizeIssue(node)
		if issue == nil {
			continue
		}
		comments, err := c.completeComments(ctx, issue.ID, node)
		if err != nil {
			slog.Warn("linear: could not read an issue's full comment thread in the batch; leaving it to the single-issue fetch",
				"identifier", issue.Identifier, "error", err)
			continue
		}
		issue.Comments = comments
		result = append(result, *issue)
	}
	return result, nil
}

// firstN returns at most n elements, for bounded log lines.
func firstN(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return items[:n]
}

// UpdateIssueState transitions the issue to the named workflow state.
// It resolves the state name to a Linear workflow-state UUID via the issue's
// own team states (matching the Elixir implementation), then calls issueUpdate.
//
// The resolution is served from a process-lifetime cache where possible, so a
// warm transition costs one request rather than two. See stateCacheMu.
func (c *Client) UpdateIssueState(ctx context.Context, issueID, stateName string) error {
	// Step 1: resolve state name → UUID via the issue's team.
	stateID, cached := c.lookupStateID(issueID, stateName)
	if !cached {
		var err error
		if stateID, err = c.resolveStateID(ctx, issueID, stateName); err != nil {
			return err
		}
	}

	// Step 2: update the issue.
	resp, err := c.graphql(ctx, mutationUpdateIssueState, map[string]any{
		"issueId": issueID,
		"stateId": stateID,
	})
	if err != nil {
		// The UUID came from cache and Linear rejected the write: it may have
		// been deleted or recreated on the Linear side. Drop it so the retry
		// path re-resolves instead of replaying a dead ID.
		if cached {
			c.invalidateStateCache(issueID)
		}
		return fmt.Errorf("linear_update_state: issueUpdate: %w", err)
	}
	if d, ok := resp["data"].(map[string]any); ok {
		if iu, ok := d["issueUpdate"].(map[string]any); ok {
			if success, _ := iu["success"].(bool); success {
				return nil
			}
		}
	}
	if cached {
		c.invalidateStateCache(issueID)
	}
	return fmt.Errorf("linear_update_state: issueUpdate returned non-success: %v", resp)
}

// resolveStateID fetches the issue's team and that team's full workflow-state
// list, caches the mapping, and returns the UUID for stateName.
//
// The whole state list is fetched rather than filtering server-side by name:
// one request then serves every state the daemon transitions through, and a
// team has a handful of states.
func (c *Client) resolveStateID(ctx context.Context, issueID, stateName string) (string, error) {
	const stateQuery = `
query ItervoxResolveStateId($issueId: String!) {
  issue(id: $issueId) {
    team {
      id
      states(first: 100) {
        nodes { id name }
      }
    }
  }
}`
	body, err := c.graphql(ctx, stateQuery, map[string]any{"issueId": issueID})
	if err != nil {
		return "", fmt.Errorf("linear_update_state: fetch state id: %w", err)
	}
	data, _ := body["data"].(map[string]any)
	issue, _ := data["issue"].(map[string]any)
	team, _ := issue["team"].(map[string]any)
	teamID, _ := team["id"].(string)
	states, _ := team["states"].(map[string]any)
	nodes, _ := states["nodes"].([]any)

	byName := make(map[string]string, len(nodes))
	for _, n := range nodes {
		// G-19 (gaps_280426_2): comma-ok the chained type assertion so a
		// non-map element from Linear cannot panic the daemon.
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		id, _ := node["id"].(string)
		name, _ := node["name"].(string)
		if id != "" && name != "" {
			byName[name] = id
		}
	}

	stateID := byName[stateName]
	if stateID == "" {
		return "", fmt.Errorf("linear_update_state: state %q not found for issue %q", stateName, issueID)
	}
	// Without a team key there is nothing to key the cache on; resolving
	// uncached still works, it just costs a request per transition.
	if teamID != "" {
		c.storeTeamStates(issueID, teamID, byName)
	}
	return stateID, nil
}

// CreateComment posts a comment body on the given Linear issue ID.
func (c *Client) CreateComment(ctx context.Context, issueID, body string) (*domain.Comment, error) {
	const mutation = `
mutation ItervoxCreateComment($issueId: String!, $body: String!) {
  commentCreate(input: {issueId: $issueId, body: $body}) {
    comment {
      id
      body
      createdAt
      user { id name }
    }
    success
  }
}`
	vars := map[string]any{"issueId": issueID, "body": body}
	resp, err := c.graphql(ctx, mutation, vars)
	if err != nil {
		return nil, err
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if cc, ok := data["commentCreate"].(map[string]any); ok {
			if success, _ := cc["success"].(bool); success {
				comment := &domain.Comment{Body: body}
				if rawComment, ok := cc["comment"].(map[string]any); ok {
					parseCommentInto(comment, rawComment)
				}
				return comment, nil
			}
		}
	}
	return nil, fmt.Errorf("linear_create_comment: unexpected response: %v", resp)
}

// CreateCommentWithKey implements tracker.IdempotentCommenter by sending key
// as the comment's own Linear id. Per Linear's schema, CommentCreateInput.id
// is "The identifier in UUID v4 format. If none is provided, the backend will
// generate one." Sending it makes the mutation replayable: a retry that
// carries the same id either creates the one comment or collides with the
// comment the earlier attempt already created, and FindCommentByKey resolves
// which happened.
//
// Unlike the GitHub adapter, no body marker is used — the key lives in
// Linear's own identifier, so the comment body the human reads is unchanged.
func (c *Client) CreateCommentWithKey(ctx context.Context, issueID, key, body string) (*domain.Comment, error) {
	const mutation = `
mutation ItervoxCreateCommentWithKey($id: String!, $issueId: String!, $body: String!) {
  commentCreate(input: {id: $id, issueId: $issueId, body: $body}) {
    comment {
      id
      body
      createdAt
      user { id name }
    }
    success
  }
}`
	vars := map[string]any{"id": key, "issueId": issueID, "body": body}
	resp, err := c.graphql(ctx, mutation, vars)
	if err != nil {
		return nil, err
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if cc, ok := data["commentCreate"].(map[string]any); ok {
			if success, _ := cc["success"].(bool); success {
				comment := &domain.Comment{Body: body}
				if rawComment, ok := cc["comment"].(map[string]any); ok {
					parseCommentInto(comment, rawComment)
				}
				return comment, nil
			}
		}
	}
	return nil, fmt.Errorf("linear_create_comment_with_key: unexpected response: %v", resp)
}

// FindCommentByKey implements tracker.IdempotentCommenter.
//
// It queries comments(filter: {id: {eq: $key}}) rather than comment(id: $key)
// deliberately: the single-comment field returns non-null Comment!, so a
// missing id surfaces as a GraphQL error that cannot be told apart from a
// transport failure. The contract requires (nil, false, nil) to mean
// "definitely absent", so the lookup must use a query whose empty result is
// unambiguous — a filtered collection returns an empty nodes list.
//
// includeArchived: true is required: Query.comments hides archived comments
// by default, so an archived comment would read as absent, and every
// re-create carrying the same id would then collide with it forever.
//
// issueID is accepted for interface parity and to scope the query; a Linear
// comment id is globally unique, so the filter alone is sufficient.
func (c *Client) FindCommentByKey(ctx context.Context, _ string, key string) (*domain.Comment, bool, error) {
	const query = `
query ItervoxFindCommentByKey($key: ID!) {
  comments(filter: {id: {eq: $key}}, first: 1, includeArchived: true) {
    nodes {
      id
      body
      createdAt
      user { id name }
    }
  }
}`
	resp, err := c.graphql(ctx, query, map[string]any{"key": key})
	if err != nil {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: %w", err)
	}
	// A non-empty top-level errors array means a sub-field errored even
	// though the envelope otherwise parses and data looks well-formed. That
	// makes the answer unknown, not absent — the flusher must not treat it
	// as permission to post.
	if graphqlErrs, ok := resp["errors"].([]any); ok && len(graphqlErrs) > 0 {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: graphql errors: %v", graphqlErrs)
	}
	data, ok := resp["data"].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: unexpected response: %v", resp)
	}
	comments, ok := data["comments"].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: unexpected response: %v", resp)
	}
	// Only a present, well-typed, empty array means absent. A missing or
	// null nodes field must not collapse to the same zero value as an empty
	// array — that would turn "unknown" into a false not-found and let the
	// flusher re-post a duplicate comment.
	nodes, ok := comments["nodes"].([]any)
	if !ok {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: missing or invalid nodes: %v", comments)
	}
	if len(nodes) == 0 {
		return nil, false, nil // definitively absent
	}
	rawComment, ok := nodes[0].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("linear_find_comment_by_key: unexpected node shape: %v", nodes[0])
	}
	comment := &domain.Comment{}
	parseCommentInto(comment, rawComment)
	return comment, true, nil
}

// parseCommentInto fills comment from a raw Linear comment node. Extracted so
// CreateComment, CreateCommentWithKey and FindCommentByKey decode the same
// shape one way instead of three.
func parseCommentInto(comment *domain.Comment, raw map[string]any) {
	comment.ID, _ = raw["id"].(string)
	if body, ok := raw["body"].(string); ok && body != "" {
		comment.Body = body
	}
	comment.CreatedAt = tracker.ParseTime(raw["createdAt"])
	if user, ok := raw["user"].(map[string]any); ok {
		comment.AuthorID, _ = user["id"].(string)
		comment.AuthorName, _ = user["name"].(string)
	}
}

// CreateIssue creates a follow-up issue in the same team/project context as
// sourceIssueID and assigns it to the configured state/column. in.Labels are
// resolved among the source team's labels and the workspace labels; a name
// that matches neither fails the create before anything is written, so a
// routing label is never silently dropped. in.BlockedBySource adds a
// "blocks" relation from the source issue, which normalizeIssue reads back
// from the new issue's inverseRelations. in.Assignees (its first),
// in.ParentID go into the same issueCreate; in.BlocksID adds a "blocks"
// relation from the new issue to that one, unless it is the parent, whose
// sub-issues already hold it (normalize reads a parent's children as its
// blockers). Every follow-up is attempted; the created issue comes back
// with a *tracker.FollowUpError naming those that failed (LinkIssue redoes
// them).
func (c *Client) CreateIssue(ctx context.Context, sourceIssueID string, in tracker.NewIssue) (*domain.Issue, error) {
	stateName := in.State
	contextResp, err := c.graphql(ctx, QueryCreateIssueContext, map[string]any{"id": sourceIssueID})
	if err != nil {
		return nil, fmt.Errorf("linear_create_issue: resolve context: %w", err)
	}
	data, ok := contextResp["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_create_issue: missing data")
	}
	sourceIssue, ok := data["issue"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_create_issue: missing issue context")
	}
	team, ok := sourceIssue["team"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_create_issue: missing team context")
	}
	teamID, _ := team["id"].(string)
	if teamID == "" {
		return nil, fmt.Errorf("linear_create_issue: empty team id")
	}
	states, _ := team["states"].(map[string]any)
	nodes, _ := states["nodes"].([]any)
	stateID := ""
	for _, rawNode := range nodes {
		node, ok := rawNode.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(stringValue(node["name"])), stateName) {
			stateID = stringValue(node["id"])
			break
		}
	}
	if stateID == "" {
		return nil, fmt.Errorf("linear_create_issue: state %q not found in source issue team", stateName)
	}

	input := map[string]any{
		"teamId":      teamID,
		"title":       in.Title,
		"description": in.Body,
		"stateId":     stateID,
	}
	if project, ok := sourceIssue["project"].(map[string]any); ok {
		if projectID, _ := project["id"].(string); projectID != "" {
			input["projectId"] = projectID
		}
	}
	if len(in.Labels) > 0 {
		teamLabels, _ := nodesOf(team, "labels")
		wsLabels, _ := nodesOf(data, "issueLabels")
		known := slices.Concat(teamLabels, wsLabels)
		ids := make([]string, 0, len(in.Labels))
		for _, name := range in.Labels {
			id := findByName(known, name)
			if id == "" {
				return nil, fmt.Errorf("linear_create_issue: label %q not found in the source issue's team or workspace", name)
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		input["labelIds"] = ids
	}
	var assignee string
	for _, a := range in.Assignees {
		if a = strings.TrimSpace(a); a != "" {
			assignee = a
			break
		}
	}
	if assignee != "" {
		input["assigneeId"] = assignee
	}
	parentID := strings.TrimSpace(in.ParentID)
	if parentID != "" {
		input["parentId"] = parentID
	}

	const mutation = `
mutation ItervoxCreateIssue($input: IssueCreateInput!) {
  issueCreate(input: $input) {
    issue {
      id
      identifier
      title
      description
      priority
      state { name }
      branchName
      url
      labels { nodes { name } }
      inverseRelations(first: 50) {
        nodes {
          type
          issue { id identifier url state { name } }
        }
      }
      createdAt
      updatedAt
    }
    success
  }
}`

	resp, err := c.graphql(ctx, mutation, map[string]any{"input": input})
	if err != nil {
		return nil, fmt.Errorf("linear_create_issue: issueCreate: %w", err)
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if created, ok := data["issueCreate"].(map[string]any); ok {
			if success, _ := created["success"].(bool); success {
				if issueNode, ok := created["issue"].(map[string]any); ok {
					issue := normalizeIssue(issueNode)
					if issue != nil {
						if assignee != "" {
							issue.Assignees = []string{assignee}
						}
						// Every follow-up is attempted; the ones that fail
						// are named for LinkIssue to redo (#388).
						var failed []string
						var errs []error
						if in.BlockedBySource {
							withRef, berr := c.addSourceBlocker(ctx, issue, sourceIssueID, sourceIssue)
							if berr != nil {
								failed, errs = append(failed, tracker.FollowUpBlockedBySource), append(errs, berr)
							} else {
								issue = withRef
							}
						}
						if blocks := strings.TrimSpace(in.BlocksID); blocks != "" && blocks != parentID {
							if rerr := c.createBlocksRelation(ctx, issue.ID, blocks); rerr != nil {
								failed = append(failed, tracker.FollowUpBlocks)
								errs = append(errs, fmt.Errorf("linear_create_issue: %s was created but its blocks relation failed: %w", issue.Identifier, rerr))
							}
						}
						if len(failed) > 0 {
							return issue, &tracker.FollowUpError{Identifier: issue.Identifier, Failed: failed, Err: errors.Join(errs...)}
						}
						return issue, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("linear_create_issue: unexpected response: %v", resp)
}

var _ tracker.IssueLinker = (*Client)(nil)

// LinkIssue implements tracker.IssueLinker: it redoes the follow-ups named
// in parts for issueID, skipping a relation the issue already has. The
// parent goes on with an issueUpdate (setting it again changes nothing);
// "blocks" toward the parent itself needs no relation (Linear's sub-issues
// hold their parent).
func (c *Client) LinkIssue(ctx context.Context, issueID, sourceIssueID string, in tracker.NewIssue, parts []string) error {
	parentID, blocks := strings.TrimSpace(in.ParentID), strings.TrimSpace(in.BlocksID)
	var failed []string
	var errs []error
	fail := func(part string, err error) {
		failed, errs = append(failed, part), append(errs, err)
	}
	identifier := issueID
	for _, part := range parts {
		switch part {
		case tracker.FollowUpBlockedBySource:
			if err := c.ensureBlocks(ctx, sourceIssueID, issueID); err != nil {
				fail(part, err)
			}
		case tracker.FollowUpParent:
			if parentID == "" {
				continue
			}
			resp, err := c.graphql(ctx, `
mutation ItervoxSetParent($id: String!, $parentId: String!) {
  issueUpdate(id: $id, input: { parentId: $parentId }) { success }
}`, map[string]any{"id": issueID, "parentId": parentID})
			if err == nil && !mutationOK(resp, "issueUpdate") {
				err = fmt.Errorf("issueUpdate returned non-success: %v", resp)
			}
			if err != nil {
				fail(part, fmt.Errorf("linear_link_issue: set parent: %w", err))
			}
		case tracker.FollowUpBlocks:
			if blocks == "" || blocks == parentID {
				continue
			}
			if err := c.ensureBlocks(ctx, issueID, blocks); err != nil {
				fail(part, err)
			}
		}
	}
	if len(failed) > 0 {
		return &tracker.FollowUpError{Identifier: identifier, Failed: failed, Err: errors.Join(errs...)}
	}
	return nil
}

// ensureBlocks makes blocker block issueID unless issueID's blockers
// already list it.
func (c *Client) ensureBlocks(ctx context.Context, blockerID, issueID string) error {
	cur, err := c.FetchIssueDetail(ctx, issueID)
	if err != nil {
		return fmt.Errorf("linear_link_issue: read %s: %w", issueID, err)
	}
	for _, b := range cur.BlockedBy {
		if b.ID != nil && *b.ID == blockerID {
			return nil
		}
	}
	if err := c.createBlocksRelation(ctx, blockerID, issueID); err != nil {
		return fmt.Errorf("linear_link_issue: %w", err)
	}
	return nil
}

// addSourceBlocker records the source issue as a blocker of the created
// issue and adds it to the returned issue's BlockedBy, as the next read of
// the issue reports it. A failure returns the created issue with the error,
// so the caller can say which issue exists without its blocker.
func (c *Client) addSourceBlocker(ctx context.Context, issue *domain.Issue, sourceIssueID string, source map[string]any) (*domain.Issue, error) {
	if err := c.createBlocksRelation(ctx, sourceIssueID, issue.ID); err != nil {
		return issue, fmt.Errorf("linear_create_issue: %s was created but its blocked_by_source relation failed: %w", issue.Identifier, err)
	}
	ref := blockerRefFromNode(source)
	if ref.ID == nil || *ref.ID == "" {
		id := sourceIssueID
		ref.ID = &id
	}
	issue.BlockedBy = append(issue.BlockedBy, ref)
	return issue, nil
}

// SetIssueBranch updates the branchName field on the Linear issue so retried
// workers can resume from the correct branch.
func (c *Client) SetIssueBranch(ctx context.Context, issueID, branchName string) error {
	const mutation = `
mutation ItervoxSetBranchName($issueId: String!, $branchName: String!) {
  issueUpdate(id: $issueId, input: { branchName: $branchName }) {
    success
  }
}`
	resp, err := c.graphql(ctx, mutation, map[string]any{
		"issueId":    issueID,
		"branchName": branchName,
	})
	if err != nil {
		return fmt.Errorf("linear_set_branch: issueUpdate: %w", err)
	}
	if d, ok := resp["data"].(map[string]any); ok {
		if iu, ok := d["issueUpdate"].(map[string]any); ok {
			if success, _ := iu["success"].(bool); success {
				return nil
			}
		}
	}
	return fmt.Errorf("linear_set_branch: issueUpdate returned non-success: %v", resp)
}

// FetchIssueDetail returns a single issue with full details including comments.
func (c *Client) FetchIssueDetail(ctx context.Context, issueID string) (*domain.Issue, error) {
	body, err := c.graphql(ctx, QueryIssueDetail, map[string]any{"id": issueID})
	if err != nil {
		return nil, fmt.Errorf("linear_fetch_detail: %w", err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, decodeError(body)
	}
	rawIssue, ok := data["issue"].(map[string]any)
	if !ok {
		// Linear returns `data.issue = null` for an issue that has been
		// deleted or is no longer visible to this API key. That is a
		// not-found, not a protocol error, and callers must be able to tell
		// them apart: the dependency-audit refresh retires an audit row on
		// tracker.ErrNotFound but RETRIES anything else, so a generic error
		// here left a deleted blocker retrying forever — burning a request
		// every refresh interval and never releasing the issues it blocked.
		// Before this, ErrNotFound was only ever produced by the GitHub
		// adapter, so errors.Is could not match on Linear at all.
		//
		// A response with no `issue` key at all stays a protocol error: it is
		// not evidence the issue is gone, and misreading it would retire a
		// live audit row.
		if raw, present := data["issue"]; present && raw == nil {
			return nil, &tracker.NotFoundError{Adapter: "linear", Identifier: issueID}
		}
		return nil, fmt.Errorf("linear_fetch_detail: missing issue in response")
	}
	issue := normalizeIssue(rawIssue)
	if issue == nil {
		return nil, fmt.Errorf("linear_fetch_detail: could not normalize issue")
	}
	comments, err := c.completeComments(ctx, issueID, rawIssue)
	if err != nil {
		return nil, fmt.Errorf("linear_fetch_detail: %w", err)
	}
	issue.Comments = comments
	return issue, nil
}

// maxCommentPages bounds how many 50-comment pages one issue's thread is read
// to (500 comments), so a pathological thread cannot turn a reply check into
// an unbounded request burst.
const maxCommentPages = 10

// completeComments returns an issue's whole comment thread (up to
// maxCommentPages) in ascending CreatedAt order, starting from the first page
// already present in rawIssue and following its cursor (CORE-124).
//
// Linear's `orderBy: createdAt` direction is NOT established: its pagination
// docs say only that results are "ordered by createdAt" by default, and it has
// not been confirmed against the live API. Before this, the adapter read one
// 50-comment page and trusted its order, so whichever end of a longer thread
// that page held, the other end was invisible — and the input-required
// question's key is authoritative, so a question outside the window was never
// matched and a tracker reply never resumed the agent. Reading to the end and
// sorting here makes the result correct under EITHER direction and restores
// the domain.Comment ascending-order contract regardless of what Linear sends.
// Only a thread longer than the bound depends on the direction; that case is
// logged.
//
// CORE-165: reading to the end costs one request per 50 comments on every
// reply check. When the thread is served ASCENDING (checked on every page,
// not assumed), a full page that has a successor cannot change as comments
// are added — they land after it — so such pages are cached per (issue,
// cursor) for commentPageTTL and only the last page is re-read. A
// descending or undetermined thread is read in full: there every page
// shifts when a comment is added. The TTL bounds how long an edited or
// deleted comment in a cached page stays stale.
func (c *Client) completeComments(ctx context.Context, issueID string, rawIssue map[string]any) ([]domain.Comment, error) {
	comments := extractComments(rawIssue)
	cacheable := commentsAscending(nil, comments)
	hasNext, cursor := commentsPageInfo(rawIssue)
	for page := 1; hasNext && cursor != ""; page++ {
		if page >= maxCommentPages {
			slog.Warn("linear: comment thread longer than the read bound; the remainder is not visible",
				"issue_id", issueID, "comments_read", len(comments), "max_pages", maxCommentPages)
			break
		}
		var (
			pageComments []domain.Comment
			next         bool
			nextCursor   string
		)
		if hit, ok := c.commentPages.get(issueID, cursor, time.Now()); cacheable && ok {
			pageComments, next, nextCursor = hit.comments, hit.hasNext, hit.nextCursor
		} else {
			body, err := c.graphql(ctx, QueryIssueComments, map[string]any{"id": issueID, "after": cursor})
			if err != nil {
				return nil, fmt.Errorf("linear_fetch_comments: %w", err)
			}
			data, ok := body["data"].(map[string]any)
			if !ok {
				return nil, decodeError(body)
			}
			rawPage, ok := data["issue"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("linear_fetch_comments: missing issue in response")
			}
			pageComments = extractComments(rawPage)
			next, nextCursor = commentsPageInfo(rawPage)
			cacheable = cacheable && commentsAscending(comments, pageComments)
			if cacheable && next && nextCursor != "" && nextCursor != cursor {
				c.commentPages.put(issueID, cursor, commentPage{comments: pageComments, hasNext: next, nextCursor: nextCursor}, time.Now())
			}
		}
		comments = append(comments, pageComments...)
		if nextCursor == cursor {
			break // a cursor that does not advance would loop to the bound
		}
		hasNext, cursor = next, nextCursor
	}
	sortCommentsAscending(comments)
	return comments, nil
}

// commentsPageInfo reads the comments block's pageInfo. A response without
// one (an older query shape, a test fixture) reads as the last page.
func commentsPageInfo(rawIssue map[string]any) (bool, string) {
	block, _ := rawIssue["comments"].(map[string]any)
	info, _ := block["pageInfo"].(map[string]any)
	hasNext, _ := info["hasNextPage"].(bool)
	cursor, _ := info["endCursor"].(string)
	return hasNext, cursor
}

// sortCommentsAscending orders comments oldest-first, the domain.Comment
// contract. Stable, so comments with equal or unknown times keep the order
// Linear sent them in; an unknown CreatedAt sorts as the zero time.
func sortCommentsAscending(comments []domain.Comment) {
	at := func(c domain.Comment) time.Time {
		if c.CreatedAt == nil {
			return time.Time{}
		}
		return *c.CreatedAt
	}
	sort.SliceStable(comments, func(i, j int) bool { return at(comments[i]).Before(at(comments[j])) })
}

// extractComments decodes the `comments` block of a raw Linear issue payload.
// Shared by the single-issue detail path and the batched
// FetchIssueDetailsByIDs so the two cannot drift: a comment shape decoded in
// one and not the other would make batching silently lossy, and the callers
// that need comments (reply check, input-required replay) would see an empty
// list rather than an error.
func extractComments(rawIssue map[string]any) []domain.Comment {
	commentsBlock, ok := rawIssue["comments"].(map[string]any)
	if !ok {
		return nil
	}
	nodes, ok := commentsBlock["nodes"].([]any)
	if !ok {
		return nil
	}
	var out []domain.Comment
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		b, _ := node["body"].(string)
		if b == "" {
			continue
		}
		c := domain.Comment{
			ID:        stringValue(node["id"]),
			Body:      b,
			CreatedAt: tracker.ParseTime(node["createdAt"]),
		}
		if user, ok := node["user"].(map[string]any); ok {
			c.AuthorID = stringValue(user["id"])
			c.AuthorName, _ = user["name"].(string)
		}
		out = append(out, c)
	}
	return out
}

// FetchIssueByIdentifier returns a single issue by its human-readable identifier
// (e.g. "ENG-42"). The Linear GraphQL `issue(id:)` field accepts both UUIDs and
// identifier strings, so this delegates directly to FetchIssueDetail.
func (c *Client) FetchIssueByIdentifier(ctx context.Context, identifier string) (*domain.Issue, error) {
	return c.FetchIssueDetail(ctx, identifier)
}

// maxPaginationPages is the maximum number of pages fetched per query to prevent
// unbounded iteration when a tracker response always returns hasNextPage=true.
const maxPaginationPages = 200

// fetchByStatesPage is a generic paginator for any candidate-issues query.
// query is the GraphQL query string; baseVars are merged with pagination vars each page.
// Iterative (not recursive) to avoid stack overflow on deep pagination.
func (c *Client) fetchByStatesPage(ctx context.Context, query string, baseVars map[string]any, afterCursor *string, acc []domain.Issue) ([]domain.Issue, error) {
	cursor := afterCursor
	for range maxPaginationPages {
		vars := make(map[string]any, len(baseVars)+2)
		maps.Copy(vars, baseVars)
		vars["first"] = pageSize
		vars["after"] = cursor

		body, err := c.graphql(ctx, query, vars)
		if err != nil {
			return nil, err
		}

		issues, pi, err := decodePageResponse(body)
		if err != nil {
			return nil, err
		}

		acc = append(acc, issues...)

		if !pi.HasNextPage {
			return acc, nil
		}
		if pi.EndCursor == "" {
			return nil, fmt.Errorf("linear_missing_end_cursor: hasNextPage=true but endCursor is empty")
		}
		cursor = &pi.EndCursor
	}
	return nil, fmt.Errorf("linear_pagination_limit: exceeded %d pages", maxPaginationPages)
}

// fetchByProjectSlug fetches paginated issues filtered to a specific project slug.
func (c *Client) fetchByProjectSlug(ctx context.Context, states []string, slug string, afterCursor *string, acc []domain.Issue) ([]domain.Issue, error) {
	return c.fetchByStatesPage(ctx, QueryCandidateIssues, map[string]any{
		"projectSlug":   slug,
		"stateNames":    states,
		"relationFirst": pageSize,
	}, afterCursor, acc)
}

// fetchByIDsPage fetches issues by ID list in batches.
// Iterative (not recursive) to avoid stack overflow on large ID lists.
func (c *Client) fetchByIDsPage(ctx context.Context, ids []string, acc []domain.Issue) ([]domain.Issue, error) {
	for len(ids) > 0 {
		batch := ids
		if len(ids) > pageSize {
			batch = ids[:pageSize]
			ids = ids[pageSize:]
		} else {
			ids = nil
		}

		vars := map[string]any{
			"ids":           batch,
			"first":         len(batch),
			"relationFirst": pageSize,
		}
		body, err := c.graphql(ctx, QueryIssuesByIDs, vars)
		if err != nil {
			return nil, err
		}

		issues, err := decodeResponse(body)
		if err != nil {
			return nil, err
		}
		acc = append(acc, issues...)
	}
	return acc, nil
}

type pageInfo struct {
	HasNextPage bool
	EndCursor   string
}

func decodePageResponse(body map[string]any) ([]domain.Issue, pageInfo, error) {
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, pageInfo{}, decodeError(body)
	}
	issuesBlock, ok := data["issues"].(map[string]any)
	if !ok {
		return nil, pageInfo{}, fmt.Errorf("linear_unknown_payload: missing issues block")
	}
	pi := extractPageInfo(issuesBlock)
	issues, err := extractNodes(issuesBlock)
	if err != nil {
		return nil, pageInfo{}, err
	}
	return issues, pi, nil
}

func decodeResponse(body map[string]any) ([]domain.Issue, error) {
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil, decodeError(body)
	}
	issuesBlock, ok := data["issues"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linear_unknown_payload: missing issues block")
	}
	return extractNodes(issuesBlock)
}

func decodeError(body map[string]any) error {
	if errs, ok := body["errors"]; ok {
		// Linear reports an unknown entity as a GraphQL ERROR, not as a null
		// data field: `Entity not found: Issue` with code INPUT_ERROR. That is
		// a permanent condition — the ID will never resolve — so it must be
		// distinguishable from a transient failure.
		//
		// Without this, the dependency-audit refresh routed such rows to
		// FailedKeys (retain and retry) rather than MissingKeys (delete), so a
		// stale or seeded issue ID burned one Linear request per refresh cycle
		// for the daemon's lifetime and the row never retired. On a backlog
		// carrying a batch of them that is a standing drain on exactly the
		// budget issue #42 is about.
		if graphQLErrorsIndicateNotFound(errs) {
			return &tracker.NotFoundError{Adapter: "linear"}
		}
		return &tracker.GraphQLError{Message: fmt.Sprintf("%v", errs)}
	}
	return fmt.Errorf("linear_unknown_payload: %v", body)
}

// notFoundGraphQLMessagePrefix is Linear's canonical wording for a reference
// to an entity that does not exist ("Entity not found: Issue").
const notFoundGraphQLMessagePrefix = "entity not found"

// graphQLErrorsIndicateNotFound reports whether a GraphQL errors array is
// Linear saying the referenced entity does not exist.
//
// Deliberately narrow: ONLY this message maps to not-found. Every other
// GraphQL error — rate limits, auth, validation — stays transient and
// retryable, because the caller's response to not-found is to DELETE the
// audit row. Over-matching here would silently discard live rows on a blip,
// which is a far worse failure than retrying a dead one.
func graphQLErrorsIndicateNotFound(errs any) bool {
	list, ok := errs.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	for _, raw := range list {
		entry, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		msg, _ := entry["message"].(string)
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(msg)), notFoundGraphQLMessagePrefix) {
			// Every error in the array must be a not-found for the whole
			// response to count as one; a mixed response may still contain a
			// transient failure worth retrying.
			return false
		}
	}
	return true
}

func extractPageInfo(issuesBlock map[string]any) pageInfo {
	pi, ok := issuesBlock["pageInfo"].(map[string]any)
	if !ok {
		return pageInfo{}
	}
	hasNext, _ := pi["hasNextPage"].(bool)
	endCursor, _ := pi["endCursor"].(string)
	return pageInfo{HasNextPage: hasNext, EndCursor: endCursor}
}

func extractNodes(issuesBlock map[string]any) ([]domain.Issue, error) {
	nodesRaw, ok := issuesBlock["nodes"].([]any)
	if !ok {
		return nil, fmt.Errorf("linear_unknown_payload: missing nodes")
	}
	var result []domain.Issue
	for _, n := range nodesRaw {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		if issue := normalizeIssue(node); issue != nil {
			result = append(result, *issue)
		}
	}
	return result, nil
}

// withOperationIntent classifies a GraphQL operation for the shared
// rate-limit gate. Every Linear call is an HTTP POST, so the method says
// nothing; the operation type does. Deriving it here — once, from the
// document itself — means a newly added query or mutation is classified
// correctly without anyone remembering to tag it. Anything that is not
// recognisably a mutation is treated as a read: the worst case of a
// misclassified mutation is the 250ms read grace, never starvation.
func withOperationIntent(ctx context.Context, query string) context.Context {
	if strings.HasPrefix(strings.TrimSpace(query), "mutation") {
		return tracker.WithWriteIntent(ctx)
	}
	return tracker.WithReadIntent(ctx)
}

// graphql executes a GraphQL query and returns the decoded response body.
func (c *Client) graphql(ctx context.Context, query string, variables map[string]any) (map[string]any, error) {
	ctx = withOperationIntent(ctx, query)
	payload := map[string]any{
		"query":     query,
		"variables": variables,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("linear_api_request: marshal: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("linear_api_request: build request: %w", err)
	}
	req.Header.Set("Authorization", c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")

	// Rate limits are waited out, not surfaced as failures: a 429 used to
	// fail every call the moment the budget ran out, including the writes
	// that would have drained the queue (#42).
	resp, err := tracker.DoWithRateLimitRetry(ctx, c.httpClient, req, "linear", tracker.LinearRateLimitClassifier)
	if err != nil {
		return nil, fmt.Errorf("linear_api_request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		// Surface the GraphQL error body in daemon logs so a 400 from a bad
		// filter shape (or any other vendor-side validation) is debuggable
		// without HTTP capture. Body may be empty; we just truncate to keep
		// the log line bounded. The returned error wraps the status code so
		// callers can still classify it with errors.As(*APIStatusError).
		body, _ := io.ReadAll(resp.Body)
		if snippet := strings.TrimSpace(string(body)); snippet != "" {
			const maxLen = 512
			if len(snippet) > maxLen {
				snippet = snippet[:maxLen] + "…"
			}
			slog.Warn("linear: graphql error response",
				"status", resp.StatusCode,
				"body", snippet)
		}
		return nil, &tracker.APIStatusError{Adapter: "linear", Status: resp.StatusCode}
	}

	// Capture rate limit headers when present.
	snap := &rateLimitSnapshot{}
	if lim := resp.Header.Get("X-RateLimit-Requests-Limit"); lim != "" {
		if n, err := strconv.Atoi(lim); err == nil {
			snap.requestsLimit = n
		}
	}
	if rem := resp.Header.Get("X-RateLimit-Requests-Remaining"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			snap.requestsRemaining = n
		}
	}
	if rs := resp.Header.Get("X-RateLimit-Requests-Reset"); rs != "" {
		if n, err := strconv.ParseInt(rs, 10, 64); err == nil {
			if n > 1e11 {
				n = n / 1000
			}
			t := time.Unix(n, 0)
			snap.requestsReset = &t
		}
	}
	if lim := resp.Header.Get("X-RateLimit-Complexity-Limit"); lim != "" {
		if n, err := strconv.Atoi(lim); err == nil {
			snap.complexityLimit = n
		}
	}
	if rem := resp.Header.Get("X-RateLimit-Complexity-Remaining"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			snap.complexityRemaining = n
		}
	}
	if snap.requestsLimit > 0 || snap.complexityLimit > 0 {
		c.rateMu.Lock()
		c.lastRateLimit = snap
		c.rateMu.Unlock()
	}

	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("linear_api_request: read body: %w", err)
	}

	var result map[string]any
	if err := json.Unmarshal(rawBody, &result); err != nil {
		return nil, fmt.Errorf("linear_api_request: decode json: %w", err)
	}
	return result, nil
}

// Compile-time proof the Linear adapter satisfies the optional batch-detail
// interface. Without it, a signature drift would silently demote every caller
// to the per-issue fallback — restoring exactly the request volume issue #42
// was filed about, with no test failing.
var _ tracker.DetailBatcher = (*Client)(nil)

// Compile-time proof the Linear adapter satisfies the optional idempotent
// commenter interface. Without it, a signature drift on CreateCommentWithKey
// or FindCommentByKey would silently demote the outbox flusher to
// non-idempotent posting, with no test failing.
var _ tracker.IdempotentCommenter = (*Client)(nil)

// FetchIssuesInScope implements tracker.ScopedFetcher (#131): it reads the
// issues by ID in batches (no list request) and keeps the ones the current
// scope covers, with the same rules as FetchCandidateIssues: no runtime
// filter means project_slug (or every project when it is empty), an empty filter means every project, the no-project sentinel
// covers issues without one, and the assignee and labels (#182) narrow it.
func (c *Client) FetchIssuesInScope(ctx context.Context, issueIDs []string) ([]domain.Issue, error) {
	valid, _ := partitionValidIssueRefs(issueIDs)
	// #198: the effective filter, evaluated in memory on each issue read
	// with its filter fields — the same predicate the list reads compile.
	if err := c.ResolveFilter(ctx, c.Filter()); err != nil {
		return nil, fmt.Errorf("linear_fetch_in_scope: %w", err)
	}
	var out []domain.Issue
	for len(valid) > 0 {
		batch := valid[:min(len(valid), pageSize)]
		valid = valid[len(batch):]
		body, err := c.graphql(ctx, QueryIssuesInScopeByIDs, map[string]any{
			"ids":           batch,
			"first":         len(batch),
			"relationFirst": pageSize,
		})
		if err != nil {
			return nil, fmt.Errorf("linear_fetch_in_scope: %w", err)
		}
		data, ok := body["data"].(map[string]any)
		if !ok {
			return nil, decodeError(body)
		}
		block, _ := data["issues"].(map[string]any)
		nodes, ok := block["nodes"].([]any)
		if !ok {
			return nil, fmt.Errorf("linear_unknown_payload: missing nodes")
		}
		for _, n := range nodes {
			node, ok := n.(map[string]any)
			if !ok {
				continue
			}
			if iss := normalizeIssue(node); iss != nil {
				if in, _ := c.MatchesFilter(*iss); in {
					out = append(out, *iss)
				}
			}
		}
	}
	return out, nil
}

var _ tracker.ScopedFetcher = (*Client)(nil)
