package orchestrator

import (
	"context"
	"time"

	"github.com/vnovick/itervox/internal/workspace"
)

// run_pr_heads.go — what a run did to its pull request's branch, measured
// by its worker (#389). A PR lane counts a round, and tells itervox's own
// pushes from a person's, from these measurements: the branch head on the
// remote before the run's first turn and at its exit, and the commits the
// run made. Every exit carries them, whatever its outcome, so a run that
// pushed and then failed, stalled or asked for input is still known to have
// pushed. Worker goroutine only: git runs through gitexec in the run's
// worktree, never on the event loop.

// maxRunOwnHeads bounds the commits an exit lists as the run's own.
const maxRunOwnHeads = 32

// runPRHeadsTimeout bounds the exit's git reads. They are local (a
// remote-tracking ref and rev-list); the bound only keeps a wedged git from
// holding the exit, which is read on a context detached from the worker's,
// already cancelled when a stop ended the run.
const runPRHeadsTimeout = 10 * time.Second

// runPRStart is what the worker measured before the run's first turn: the
// pull request, the worktree and branch, the branch head on the remote and
// the worktree's HEAD.
type runPRStart struct {
	prURL, wsPath, branch string
	remoteHead, localHead string
}

// recordRunPRStart measures the run's branch before its first turn and
// keeps it on the run's handle for its exit. prURL is the pull request the
// run continues, "" when it found none (an input-required resume and a
// forced re-analysis skip the detection): its exit's heads are then matched
// to the issue's lanes by issue. Only with pr_lanes configured (the lanes
// are the only reader). Worker goroutine only.
func (o *Orchestrator) recordRunPRStart(ctx context.Context, prURL, wsPath, branch string) {
	if o.cfg == nil || len(o.cfg.PRLanes) == 0 || wsPath == "" || branch == "" {
		return
	}
	h := runFrom(ctx)
	if h == nil {
		return
	}
	h.prStart.Store(&runPRStart{
		prURL: prURL, wsPath: wsPath, branch: branch,
		remoteHead: workspace.RemoteHeadSHA(ctx, wsPath, branch),
		localHead:  workspace.LocalHeadSHA(ctx, wsPath),
	})
}

// measureRunPRExit fills the exit's pull request heads from the run's start
// and what the branch holds now: HeadPRURL, StartHeadSHA, HeadSHA (when the
// exit does not carry it already) and OwnHeads. Every outcome; a run that
// recorded no start (no pull request, no lanes) is left as it is. Worker
// goroutine only (deliverExit).
func measureRunPRExit(ctx context.Context, exit *RunEntry) {
	if exit == nil {
		return
	}
	h := runFrom(ctx)
	if h == nil {
		return
	}
	s := h.prStart.Load()
	if s == nil {
		return
	}
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runPRHeadsTimeout)
	defer cancel()
	exit.HeadPRURL, exit.StartHeadSHA = s.prURL, s.remoteHead
	if exit.HeadSHA == "" {
		exit.HeadSHA = workspace.RemoteHeadSHA(mctx, s.wsPath, s.branch)
	}
	exit.OwnHeads = workspace.CommitsSince(mctx, s.wsPath, s.localHead, maxRunOwnHeads)
}
