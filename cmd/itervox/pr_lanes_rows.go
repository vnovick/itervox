package main

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// pr_lanes_rows.go — PR lanes and needs-person items (#389) on the API:
// the snapshot's rows and the dismiss action. Both read the orchestrator's
// published snapshot; the dismissal goes through its event loop.

// needsPersonRows maps the needs-person items to their snapshot rows,
// oldest first (ties by identifier, then key). A dismissed item has no row.
func needsPersonRows(items map[string]orchestrator.NeedsPersonItem) []server.NeedsPersonRow {
	if len(items) == 0 {
		return nil
	}
	rows := make([]server.NeedsPersonRow, 0, len(items))
	for _, it := range items {
		if it.Hidden() { // dismissed or answered
			continue
		}
		rows = append(rows, server.NeedsPersonRow{Key: it.Key, Identifier: it.Identifier, Kind: it.Kind, Text: it.Text,
			RunID: it.RunID, Answer: it.Answer, AnswerPending: it.AnswerPending, AnswerError: it.AnswerError, PRURL: it.PRURL, HeadSHA: it.HeadSHA, RaisedAt: it.RaisedAt, Source: it.Source})
	}
	if len(rows) == 0 {
		return nil
	}
	slices.SortFunc(rows, func(a, b server.NeedsPersonRow) int {
		return cmp.Or(a.RaisedAt.Compare(b.RaisedAt), strings.Compare(a.Identifier, b.Identifier), strings.Compare(a.Key, b.Key))
	})
	return rows
}

// prLaneRows maps the PR lanes to their read-only snapshot rows, by lane
// then pull request.
func prLaneRows(lanes map[string]orchestrator.PRLane) []server.PRLaneRow {
	if len(lanes) == 0 {
		return nil
	}
	rows := make([]server.PRLaneRow, 0, len(lanes))
	for _, l := range lanes {
		rows = append(rows, server.PRLaneRow{Lane: l.Lane, PRURL: l.PRURL, Identifier: l.Identifier,
			Pending: len(l.Pending), RunID: l.RunID, Queued: l.QueueID != "",
			Rounds: maps.Clone(l.Rounds), RoundsTotal: l.RoundsTotal, LastHead: l.LastHead, OwnHead: l.OwnHead,
			RunsOnHead: prLaneRunsOnLastHead(l), CappedEvents: l.CappedEvents, OncePerHeadSkips: l.OncePerHeadSkips,
			PendingDropped: l.PendingDropped, UpdatedAt: l.UpdatedAt})
	}
	slices.SortFunc(rows, func(a, b server.PRLaneRow) int {
		return cmp.Or(strings.Compare(a.Lane, b.Lane), strings.Compare(a.PRURL, b.PRURL))
	})
	return rows
}

// prLaneRunsOnLastHead is how many of the lane's runs started on the
// newest head it saw.
func prLaneRunsOnLastHead(l orchestrator.PRLane) int {
	if l.LastRunAt.IsZero() || l.LastRunHead != l.LastHead {
		return 0
	}
	return l.RunsOnHead
}

// DismissNeedsPerson implements server.NeedsPersonDismisser (#389).
func (a *orchestratorAdapter) DismissNeedsPerson(identifier, key string) error {
	err := a.orch.DismissNeedsPerson(identifier, key)
	if errors.Is(err, orchestrator.ErrNeedsPersonNotFound) {
		return server.ErrNeedsPersonNotFound
	}
	return mapIssueControlErr(err)
}

// AnswerNeedsPerson implements server.NeedsPersonAnswerer (#387).
func (a *orchestratorAdapter) AnswerNeedsPerson(identifier, key, answer string) error {
	err := a.orch.AnswerNeedsPerson(identifier, key, answer)
	switch {
	case errors.Is(err, orchestrator.ErrNeedsPersonNotFound):
		return server.ErrNeedsPersonNotFound
	case errors.Is(err, orchestrator.ErrNeedsPersonAnswer):
		return server.ErrNeedsPersonAnswer
	case errors.Is(err, orchestrator.ErrNeedsPersonAnswerPending):
		return server.ErrNeedsPersonAnswerPending
	}
	return mapIssueControlErr(err)
}
