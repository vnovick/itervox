package server

import (
	"context"
	"time"

	"github.com/vnovick/itervox/internal/issueplan"
)

// plan_hotspots.go — failure hotspots before a run: the plan routes answer
// each step with the hotspot rows (#201, GET /api/v1/repo/hotspots) its
// files fall on. They read the hotspot job's latest result through the same
// RepoHotspotsFunc as the Repo page: it never runs git on the request path
// and never waits, and like a Repo page request it starts the background
// refresh when the result is older than the job's interval. Before the
// first result lands no step has matches and the plan says the hotspots
// are pending.

// Plan hotspot statuses (PlanHotspots.Status).
const (
	// PlanHotspotsReady: the steps were matched against a computed result.
	PlanHotspotsReady = "ready"
	// PlanHotspotsPending: no hotspots result was computed yet, so no step
	// has matches.
	PlanHotspotsPending = "pending"
)

// PlanResponse is a plan as the plan routes answer it: the plan, each step
// with the hotspot rows its files fall on, and which hotspots result they
// were matched against.
type PlanResponse struct {
	issueplan.Plan
	// Steps are Plan.Steps with their hotspot matches (this field hides
	// the embedded one in JSON).
	Steps []PlanStepResponse `json:"steps,omitempty"`
	// Hotspots is absent when the daemon serves no failure hotspots.
	Hotspots *PlanHotspots `json:"hotspots,omitempty"`
}

// PlanStepResponse is a plan step and the failure-hotspot rows its files
// fall on: a file's own row, else its folder's row, never a folder further
// up (issueplan.MatchHotspots).
type PlanStepResponse struct {
	issueplan.Step
	// Hotspots is absent when none of the step's files match a row.
	Hotspots []issueplan.HotspotMatch `json:"hotspots,omitempty"`
}

// PlanHotspots says which failure-hotspots result the steps were matched
// against.
type PlanHotspots struct {
	// Status is PlanHotspotsReady or PlanHotspotsPending.
	Status string `json:"status"`
	// GeneratedAt is when the result was computed; absent while pending.
	GeneratedAt *time.Time `json:"generatedAt,omitempty"`
}

// planHotspotMatches matches p's steps against the hotspot job's latest
// result. Both are nil when the daemon serves no hotspots.
func (s *Server) planHotspotMatches(ctx context.Context, p issueplan.Plan) (map[string][]issueplan.HotspotMatch, *PlanHotspots) {
	if s.repoHotspots == nil {
		return nil, nil
	}
	res := s.repoHotspots(ctx)
	if res.GeneratedAt == nil {
		return nil, &PlanHotspots{Status: PlanHotspotsPending}
	}
	at := *res.GeneratedAt
	return issueplan.MatchHotspots(p.Steps, planHotspotRows(res.Files), planHotspotRows(res.Directories)),
		&PlanHotspots{Status: PlanHotspotsReady, GeneratedAt: &at}
}

// planHotspotRows are the Repo page's rows as the plan matches them.
func planHotspotRows(rows []RepoHotspotRow) []issueplan.HotspotRow {
	out := make([]issueplan.HotspotRow, len(rows))
	for i, r := range rows {
		out[i] = issueplan.HotspotRow{Path: r.Path, Failed: r.Failed, Stalled: r.Stalled, ChangeRequests: r.ChangeRequests,
			InputRequests: r.InputRequests, Reverted: r.Reverted, Total: r.Total, Issues: r.Issues}
	}
	return out
}

// newPlanResponse is p with each step's matches and the hotspots status.
func newPlanResponse(p issueplan.Plan, matches map[string][]issueplan.HotspotMatch, hotspots *PlanHotspots) PlanResponse {
	resp := PlanResponse{Plan: p, Hotspots: hotspots}
	if len(p.Steps) > 0 {
		resp.Steps = make([]PlanStepResponse, len(p.Steps))
		for i, st := range p.Steps {
			resp.Steps[i] = PlanStepResponse{Step: st, Hotspots: matches[st.ID]}
		}
	}
	return resp
}

// planResponse is p as the plan routes answer it, matched against the
// hotspot job's latest result.
func (s *Server) planResponse(ctx context.Context, p issueplan.Plan) PlanResponse {
	matches, hotspots := s.planHotspotMatches(ctx, p)
	return newPlanResponse(p, matches, hotspots)
}
