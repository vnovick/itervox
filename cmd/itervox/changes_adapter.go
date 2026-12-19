package main

import (
	"context"
	"errors"

	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/sysmon"
	"github.com/vnovick/itervox/internal/workspace"
)

// changesAdapter backs the run-context and diff endpoints (#215) with the
// orchestrator. RunContext reads the published snapshot; Diff, FileDiff and
// Handoffs run git / read files in the HTTP handler's goroutine, never on
// the event loop.
type changesAdapter struct {
	orch *orchestrator.Orchestrator
	// mon is the run monitor (system visibility); nil without it.
	mon *sysmon.Monitor
}

func (c changesAdapter) RunContext(identifier string) (server.RunContextRow, bool) {
	v, ok := c.orch.RunContext(identifier)
	if !ok {
		return server.RunContextRow{}, false
	}
	row := runContextRow(v)
	row.Resources = runUsageFor(c.mon, identifier, v.RunID)
	return row, true
}

// RunActivities is every running run's activity, from the published
// snapshot (no git).
func (c changesAdapter) RunActivities() []server.RunActivityRow {
	acts := c.orch.RunActivities()
	rows := make([]server.RunActivityRow, 0, len(acts))
	for _, a := range acts {
		rows = append(rows, server.RunActivityRow{
			Identifier: a.Identifier, RunID: a.RunID, Kind: a.Kind, LastTool: a.LastTool,
			LastToolAt: a.LastToolAt, UpdatedAt: a.UpdatedAt, Subagents: a.Subagents,
		})
	}
	return rows
}

func runContextRow(v orchestrator.RunContextView) server.RunContextRow {
	row := server.RunContextRow{
		RunID: v.RunID, Live: v.Live, Kind: v.Kind, Profile: v.ProfileName, Backend: v.Backend,
		StartedAt: v.StartedAt, FinishedAt: v.FinishedAt, Outcome: v.Outcome, UpdatedAt: v.UpdatedAt,
		BaseBranch: v.BaseBranch, CurrentStep: v.CurrentStep, ToolCalls: v.ToolCalls,
		TurnCount: v.TurnCount, InputTokens: v.InputTokens, OutputTokens: v.OutputTokens, TotalTokens: v.TotalTokens,
		PendingInput: v.PendingInput, PendingApproval: v.PendingApproval, PendingRunID: v.PendingRunID, QueuedSteers: v.QueuedSteers,
		PendingReasons:  v.PendingReasons,
		Steers:          make([]server.RunSteerRow, 0, len(v.Steers)),
		GuardrailBlocks: v.GuardrailBlocks, LastGuardrailKind: v.LastGuardrailKind,
		Playbook:   v.Playbook, // #218
		Suggestion: suggestionView(v.Suggestion),
	}
	if v.LastToolName != "" {
		row.LastToolCall = &server.RunToolCall{Name: v.LastToolName, Target: v.LastToolTarget, At: v.LastToolAt}
	}
	for _, s := range v.Steers {
		row.Steers = append(row.Steers, server.RunSteerRow{Text: s.Text, At: s.At, Delivery: s.Delivery})
	}
	return row
}

func (c changesAdapter) Diff(ctx context.Context, identifier, base string) (server.DiffResponse, error) {
	sum, err := c.orch.WorktreeDiff(ctx, identifier, base)
	if err != nil {
		return server.DiffResponse{}, mapChangesErr(err)
	}
	resp := server.DiffResponse{Base: sum.Base, MergeBase: sum.MergeBase, Truncated: sum.Truncated,
		Files: make([]server.DiffFileRow, 0, len(sum.Files))}
	for _, f := range sum.Files {
		resp.Files = append(resp.Files, diffFileRow(f))
	}
	return resp, nil
}

func (c changesAdapter) FileDiff(ctx context.Context, identifier, base, file string) (server.FileDiffResponse, error) {
	fd, err := c.orch.WorktreeFileDiff(ctx, identifier, base, file)
	if err != nil {
		return server.FileDiffResponse{}, mapChangesErr(err)
	}
	return server.FileDiffResponse{File: diffFileRow(fd.DiffFile), Patch: fd.Patch, Truncated: fd.Truncated,
		Bytes: fd.Bytes, MaxBytes: orchestrator.FileDiffMaxBytes}, nil
}

func (c changesAdapter) Handoffs(identifier string) []server.HandoffRow {
	refs := c.orch.Handoffs(identifier)
	rows := make([]server.HandoffRow, 0, len(refs))
	for _, h := range refs {
		rows = append(rows, server.HandoffRow{Title: h.Title, Path: h.Path, Partial: h.Partial})
	}
	return rows
}

// Lanes is the issue's Lanes view (server.LanesClient): git in the HTTP
// handler's goroutine, State through Snapshot.
func (c changesAdapter) Lanes(ctx context.Context, identifier string) (server.LanesResponse, error) {
	v, err := c.orch.WorktreeLanes(ctx, identifier)
	if err != nil {
		return server.LanesResponse{}, mapChangesErr(err)
	}
	resp := server.LanesResponse{Base: v.Base, MergeBase: v.MergeBase, Enforced: v.Enforced, Lane: v.Lane,
		Truncated: v.Truncated, FindingsTruncated: v.FindingsTruncated, Reasons: v.Reasons, ReasonsTotal: v.ReasonsTotal,
		ApprovalPending: v.ApprovalPending, Files: make([]server.LaneFileRow, 0, len(v.Files))}
	for _, f := range v.Files {
		resp.Files = append(resp.Files, server.LaneFileRow{DiffFileRow: diffFileRow(f.DiffFile), Lane: f.Lane, Rule: f.Rule, Findings: f.Findings})
	}
	if v.PushLane != nil {
		resp.RecordedLane = v.PushLane.Lane
	}
	if s := v.Split; s != nil {
		resp.Split = &server.StackSplitRow{Order: s.Order, Reason: s.Reason,
			CodeFiles: append([]string{}, s.CodeFiles...), CodeFilesTotal: s.CodeFilesTotal,
			PipelineFiles: append([]string{}, s.PipelineFiles...), PipelineFilesTotal: s.PipelineFilesTotal,
			CodeLane: s.CodeLane, LowerBranch: s.LowerBranch, UpperBranch: s.UpperBranch,
			LowerPR: s.LowerPR, LowerPRURL: s.LowerPRURL, UpperPRURL: s.UpperPRURL, DecidedAt: s.DecidedAt}
	}
	return resp, nil
}

// WorkspacePort is the issue workspace's ITERVOX_PORT (#250).
func (c changesAdapter) WorkspacePort(identifier string) int {
	return c.orch.WorkspacePort(identifier)
}

func diffFileRow(f workspace.DiffFile) server.DiffFileRow {
	return server.DiffFileRow{Path: f.Path, Status: f.Status, Additions: f.Additions, Deletions: f.Deletions, Binary: f.Binary}
}

// mapChangesErr maps orchestrator / workspace diff errors onto the
// server's sentinels; anything else passes through (500, or 504 on a
// deadline).
func mapChangesErr(err error) error {
	switch {
	case errors.Is(err, orchestrator.ErrNoWorktree):
		return server.ErrNoWorktree
	case errors.Is(err, orchestrator.ErrBadDiffBase):
		return server.ErrBadDiffBase
	case errors.Is(err, workspace.ErrDiffBaseNotFound):
		return server.ErrDiffBaseNotFound
	case errors.Is(err, workspace.ErrDiffFileNotChanged):
		return server.ErrDiffFileNotChanged
	}
	return err
}
