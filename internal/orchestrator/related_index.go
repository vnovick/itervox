package orchestrator

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/prdetector"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/workspace"
)

// Related work (docs/design/manager.md §3). The index is built OFF the
// event loop, by one goroutine joined by relatedWg, into relatedCache — its
// own lock, NOT State:
//
//   - A build is asked for by a nudge (non-blocking, coalescing): at Run
//     start, after every successful tracker poll the event loop accepts
//     (which hands its issues over first), at every run's exit (handoffs
//     and diffs changed) and by NoteRelatedWorkChanged (plans, answers).
//     Builds are at least relatedRebuildGap apart.
//   - A build reads the published snapshot (running, retrying, paused and
//     waiting runs, the PR outcome ledger), the tracked issues
//     (RelatedSources.Issues when the tracker lists from this machine, else
//     what the polls returned), the plans (RelatedSources.Plans), each
//     known worktree's handoff titles and, for runs that are live or will
//     continue, their worktree diffs (git through workspace, bounded). A
//     build whose issue listing fails publishes nothing: the last index
//     stays.
//   - startRun and the related route only read the cache (relatedQueryFor,
//     related.Index.Select): an index that is not built yet gives no block,
//     never a wait.
//
// related.* is load-time config (not in the cfgMu allowlist).

// relatedRebuildGap is the least time between two index builds.
var relatedRebuildGap = 30 * time.Second

// Bounds of one build.
const (
	// relatedReadTimeout bounds the issue listing of one build.
	relatedReadTimeout = 30 * time.Second
	// relatedDiffTimeout bounds one worktree's diff.
	relatedDiffTimeout = 10 * time.Second
	// maxRelatedDiffs bounds the worktrees one build diffs.
	maxRelatedDiffs = 32
	// maxRelatedHandoffWorktrees bounds the worktrees whose handoff titles
	// one build reads.
	maxRelatedHandoffWorktrees = 200
	// maxRelatedPolled bounds the polled issues the cache keeps.
	maxRelatedPolled = 2000
)

// RelatedSources are the related-work index's inputs from outside the
// orchestrator, set by cmd/itervox before Run (SetRelatedSources). Issues
// and Plans are called on the index goroutine, never the event loop; nil
// means none.
type RelatedSources struct {
	// Issues lists every tracked issue from data on this machine (the
	// tracker store, local issue files): no tracker request. Nil: the index
	// covers the issues the polls returned.
	Issues func(ctx context.Context) ([]domain.Issue, error)
	// Plans lists the issues' plans (.itervox/plans/).
	Plans func() []related.Plan
	// Answers finds answered questions that match an issue (the answers
	// log, manager.md §4.2; cmd/itervox wires relatedAnswers). Unlike the
	// other sources it is called at dispatch, on the event loop, so it must
	// answer from memory (see related.AnswerSource).
	Answers related.AnswerSource
}

// SetRelatedSources sets the index's outside inputs. Must be called before
// Run.
func (o *Orchestrator) SetRelatedSources(s RelatedSources) { o.relatedSources = s }

// relatedCache holds the built related-work index and the issues the last
// poll returned. Safe for concurrent use; not State.
type relatedCache struct {
	mu     sync.RWMutex
	idx    *related.Index
	polled []domain.Issue
	// nudge asks the index goroutine for a build; buffered so asks made
	// before the build coalesce.
	nudgeOnce sync.Once
	nudge     chan struct{}
	// unreadWarned is when the related route last warned that the tracker
	// did not answer for an issue (warnUnread).
	warnMu       sync.Mutex
	unreadWarned map[string]time.Time
}

// relatedUnreadWarnEvery is how often, per issue, the related route warns
// that the tracker did not answer for it: a dashboard asking about the
// issue during a tracker outage logs once a minute, not on every request.
const relatedUnreadWarnEvery = time.Minute

// warnUnread logs that the tracker did not answer for identifier, at most
// once per relatedUnreadWarnEvery per issue (the record starts over past
// 256 issues).
func (c *relatedCache) warnUnread(identifier string, err error, now time.Time) {
	c.warnMu.Lock()
	if last, ok := c.unreadWarned[identifier]; ok && now.Sub(last) < relatedUnreadWarnEvery {
		c.warnMu.Unlock()
		return
	}
	if c.unreadWarned == nil || len(c.unreadWarned) >= 256 {
		c.unreadWarned = map[string]time.Time{}
	}
	c.unreadWarned[identifier] = now
	c.warnMu.Unlock()
	slog.Warn("orchestrator: related work: the tracker did not answer for the issue; serving the links known locally",
		"identifier", identifier, "error", logging.RedactString(err.Error()))
}

// nudgeCh is the build-request channel, made on first use.
func (c *relatedCache) nudgeCh() chan struct{} {
	c.nudgeOnce.Do(func() { c.nudge = make(chan struct{}, 1) })
	return c.nudge
}

// index is the latest built index, nil before the first build.
func (c *relatedCache) index() *related.Index {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.idx
}

// set replaces the built index.
func (c *relatedCache) set(idx *related.Index) {
	c.mu.Lock()
	c.idx = idx
	c.mu.Unlock()
}

// setPolled keeps the issues a successful poll returned.
func (c *relatedCache) setPolled(issues []domain.Issue) {
	c.mu.Lock()
	c.polled = slices.Clone(issues[:min(len(issues), maxRelatedPolled)])
	c.mu.Unlock()
}

// polledIssues are the issues the last successful poll returned.
func (c *relatedCache) polledIssues() []domain.Issue {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.polled)
}

// relatedOn reports whether related work is configured on.
func (o *Orchestrator) relatedOn() bool { return o != nil && o.cfg != nil && o.cfg.Related.Enabled }

// nudgeRelated asks for an index build soon. Non-blocking; safe from any
// goroutine; a no-op when the feature is off.
func (o *Orchestrator) nudgeRelated() {
	if !o.relatedOn() {
		return
	}
	select {
	case o.relatedIdx.nudgeCh() <- struct{}{}:
	default:
	}
}

// NoteRelatedWorkChanged tells the related-work index that something it
// reads changed outside the orchestrator (a plan was saved, a question was
// answered): it is rebuilt soon. Non-blocking; safe from any goroutine.
func (o *Orchestrator) NoteRelatedWorkChanged() { o.nudgeRelated() }

// noteRelatedPoll asks for a build after a successful poll, handing the
// poll's issues to the index when no issue listing is wired (with one, the
// listing holds them already). The event loop calls it for a poll it
// accepted (applyTrackerPoll), so a late poll the watchdog gave up on never
// replaces a newer one's issues: a brief lock and a copy, no I/O.
func (o *Orchestrator) noteRelatedPoll(res *trackerPollResult) {
	if !o.relatedOn() || res == nil || !res.FetchRan || res.FetchErr != nil {
		return
	}
	if o.relatedSources.Issues == nil {
		o.relatedIdx.setPolled(res.Issues)
	}
	o.nudgeRelated()
}

// startRelatedIndex starts the index goroutine (joined by relatedWg) when
// the feature is on, and asks for the first build. Run only.
func (o *Orchestrator) startRelatedIndex(ctx context.Context) {
	if !o.relatedOn() {
		return
	}
	goSafe(&o.relatedWg, "related-index", "", func() { o.runRelatedIndex(ctx) }, nil)
	o.nudgeRelated()
}

// runRelatedIndex builds the index on each nudge, builds at least
// relatedRebuildGap apart, until ctx ends. The index goroutine only.
func (o *Orchestrator) runRelatedIndex(ctx context.Context) {
	nudge := o.relatedIdx.nudgeCh()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-nudge:
		}
		if wait := relatedRebuildGap - time.Since(last); !last.IsZero() && wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		select { // a nudge made while waiting is covered by this build
		case <-nudge:
		default:
		}
		last = time.Now()
		o.buildRelatedIndexOnce(ctx)
	}
}

// buildRelatedIndexOnce builds and publishes the index; a panic is
// recovered and logged, and the goroutine keeps serving nudges. A build
// whose issue listing fails publishes nothing: the last index stays (none
// before the first build) until a build lists again. With embeddings
// (related_embed.go) the first build reads the vector cache file; every
// build publishes the index with the vectors already cached, then embeds
// what they miss, publishes again, and writes the file when the cache
// changed.
func (o *Orchestrator) buildRelatedIndexOnce(ctx context.Context) {
	defer RecoverGoroutine("related-index-build", "", nil)
	r := o.relatedEmb
	if r != nil {
		r.load.Do(r.loadFile)
	}
	started := time.Now()
	c, err := o.relatedCorpus(ctx, started)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Warn("orchestrator: related-work index could not list the tracked issues; keeping the last index",
			"error", logging.RedactString(err.Error()))
		return
	}
	idx := related.Build(c)
	if r == nil {
		o.relatedIdx.set(idx)
		logRelatedBuild(idx, started)
		return
	}
	o.relatedIdx.set(idx.WithVectors(r.lookup))
	if r.embedMissing(ctx, idx.Embeddable()) && ctx.Err() == nil {
		o.relatedIdx.set(idx.WithVectors(r.lookup))
	}
	logRelatedBuild(o.relatedIdx.index(), started)
	r.saveFile()
}

// logRelatedBuild logs a published build at debug level.
func logRelatedBuild(idx *related.Index, started time.Time) {
	vectors, centered := idx.Vectors()
	slog.Debug("orchestrator: related-work index built", "issues", idx.Len(), "vectors", vectors,
		"centered", centered, "took", time.Since(started).String())
}

// relatedCorpus gathers what the index is built from. Off the loop: reads
// the snapshot, the tracker's local listing, the plans, worktree handoffs
// and diffs. It returns the listing's error at once: without the tracked
// issues the index would hold only the running ones.
func (o *Orchestrator) relatedCorpus(ctx context.Context, now time.Time) (related.Corpus, error) {
	snap := o.Snapshot()
	_, terminal, _ := o.TrackerStatesCfg()
	byID := map[string]domain.Issue{}
	if list := o.relatedSources.Issues; list != nil {
		rctx, cancel := context.WithTimeout(ctx, relatedReadTimeout)
		issues, err := list(rctx)
		cancel()
		if err != nil {
			return related.Corpus{}, err
		}
		for _, is := range issues {
			byID[is.Identifier] = is
		}
	}
	for _, is := range o.relatedIdx.polledIssues() {
		if _, ok := byID[is.Identifier]; !ok {
			byID[is.Identifier] = is
		}
	}
	for _, r := range snap.Running {
		if r == nil {
			continue
		}
		if _, ok := byID[r.Issue.Identifier]; !ok {
			byID[r.Issue.Identifier] = r.Issue
		}
	}
	// Bounded before multiplying (config caps it at load, a cfg built in
	// code is capped here), so the age limit never wraps.
	maxAge := time.Duration(min(o.cfg.Related.MaxAgeDays, config.MaxRelatedMaxAgeDays)) * 24 * time.Hour
	c := related.Corpus{
		Now:      now,
		MaxAge:   maxAge,
		Handoffs: map[string][]string{},
		Diffs:    map[string][]string{},
	}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		c.Issues = append(c.Issues, relatedIssue(byID[id], terminal))
	}
	if plans := o.relatedSources.Plans; plans != nil {
		for _, p := range plans() {
			p.Files = relatedFiles(p.Files)
			c.Plans = append(c.Plans, p)
		}
	}
	for _, pr := range snap.PROutcomes {
		c.PRs = append(c.PRs, related.PR{Identifier: pr.Identifier, URL: pr.PRURL, Number: prdetector.PRNumber(pr.PRURL),
			State: pr.State, UpdatedAt: pr.UpdatedAt})
	}
	for _, id := range relatedHandoffWorktrees(snap, o.RunHistory()) {
		for _, h := range o.Handoffs(id) {
			// A finished run's own heading says what it changed; a file
			// without one is titled by its name, which says nothing.
			if !h.Partial && h.Title != path.Base(h.Path) {
				c.Handoffs[id] = append(c.Handoffs[id], h.Title)
			}
		}
	}
	for _, id := range relatedContinuingWork(snap) {
		if ctx.Err() != nil {
			break
		}
		dctx, cancel := context.WithTimeout(ctx, relatedDiffTimeout)
		sum, err := o.WorktreeDiff(dctx, id, "")
		timedOut := dctx.Err() != nil
		cancel()
		if err != nil {
			// No worktree yet, or no base to diff against, is expected.
			// Anything else (git failed, the diff timed out) leaves the
			// run's files out of file overlap, so it is logged.
			if ctx.Err() == nil && !errors.Is(err, ErrNoWorktree) && !errors.Is(err, workspace.ErrDiffBaseNotFound) {
				slog.Warn("orchestrator: related-work index could not diff a worktree; its files are left out",
					"identifier", id, "timed_out", timedOut, "error", logging.RedactString(err.Error()))
			}
			continue
		}
		files := make([]string, 0, len(sum.Files))
		for _, f := range sum.Files {
			files = append(files, f.Path)
		}
		c.Diffs[id] = relatedFiles(files)
	}
	return c, nil
}

// relatedIssue is a tracker issue as the index holds it. Its time is its
// update time, else its creation time (a tracker that sends no update time),
// the way research dates an issue.
func relatedIssue(is domain.Issue, terminal []string) related.Issue {
	out := related.Issue{
		ID: is.ID, Identifier: is.Identifier, Title: is.Title, State: is.State,
		Terminal: domain.IsTerminalState(is.State, terminal),
	}
	if is.Description != nil {
		out.Description = *is.Description
	}
	if is.URL != nil {
		out.URL = *is.URL
	}
	if is.UpdatedAt != nil {
		out.UpdatedAt = *is.UpdatedAt
	} else if is.CreatedAt != nil {
		out.UpdatedAt = *is.CreatedAt
	}
	out.BlockedBy = relatedBlockers(is.BlockedBy)
	out.DuplicatedBy = relatedDuplicates(is.DuplicatedBy)
	return out
}

// relatedDuplicates are the tracker's duplicates of an issue that name one.
func relatedDuplicates(refs []domain.DuplicateRef) []related.Duplicate {
	var out []related.Duplicate
	for _, d := range refs {
		if d.Identifier != "" {
			out = append(out, related.Duplicate{Identifier: d.Identifier, State: d.State, URL: d.URL})
		}
	}
	return out
}

// relatedBlockers are the tracker blockers that name an issue.
func relatedBlockers(refs []domain.BlockerRef) []related.Blocker {
	var out []related.Blocker
	for _, b := range refs {
		if b.Identifier != nil && *b.Identifier != "" {
			out = append(out, related.Blocker{Identifier: *b.Identifier, SubIssue: b.Origin == domain.BlockerOriginSubIssue})
		}
	}
	return out
}

// relatedFiles drops the paths that say nothing about overlap: Itervox's
// own files (.itervox/: handoffs, plan checks) and dependency lockfiles,
// which most changes touch. It judges, and keeps, each path as the index
// cleans it (related.CleanFile), so a padded path in a hand-edited plan is
// filtered like a clean one.
func relatedFiles(files []string) []string {
	var out []string
	for _, f := range files {
		p, ok := related.CleanFile(f)
		if !ok || p == ".itervox" || strings.HasPrefix(p, ".itervox/") || guardrails.IsLockfile(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// relatedContinuingWork is the issues whose worktree diff matters: live runs
// (their files are "also edited"), then runs that will continue on the same
// worktree (a retry, a paused or waiting run, a queued review), whose own
// diff is what their next run changes. Each group sorted; bounded.
func relatedContinuingWork(s State) []string {
	live := map[string]bool{}
	for _, r := range s.Running {
		if r != nil && r.Issue.Identifier != "" {
			live[r.Issue.Identifier] = true
		}
	}
	later := map[string]bool{}
	for _, r := range s.RetryAttempts {
		if r != nil && r.Identifier != "" {
			later[r.Identifier] = true
		}
	}
	for id := range s.PausedIdentifiers {
		later[id] = true
	}
	for id := range s.InputRequiredIssues {
		later[id] = true
	}
	for id := range s.ReviewContinuations {
		later[id] = true
	}
	maps.DeleteFunc(later, func(id string, _ bool) bool { return live[id] })
	ids := slices.Concat(slices.Sorted(maps.Keys(live)), slices.Sorted(maps.Keys(later)))
	return ids[:min(len(ids), maxRelatedDiffs)]
}

// relatedHandoffWorktrees is the issues whose worktree may hold handoffs:
// those with a run in history or one that is live or continuing. Sorted;
// bounded.
func relatedHandoffWorktrees(s State, history []CompletedRun) []string {
	set := map[string]bool{}
	for _, id := range relatedContinuingWork(s) {
		set[id] = true
	}
	for _, r := range history {
		if r.Identifier != "" {
			set[r.Identifier] = true
		}
	}
	ids := slices.Sorted(maps.Keys(set))
	return ids[:min(len(ids), maxRelatedHandoffWorktrees)]
}
