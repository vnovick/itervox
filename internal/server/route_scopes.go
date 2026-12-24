package server

import (
	"net/http"

	"github.com/vnovick/itervox/internal/apitokens"
)

// routeAccess is what a route requires: one of the token scopes, or one of
// the two access classes that never pass through scopeMiddleware.
type routeAccess string

const (
	accessViewer   = routeAccess(apitokens.ScopeViewer)
	accessOperator = routeAccess(apitokens.ScopeOperator)
	accessAdmin    = routeAccess(apitokens.ScopeAdmin)
	// accessPublic: no bearer token — probes, the SPA shell, and tracker
	// webhooks (which carry the webhook secret's HMAC instead).
	accessPublic routeAccess = "public"
	// accessAgentGrant: the per-run agent-action / guardrail grant the
	// handler validates itself (internal/agentactions).
	accessAgentGrant routeAccess = "agent_grant"
	// accessTicket: a WebSocket that a browser cannot open with a bearer
	// header; the handler validates a short-lived, single-use ticket that
	// an authenticated route minted (#298, terminal_tickets.go). Not a
	// token scope, so the hub's proxy refuses it (fail closed).
	accessTicket routeAccess = "ticket"
)

// anyMethod keys a route registered with Handle (every method).
const anyMethod = "*"

// routeScopes is THE scope declaration of every route (#214), keyed by
// "METHOD pattern" with the full chi pattern. scopeMiddleware consults it on
// every authenticated request and refuses a route missing from it;
// TestEveryRouteDeclaresAScope walks the real router and fails CI for a
// route registered without a line here (and for a stale line).
//
// Rules of thumb: viewer is GET and SSE only (secrets redacted); operator
// adds dispatch, steering, input replies, approvals, pause/resume, memory
// edits and log clearing; admin adds settings, tokens, tmux control,
// workspace deletion and the automations configuration.
var routeScopes = map[string]routeAccess{
	// Outside the bearer group.
	"GET /api/v1/health":                 accessPublic,
	"GET /api/v1/ready":                  accessPublic,
	"* /*":                               accessPublic, // the embedded SPA shell and its assets
	"POST /api/v1/webhooks/{tracker}":    accessPublic,
	"GET /api/v1/sessions/{id}/terminal": accessTicket, // #298: the live terminal's socket; its ticket needs operator (read) or admin (write)
	"POST /api/v1/agent-actions/{identifier}/comment":                 accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/comment_pr":              accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/merge_pr":                accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/create-issue":            accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/move-state":              accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/provide-input":           accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/memory-search":           accessAgentGrant, // read-only, the run's profile
	"POST /api/v1/agent-actions/{identifier}/suggest-input":           accessAgentGrant, // a draft for a person to send; never answers
	"POST /api/v1/agent-actions/{identifier}/search-work":             accessAgentGrant, // research: read-only, untrusted data for the asking agent only
	"POST /api/v1/agent-actions/{identifier}/read-work":               accessAgentGrant, // research: read-only, untrusted data for the asking agent only
	"POST /api/v1/agent-actions/{identifier}/guardrail/events":        accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/guardrail/approvals":     accessAgentGrant,
	"GET /api/v1/agent-actions/{identifier}/guardrail/approvals/{id}": accessAgentGrant,
	"POST /api/v1/agent-actions/{identifier}/guardrail/lanes":         accessAgentGrant,

	// Viewer: reads and streams.
	"GET /metrics":                                  accessViewer,
	"GET /api/v1/whoami":                            accessViewer,
	"GET /api/v1/state":                             accessViewer,
	"GET /api/v1/summary":                           accessViewer,
	"GET /api/v1/model-servers":                     accessViewer, // URLs redacted below admin
	"GET /api/v1/route-scopes":                      accessViewer, // #228: this table, for the hub's proxy
	"GET /api/v1/feed":                              accessViewer,
	"GET /api/v1/events":                            accessViewer,
	"GET /api/v1/history":                           accessViewer,
	"GET /api/v1/history/prompt-versions":           accessViewer,
	"GET /api/v1/outcomes":                          accessViewer, // run and PR outcomes per profile / playbook
	"GET /api/v1/repo/readiness":                    accessViewer,
	"GET /api/v1/repo/evals":                        accessViewer,
	"GET /api/v1/repo/hotspots":                     accessViewer,
	"GET /api/v1/sessions":                          accessViewer,
	"GET /api/v1/sessions/{id}/transcript":          accessViewer,
	"GET /api/v1/issues":                            accessViewer,
	"GET /api/v1/issues/{identifier}":               accessViewer,
	"GET /api/v1/issues/{identifier}/logs":          accessViewer,
	"GET /api/v1/issues/{identifier}/log-stream":    accessViewer,
	"GET /api/v1/issues/{identifier}/sublogs":       accessViewer,
	"GET /api/v1/issues/{identifier}/sublog-stream": accessViewer,
	"GET /api/v1/issues/{identifier}/context":       accessViewer, // #215: redacted, never tool output
	"GET /api/v1/run-activity":                      accessViewer, // crew mode: tool names, counts and times only
	"GET /api/v1/issues/{identifier}/diff":          accessViewer, // #215: ?file= hunks need operator (handleIssueDiff)
	"GET /api/v1/issues/{identifier}/lanes":         accessViewer, // guardrails.lanes: finding text needs operator (lanesForScope)
	"GET /api/v1/issues/{identifier}/decisions":     accessViewer, // #218: redacted, bounded decision logs
	"GET /api/v1/issues/{identifier}/related":       accessViewer, // related work (manager.md §3): titles and links only, redacted
	"GET /api/v1/issues/{identifier}/attestations":  accessViewer, // signed checks: redacted at record time
	"GET /api/v1/issues/{identifier}/evidence":      accessViewer, // evidence report: redacted per scope (evidenceForScope)
	"GET /api/v1/issues/{identifier}/plan":          accessViewer, // planning: redacted when drafted
	"GET /api/v1/playbooks":                         accessViewer, // #218
	"GET /api/v1/knowledge":                         accessViewer, // project brief: redacted tracker text
	"GET /api/v1/task-templates":                    accessViewer, // #251
	"GET /api/v1/steering/phrases":                  accessViewer, // #218
	"GET /api/v1/logs/identifiers":                  accessViewer,
	"GET /api/v1/logs":                              accessViewer,
	"GET /api/v1/projects":                          accessViewer,
	"GET /api/v1/projects/filter":                   accessViewer,
	"GET /api/v1/tracker/scope":                     accessViewer,
	"GET /api/v1/tracker/labels":                    accessViewer,
	"GET /api/v1/tracker/users":                     accessViewer,
	"GET /api/v1/tracker/teams":                     accessViewer,
	"GET /api/v1/settings/models":                   accessViewer,
	"GET /api/v1/settings/reviewer":                 accessViewer,
	"GET /api/v1/settings/profiles":                 accessViewer, // commands redacted below admin
	"GET /api/v1/settings/schema":                   accessViewer,
	"GET /api/v1/settings/layers":                   accessViewer, // raw files and secrets redacted below admin
	"GET /api/v1/deps/analyze/{jobId}":              accessViewer,
	"GET /api/v1/rules":                             accessViewer,
	"GET /api/v1/rules/preview":                     accessViewer,
	"GET /api/v1/memory":                            accessViewer,
	"GET /api/v1/memory/recall":                     accessViewer, // #216: run-time ranking, redacted
	"GET /api/v1/skills/inventory":                  accessViewer,
	"GET /api/v1/skills/issues":                     accessViewer,
	"GET /api/v1/skills/analytics":                  accessViewer,
	"GET /api/v1/skills/analytics/recommendations":  accessViewer,
	"GET /api/v1/skills/profile-backends":           accessViewer,

	// Operator: run the fleet.
	"GET /api/v1/sessions/{id}/screen":                       accessOperator, // a live terminal pane
	"GET /api/v1/issues/{identifier}/activity":               accessOperator, // command lines, paths, remote addresses
	"POST /api/v1/sessions/{id}/message":                     accessOperator, // steering
	"POST /api/v1/sessions/{id}/terminal/ticket":             accessOperator, // #298: a read-only live terminal; "write" also needs admin + sessions.terminal_write
	"POST /api/v1/dispatch/pause":                            accessOperator,
	"POST /api/v1/dispatch/resume":                           accessOperator,
	"POST /api/v1/halt":                                      accessOperator, // #375
	"POST /api/v1/refresh":                                   accessOperator,
	"POST /api/v1/client-errors":                             accessOperator,
	"DELETE /api/v1/issues/{identifier}":                     accessOperator,
	"POST /api/v1/issues/{identifier}/cancel":                accessOperator,
	"POST /api/v1/issues/{identifier}/resume":                accessOperator,
	"POST /api/v1/issues/{identifier}/reanalyze":             accessOperator,
	"POST /api/v1/issues/{identifier}/terminate":             accessOperator,
	"POST /api/v1/issues/{identifier}/ai-review":             accessOperator,
	"PATCH /api/v1/issues/{identifier}/state":                accessOperator,
	"POST /api/v1/issues/{identifier}/profile":               accessOperator,
	"POST /api/v1/issues/{identifier}/backend":               accessOperator,
	"POST /api/v1/issues/{identifier}/provide-input":         accessOperator,
	"POST /api/v1/issues/{identifier}/dismiss-input":         accessOperator,
	"POST /api/v1/issues/{identifier}/comment":               accessOperator,
	"POST /api/v1/issues/{identifier}/deps-override":         accessOperator,
	"POST /api/v1/issues/{identifier}/playbook":              accessOperator, // #218: per-issue playbook override
	"POST /api/v1/tasks":                                     accessOperator, // #251: New task (creates an issue, may dispatch)
	"PUT /api/v1/tasks/{identifier}/instructions":            accessOperator, // #251: until the task starts
	"POST /api/v1/tasks/{identifier}/skip-plan":              accessOperator, // Create and plan: start the task without a plan
	"POST /api/v1/attachments":                               accessOperator, // a file for a task or a plan round, staged
	"DELETE /api/v1/attachments/{id}":                        accessOperator, // a staged upload
	"GET /api/v1/issues/{identifier}/attachments":            accessOperator, // names, types and sizes: operator like the files
	"GET /api/v1/issues/{identifier}/attachments/{id}":       accessOperator, // a file can hold anything the operator pasted
	"POST /api/v1/issues/{identifier}/review-comments":       accessOperator, // #238: to the running agent or the PR
	"POST /api/v1/issues/{identifier}/pr-review":             accessOperator, // #238: one GitHub review, never merges
	"POST /api/v1/issues/{identifier}/review-continue":       accessOperator, // the draft review to the agent: steer, or queue for the next run
	"POST /api/v1/issues/{identifier}/plan":                  accessOperator, // planning: runs the planner agent
	"POST /api/v1/issues/{identifier}/plan/continue":         accessOperator, // planning: the conversation's next round (runs the planner)
	"POST /api/v1/issues/{identifier}/plan/approve":          accessOperator, // planning: queues the plan for the next run and dispatches
	"POST /api/v1/issues/{identifier}/plan/split":            accessOperator, // planning: creates one tracker sub-issue per step
	"DELETE /api/v1/issues/{identifier}/plan":                accessOperator, // planning
	"POST /api/v1/repo/readiness/verify-skill-issue":         accessOperator, // #218: creates a tracker issue
	"DELETE /api/v1/issues/{identifier}/deps-override":       accessOperator,
	"POST /api/v1/issues/{identifier}/failures/ack":          accessOperator,
	"DELETE /api/v1/issues/{identifier}/logs":                accessOperator,
	"DELETE /api/v1/issues/{identifier}/sublogs":             accessOperator,
	"DELETE /api/v1/issues/{identifier}/sublogs/{sessionId}": accessOperator,
	"DELETE /api/v1/logs":                                    accessOperator,
	"POST /api/v1/backend-health/clear":                      accessOperator,
	"POST /api/v1/outbox/{id}/retry":                         accessOperator,
	"DELETE /api/v1/outbox/{id}":                             accessOperator,
	"POST /api/v1/tracker/filter/preview":                    accessOperator, // read-only, but a POST
	"POST /api/v1/deps/analyze":                              accessOperator,
	"DELETE /api/v1/deps/analyze/{jobId}":                    accessOperator,
	"POST /api/v1/memory":                                    accessOperator,
	"PUT /api/v1/memory/{id}":                                accessOperator,
	"DELETE /api/v1/memory/{id}":                             accessOperator,
	"POST /api/v1/memory/{id}/pin":                           accessOperator,
	"POST /api/v1/memory/{id}/promote":                       accessOperator,
	"POST /api/v1/memory/{id}/approve":                       accessOperator,
	"POST /api/v1/memory/{id}/reject":                        accessOperator,
	"POST /api/v1/knowledge/refresh":                         accessOperator, // project brief
	"POST /api/v1/knowledge/{slug}/approve":                  accessOperator, // project brief: the proposal becomes the brief
	"POST /api/v1/knowledge/{slug}/reject":                   accessOperator, // project brief
	"POST /api/v1/memory/{id}/enforcement/accept":            accessOperator, // #217: creates an Enforce: issue
	"POST /api/v1/memory/{id}/enforcement/dismiss":           accessOperator, // #217
	"POST /api/v1/skills/scan":                               accessOperator,
	"POST /api/v1/skills/check-refs":                         accessOperator, // read-only, but a POST

	// #389: clears one needs-person item; the issue's runs are not touched.
	"POST /api/v1/issues/{identifier}/needs-person/{key}/dismiss": accessOperator,
	// #387: answers one needs-person item and posts the answer on the
	// issue; the issue's runs are not touched.
	"POST /api/v1/issues/{identifier}/needs-person/{key}/answer": accessOperator,

	// Admin: configuration, tokens, tmux control, destructive maintenance.
	"POST /api/v1/sessions":                                        accessAdmin, // starts a tmux session
	"DELETE /api/v1/sessions/{id}":                                 accessAdmin,
	"POST /api/v1/sessions/{id}/stop":                              accessAdmin, // graceful / force stop
	"POST /api/v1/sessions/{id}/keys":                              accessAdmin,
	"GET /api/v1/tokens":                                           accessAdmin,
	"POST /api/v1/tokens":                                          accessAdmin,
	"DELETE /api/v1/tokens/{id}":                                   accessAdmin,
	"POST /api/v1/tokens/{id}/rotate":                              accessAdmin,
	"PUT /api/v1/projects/filter":                                  accessAdmin,
	"PUT /api/v1/tracker/scope":                                    accessAdmin,
	"DELETE /api/v1/workspaces":                                    accessAdmin,
	"POST /api/v1/settings/inline-input":                           accessAdmin,
	"POST /api/v1/settings/workers":                                accessAdmin,
	"POST /api/v1/settings/workspace/auto-clear":                   accessAdmin,
	"POST /api/v1/settings/deps-analysis-mode":                     accessAdmin,
	"POST /api/v1/settings/models/refresh":                         accessAdmin,
	"PUT /api/v1/settings/reviewer":                                accessAdmin,
	"PUT /api/v1/settings/profiles/{name}":                         accessAdmin,
	"DELETE /api/v1/settings/profiles/{name}":                      accessAdmin,
	"PUT /api/v1/settings/automations":                             accessAdmin,
	"POST /api/v1/automations/{id}/test":                           accessAdmin,
	"PUT /api/v1/settings/tracker/states":                          accessAdmin,
	"PUT /api/v1/settings/tracker/failed-state":                    accessAdmin,
	"PUT /api/v1/settings/agent/max-retries":                       accessAdmin,
	"PUT /api/v1/settings/agent/max-switches-per-issue-per-window": accessAdmin,
	"PUT /api/v1/settings/agent/switch-window-hours":               accessAdmin,
	"POST /api/v1/settings/ssh-hosts":                              accessAdmin,
	"DELETE /api/v1/settings/ssh-hosts/{host}":                     accessAdmin,
	"PUT /api/v1/settings/dispatch-strategy":                       accessAdmin,
	"PUT /api/v1/settings/layers/{layer}":                          accessAdmin,
	"PUT /api/v1/rules/{layer}":                                    accessAdmin,
	"POST /api/v1/memory/{id}/promote-to-rule":                     accessAdmin, // #217: writes a rules layer, like PUT /rules/{layer}
	"POST /api/v1/skills/fix":                                      accessAdmin, // writes skill files
	"POST /api/v1/task-templates/{name}":                           accessAdmin, // #251: writes .itervox/tasks/
	"PUT /api/v1/task-templates/{name}":                            accessAdmin, // #251
	"DELETE /api/v1/task-templates/{name}":                         accessAdmin, // #251
}

// scopedRouteScope returns the token scope the route method+pattern
// requires. declared is false for a route missing from routeScopes, and for
// a public or agent-grant route (which never belongs behind the bearer
// group): both are refused by scopeMiddleware.
func scopedRouteScope(method, pattern string) (apitokens.Scope, bool) {
	access, ok := routeScopes[method+" "+pattern]
	if !ok {
		return "", false
	}
	scope := apitokens.Scope(access)
	if !scope.Valid() {
		return "", false
	}
	return scope, true
}

// RouteScopes returns the route scope table as "METHOD pattern" → access
// ("viewer", "operator", "admin", "public", "agent_grant" or "ticket"), the body of
// GET /api/v1/route-scopes. The hub (#228) checks a hub token against it
// before proxying a request to this daemon. A copy: callers cannot change
// the table.
func RouteScopes() map[string]string {
	out := make(map[string]string, len(routeScopes))
	for k, v := range routeScopes {
		out[k] = string(v)
	}
	return out
}

// handleRouteScopes serves GET /api/v1/route-scopes (viewer, #228).
func (s *Server) handleRouteScopes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"routes": RouteScopes()})
}
