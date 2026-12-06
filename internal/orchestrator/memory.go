package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/rules"
)

// Managed memory (#202). At dispatch startRun reads the memory files again
// (like the rules), selects the entries for the run's profile and issue
// within the budget, records their ids on the RunEntry (and so on the
// CompletedRun) and folds the block into the prompt digest. The worker puts
// the `## Memory` block after the `## Rules` block. Once the block has gone
// out in a turn's prompt the worker sends EventMemoryUsed; the event loop
// checks the run is still current and hands the lastUsed/useCount update to
// a tracked goroutine, which rewrites the files (atomicfs) off the loop.
// No State field is involved.
//
// Hybrid search (memory.search: hybrid with memory.embeddings.endpoint).
// Selection stays on the event loop and never waits for the network: it
// reads embeddings from o.memorySemantic's in-memory cache only
// (Semantic.QueryVector / EntryVector). The cache is filled off the loop:
//   - at Run start, warmMemoryAtStart (a goroutine joined by memoryWg)
//     loads the vector cache files and embeds the entries they miss;
//   - on every tracker poll, the poll goroutine (tracker_poll.go) calls
//     warmMemoryForPoll before it hands the result to the loop: it embeds
//     the candidates' query texts and any new or edited entries, within
//     two embeddings timeouts in all, so a candidate dispatched from that
//     poll finds its query vector;
//   - the memory_search route embeds its query on its HTTP goroutine.
// A run whose query vector is not cached (a retry of an issue the poll did
// not list, a failing server) is ranked with BM25 and counted as a
// not_ready fallback. Embedding failures are counted as timeout / error.

// EventMemoryUsed is sent by a worker once its run's memory block reached
// the agent (#202).
const EventMemoryUsed EventType = "MemoryUsed"

// MemoryUse is the payload of EventMemoryUsed.
type MemoryUse struct {
	Identifier string
	IDs        []string
	At         time.Time
}

// resolveMemoryFor selects the memory a run of profile on issue gets under
// cfg, within the memory budget left after the run's rules (set). Empty
// when memory is off. Shared by startRun and ComposeEvalPrompt, so an eval
// gets the memory a dispatched run would. cfg.Memory and cfg.WorkflowPath
// are read-only after startup.
func resolveMemoryFor(cfg *config.Config, profile string, issue domain.Issue, set rules.Set, vec memory.VectorLookup) (memory.Selection, []memory.FileError) {
	if cfg == nil || !cfg.Memory.Enabled {
		return memory.Selection{}, nil
	}
	budget := cfg.Memory.MemoryBudget(memory.ApproxTokens(set.Block()))
	return memory.Resolve(cfg.WorkflowPath, memoryTarget(profile, issue), budget, vec)
}

// memoryTarget is the memory target of a run of profile on issue.
func memoryTarget(profile string, issue domain.Issue) memory.Target {
	desc := ""
	if issue.Description != nil {
		desc = *issue.Description
	}
	return memory.Target{Profile: profile, Title: issue.Title, Description: desc, Labels: issue.Labels}
}

// resolveRunMemory is resolveMemoryFor for a dispatch; unreadable files are
// logged (the run still starts, without their entries).
func (o *Orchestrator) resolveRunMemory(entry *RunEntry, set rules.Set) memory.Selection {
	if o == nil || entry == nil {
		return memory.Selection{}
	}
	sel, errs := resolveMemoryFor(o.cfg, entry.ProfileName, entry.Issue, set, o.memorySemantic.Lookup())
	for _, e := range errs {
		slog.Warn("orchestrator: memory file ignored", "issue_identifier", entry.Issue.Identifier,
			"scope", e.Scope, "path", e.Path, "error", e.Message)
	}
	if sel.OverBudget {
		slog.Warn("orchestrator: pinned memory exceeds the memory budget",
			"issue_identifier", entry.Issue.Identifier, "tokens", sel.Tokens)
	}
	return sel
}

// runMemory returns the memory a worker's run was dispatched with, or, for a
// worker started without a run (tests that call runWorker directly), the
// selection made now.
func (o *Orchestrator) runMemory(ctx context.Context, profile string, issue domain.Issue, set rules.Set) memory.Selection {
	if h := runFrom(ctx); h != nil {
		return h.memory
	}
	sel, _ := resolveMemoryFor(o.cfg, profile, issue, set, o.memorySemantic.Lookup())
	return sel
}

// reportMemoryUsed tells the event loop that the run's memory block reached
// the agent. Worker only; blocks until the loop takes it or the run ends.
func (o *Orchestrator) reportMemoryUsed(ctx context.Context, identifier string, ids []string) {
	if len(ids) == 0 {
		return
	}
	select {
	case o.events <- OrchestratorEvent{
		Type:      EventMemoryUsed,
		RunID:     runIDFrom(ctx),
		MemoryUse: &MemoryUse{Identifier: identifier, IDs: slices.Clone(ids), At: time.Now()},
	}:
	case <-ctx.Done():
	}
}

// applyMemoryUsed handles EventMemoryUsed. Event loop only. A report from a
// run that is no longer running (reconcile stopped it) still counts: its
// prompt carried the block. The file update runs on a goroutine joined by
// Run (memoryWg), so a slow disk never stalls the loop.
func (o *Orchestrator) applyMemoryUsed(ev OrchestratorEvent) {
	u := ev.MemoryUse
	if u == nil || len(u.IDs) == 0 || o.cfg == nil {
		return
	}
	store := memory.Store{WorkflowPath: o.cfg.WorkflowPath}
	record := o.recordMemoryUse
	if record == nil {
		record = memory.Store.RecordUse
	}
	goSafe(&o.memoryWg, "memory-use", u.Identifier, func() {
		if err := record(store, u.IDs, u.At); err != nil {
			slog.Warn("orchestrator: memory usage not recorded", "issue_identifier", u.Identifier, "error", err)
			o.RecordFailure(FailureRecord{
				Kind: FailureKindPersist, Source: "memory", Identifier: u.Identifier,
				Message: fmt.Sprintf("memory usage not recorded: %v", err),
			})
		}
	}, nil)
}

// newMemorySemantic builds the embeddings store hybrid memory search uses,
// nil (BM25 only, never a network call) unless memory is on, memory.search
// is hybrid and memory.embeddings.endpoint is set. memory.search: hybrid
// without an endpoint is logged once per generation.
func newMemorySemantic(cfg *config.Config) *memory.Semantic {
	if cfg == nil || !cfg.Memory.Enabled {
		return nil
	}
	if !cfg.Memory.HybridSearch() {
		if cfg.Memory.Search == config.MemorySearchHybrid {
			slog.Warn("orchestrator: memory.search is hybrid but memory.embeddings.endpoint is not set; memory uses BM25")
		}
		return nil
	}
	emb := memory.NewHTTPEmbedder(cfg.Memory.Embeddings)
	if emb == nil {
		return nil
	}
	return memory.NewSemantic(cfg.WorkflowPath, emb, time.Duration(cfg.Memory.Embeddings.TimeoutMs)*time.Millisecond)
}

// recordVectorCacheFailure records the first failed write of a vector
// cache file in a run of failures (memory.Semantic calls it once until a
// write succeeds again): without the file every restart embeds every entry
// again. Off the loop (a warm-up goroutine); RecordFailure never blocks.
func (o *Orchestrator) recordVectorCacheFailure(err error) {
	o.RecordFailure(FailureRecord{
		Kind: FailureKindPersist, Source: "memory_vectors",
		Message: fmt.Sprintf("memory vector cache not written: %v", err),
	})
}

// memoryWarmStartTimeout bounds the startup warm-up of the entry vectors
// (the first one embeds every entry the cache files miss).
const memoryWarmStartTimeout = 2 * time.Minute

// warmMemoryAtStart loads the vector cache and embeds the entries it
// misses, on a goroutine joined by memoryWg. Run only; never the loop.
// A failure (a wrong endpoint URL, a bad API key, a server down) is a
// warning, once per process: the per-request failures are debug lines and
// a fallback count (itervox_memory_embedding_fallbacks_total), so without
// it a misconfigured endpoint would leave hybrid search on BM25 silently.
// A daemon shutting down during the warm-up is not a failure.
func (o *Orchestrator) warmMemoryAtStart(ctx context.Context) {
	sem := o.memorySemantic
	if sem == nil {
		return
	}
	goSafe(&o.memoryWg, "memory-warm", "", func() {
		wctx, cancel := context.WithTimeout(ctx, memoryWarmStartTimeout)
		defer cancel()
		if err := sem.WarmEntries(wctx); err != nil && ctx.Err() == nil {
			slog.Warn("orchestrator: memory embeddings unavailable at startup; memory search uses BM25 until they answer "+
				"(check memory.embeddings.endpoint and its key; itervox_memory_embedding_fallbacks_total counts each fallback)",
				"error", err)
		}
	}, nil)
}

// maxPollQueryWarm bounds the candidates whose query vectors one poll
// warms (one embeddings request).
const maxPollQueryWarm = 64

// memoryWarmMinRemaining is the least poll budget a warm-up starts with:
// below it the poll hands its result to the loop at once.
const memoryWarmMinRemaining = 50 * time.Millisecond

// warmMemoryForPoll embeds the query texts of a poll's candidates and any
// new or edited memory entries, before the poll result reaches the loop,
// so a candidate dispatched from it is ranked with embeddings. Called on
// the tracker-poll goroutine, never the loop. It is bounded by two
// embeddings timeouts AND by deadline (the end of the poll's own budget,
// StartedAt + Budget), so the poll latch is never held past the budget the
// watchdog allows for (budget + grace): an embeddings outage can never
// make a good poll look stuck, be dropped as stale or count as a tracker
// transport failure (TrackerBreaker). A failure or a skipped warm-up is
// counted and leaves selection on BM25.
func (o *Orchestrator) warmMemoryForPoll(ctx context.Context, issues []domain.Issue, deadline time.Time) {
	sem := o.memorySemantic
	if sem == nil || len(issues) == 0 {
		return
	}
	limit := 2 * time.Duration(o.cfg.Memory.Embeddings.TimeoutMs) * time.Millisecond
	if !deadline.IsZero() {
		remaining := time.Until(deadline)
		if remaining < memoryWarmMinRemaining {
			slog.Debug("orchestrator: no poll budget left for the memory warm-up; memory uses BM25 for this poll",
				"remaining", remaining.String())
			return
		}
		limit = min(limit, remaining)
	}
	wctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	texts := make([]string, 0, min(len(issues), maxPollQueryWarm))
	for _, is := range issues {
		if len(texts) == maxPollQueryWarm {
			break
		}
		texts = append(texts, memory.QueryText(memoryTarget("", is)))
	}
	// Queries first: they decide this poll's dispatches.
	if err := sem.WarmQueries(wctx, texts); err != nil {
		return
	}
	// Never wait behind another entry warm-up (the startup one can hold the
	// lock for minutes): this poll's result would be held back for nothing.
	if err := sem.TryWarmEntries(wctx); errors.Is(err, memory.ErrWarmBusy) {
		slog.Debug("orchestrator: another memory warm-up is running; this poll skips the entry warm-up")
	}
}

// MemorySemantic is the embeddings store of hybrid memory search, nil when
// it is off. cmd/itervox hands it to the memory API so a search and run
// selection share one cache. Set in New and never replaced.
func (o *Orchestrator) MemorySemantic() *memory.Semantic { return o.memorySemantic }

// memoryPromptBlock is the `## Memory` block of a run, "" when it has none.
func memoryPromptBlock(sel memory.Selection) string { return sel.Block() }
