package prwatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// #390 — a failing check is compared with the same check on the head of the
// PR's base branch. A check that fails there too did not fail because of the
// pull request: the orchestrator starts no fix run for it (unless the rule
// asks to run anyway) and the event says so (Event.BaseAlsoFailing). The
// base head is read through the same client and credential as the PR head.
//
// Fail closed toward today's behaviour: any read that fails, a base check
// that has not run or is still running, or a PR whose base is unknown makes
// BaseAlsoFailing false, and the event is judged as before.

// Reasons a base read gives no answer although the request succeeded.
var (
	errNoBaseRef    = errors.New("prwatch: the pull request names no base branch")
	errNoBranchHead = errors.New("prwatch: the base branch read returned no commit")
)

// baseCheckTTL is how long one base head's checks are reused: a poll that
// reports several failing checks of a PR reads the base once.
const baseCheckTTL = 2 * time.Minute

// failingConclusions are the conclusions (check runs) and states (commit
// statuses) that mean a check failed.
var failingConclusions = []string{"failure", "timed_out", "error"}

// checkFailed reports whether a check's conclusion is a failure.
func checkFailed(conclusion string) bool {
	return slices.Contains(failingConclusions, strings.ToLower(conclusion))
}

// baseCheckRead is one read of a base head's completed checks: name (lower
// case) → whether it failed.
type baseCheckRead struct {
	at     time.Time
	failed map[string]bool
}

// emit hands ev on, first comparing a failing check with the base branch.
func (w *Watcher) emit(ctx context.Context, ev Event) {
	if ev.Kind == CheckCompleted && checkFailed(ev.Conclusion) {
		ev.BaseSHA, ev.BaseAlsoFailing = w.baseCheckFails(ctx, ev)
	}
	w.cfg.Emit(ctx, ev)
}

// baseCheckFails reads the check ev names on the head of its PR's base
// branch: the base head and whether the check failed there.
func (w *Watcher) baseCheckFails(ctx context.Context, ev Event) (string, bool) {
	if w.cfg.Client == nil {
		return "", false
	}
	_, st, ok := w.managedFor(ev.PRURL)
	if !ok {
		return "", false
	}
	w.mu.Lock()
	ref, baseRef := st.ref, st.baseRef
	w.mu.Unlock()
	if baseRef == "" && ev.Source == SourcePoll {
		return "", false // the poll just read the PR, and it named no base
	}
	if baseRef == "" {
		pr, err := w.cfg.Client.PR(ctx, ref)
		if err == nil && pr.Base.Ref == "" {
			err = errNoBaseRef
		}
		if err != nil {
			w.baseReadFailed(ctx, ev, "reading the pull request's base branch", err)
			return "", false
		}
		baseRef = pr.Base.Ref
		w.mu.Lock()
		st.baseRef = baseRef
		w.mu.Unlock()
	}
	sha, err := w.cfg.Client.BranchHead(ctx, ref, baseRef)
	if err == nil && sha == "" {
		err = errNoBranchHead
	}
	if err != nil {
		w.baseReadFailed(ctx, ev, "reading the base branch head", err)
		return "", false
	}
	if sha == ev.HeadSHA {
		return sha, false // the check ran on the base head itself
	}
	read, err := w.baseChecksOn(ctx, ref, sha)
	if err != nil {
		w.baseReadFailed(ctx, ev, "reading the base branch head's checks", err)
		return sha, false
	}
	return sha, read.failed[strings.ToLower(ev.CheckName)]
}

// baseChecksOn reads (or reuses) the completed checks on sha: check runs and
// the newest status of each context.
func (w *Watcher) baseChecksOn(ctx context.Context, ref PRRef, sha string) (baseCheckRead, error) {
	key := strings.ToLower(ref.Host + "/" + ref.Owner + "/" + ref.Repo + "@" + sha)
	now := w.now()
	w.mu.Lock()
	if r, ok := w.baseChecks[key]; ok && now.Sub(r.at) < baseCheckTTL {
		w.mu.Unlock()
		return r, nil
	}
	w.mu.Unlock()
	runs, err := w.cfg.Client.CheckRuns(ctx, ref, sha)
	if err != nil {
		return baseCheckRead{}, err
	}
	statuses, err := w.cfg.Client.Statuses(ctx, ref, sha)
	if err != nil {
		return baseCheckRead{}, err
	}
	read := baseCheckRead{at: now, failed: map[string]bool{}}
	for _, r := range runs {
		if r.Status == "completed" && r.Conclusion != "" {
			name := strings.ToLower(r.Name)
			read.failed[name] = read.failed[name] || checkFailed(r.Conclusion)
		}
	}
	seen := map[string]bool{}
	for _, s := range statuses { // newest first: the first per context is current
		name := strings.ToLower(s.Context)
		if seen[name] {
			continue
		}
		seen[name] = true
		if statusCompleted(s.State) {
			read.failed[name] = read.failed[name] || checkFailed(s.State)
		}
	}
	w.mu.Lock()
	for k, r := range w.baseChecks { // bounded: expired reads go
		if now.Sub(r.at) >= baseCheckTTL {
			delete(w.baseChecks, k)
		}
	}
	w.baseChecks[key] = read
	w.mu.Unlock()
	return read, nil
}

func (w *Watcher) baseReadFailed(ctx context.Context, ev Event, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	slog.Warn("pr events: comparing a failing check with the base branch failed; the event is judged as before",
		"pr_url", ev.PRURL, "check", ev.CheckName, "step", what, "error", err)
}
