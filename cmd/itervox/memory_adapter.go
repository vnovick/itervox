package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// memoryAdapter implements server.MemoryClient for the Memory page (#202).
// Memory lives in files the daemon reads again for every run, so the page
// edits those files directly through memory.Store (no cfg field, no
// reload). cfg.WorkflowPath and cfg.Memory are read-only after startup; run
// history comes from the orchestrator's history accessor (RunHistory).
type memoryAdapter struct {
	cfg     *config.Config
	history func() []orchestrator.CompletedRun
	// drafter is what drafts lessons (#203), resolved by the orchestrator
	// exactly as its drafting goroutine resolves it
	// (Orchestrator.LessonDrafter). Nil in tests: "template".
	drafter func() string
	// enforcement accepts / dismisses enforcement suggestions (#217); the
	// orchestrator, which owns the tracker. Nil in tests that do not use it.
	enforcement lessonEnforcer
	// semantic is the orchestrator's embeddings store for hybrid memory
	// search (nil: BM25 only). Shared, so the search and run selection use
	// one cache; it is safe for concurrent use.
	semantic *memory.Semantic
	// failures records a failure in RecentFailures (the orchestrator's
	// non-blocking RecordFailure); nil in tests.
	failures func(orchestrator.FailureRecord) bool
}

// memoryRunRefsPerEntry bounds the runs listed per entry.
const memoryRunRefsPerEntry = 20

// memoryPromoteDiffTimeout bounds the local git diff a promote returns.
const memoryPromoteDiffTimeout = 10 * time.Second

func (a *memoryAdapter) store() memory.Store {
	return memory.Store{WorkflowPath: a.cfg.WorkflowPath}
}

// runRefs maps each memory id (lowercase) to the newest runs that used it.
func (a *memoryAdapter) runRefs() map[string][]server.MemoryRunRef {
	out := map[string][]server.MemoryRunRef{}
	if a.history == nil {
		return out
	}
	hist := a.history()
	for i := len(hist) - 1; i >= 0; i-- {
		r := hist[i]
		for _, id := range r.MemoryIDs {
			key := strings.ToLower(id)
			if len(out[key]) >= memoryRunRefsPerEntry {
				continue
			}
			out[key] = append(out[key], server.MemoryRunRef{
				RunID: r.RunID, Identifier: r.Identifier, Status: r.Status, FinishedAt: r.FinishedAt,
			})
		}
	}
	return out
}

func (a *memoryAdapter) view(e memory.Entry, refs map[string][]server.MemoryRunRef) server.MemoryEntryView {
	runs := refs[strings.ToLower(e.ID)]
	if runs == nil {
		runs = []server.MemoryRunRef{}
	}
	return server.MemoryEntryView{Entry: e, Path: memory.PathFor(a.cfg.WorkflowPath, e.Scope), Runs: runs}
}

// ListMemory implements server.MemoryClient.
func (a *memoryAdapter) ListMemory() server.MemoryView {
	refs := a.runRefs()
	out := server.MemoryView{
		Enabled:           a.cfg.Memory.Enabled,
		TokenBudget:       a.cfg.Memory.TokenBudget,
		PromptShareTokens: a.cfg.Memory.PromptShareTokens,
		SchemaURL:         memory.SchemaURL,
		Files:             []server.MemoryFileView{},
		Entries:           []server.MemoryEntryView{},
	}
	for _, f := range a.store().List() {
		fv := server.MemoryFileView{Scope: f.Scope, Path: f.Path, Exists: f.Exists, Writable: f.Path != "" && f.Err == nil}
		if f.Err != nil {
			fv.Error = f.Err.Error()
		}
		out.Files = append(out.Files, fv)
		for _, e := range f.Entries {
			out.Entries = append(out.Entries, a.view(e, refs))
		}
	}
	a.annotateLessons(&out) // #203
	return out
}

// CreateMemory implements server.MemoryClient.
func (a *memoryAdapter) CreateMemory(e memory.Entry) (server.MemoryEntryView, error) {
	if e.Source.IsZero() {
		e.Source.Kind = "manual"
	}
	out, err := a.store().Create(e)
	if err != nil {
		return server.MemoryEntryView{}, err
	}
	slog.Info("memory: entry added from the dashboard", "id", out.ID, "scope", out.Scope, "type", out.Type)
	return a.view(out, a.runRefs()), nil
}

// RecallMemory implements server.MemoryClient (#216): memory.Resolve, the
// selection a dispatched run makes, for an issue titled query. budget 0 is
// the run-time memory budget before rules (memory.token_budget capped by
// memory.prompt_share_tokens). Text is redacted again on the way out.
func (a *memoryAdapter) RecallMemory(query, profile string, budget int) server.MemoryRecallView {
	if budget <= 0 {
		budget = cmp.Or(a.cfg.Memory.MemoryBudget(0), config.DefaultMemoryTokenBudget)
	}
	profile = cmp.Or(profile, memory.DefaultProfile)
	target := memory.Target{Profile: profile, Title: query}
	a.warmQuery(context.Background(), target)
	sel, errs := memory.Resolve(a.cfg.WorkflowPath, target, budget, a.semantic.Lookup())
	out := server.MemoryRecallView{
		Enabled: a.cfg.Memory.Enabled, Profile: profile, Budget: budget,
		Tokens: sel.Tokens, Dropped: sel.Dropped, OverBudget: sel.OverBudget, UnreadableFiles: len(errs),
		Entries: make([]server.MemoryRecallEntry, 0, len(sel.Entries)),
	}
	for _, e := range sel.Entries {
		out.Entries = append(out.Entries, server.MemoryRecallEntry{
			ID: e.ID, Type: e.Type, Text: logging.RedactString(e.Text), Scope: e.Scope, Tags: e.Tags, Pinned: e.Pinned,
		})
	}
	return out
}

// warmQuery embeds target's query on the caller's (HTTP) goroutine, bounded
// by memory.embeddings.timeout_ms, when hybrid search is on. A failure is
// counted by the memory package and the search continues with BM25.
func (a *memoryAdapter) warmQuery(ctx context.Context, t memory.Target) {
	if a.semantic == nil {
		return
	}
	_, _ = a.semantic.Query(ctx, t)
}

// SearchMemory implements server.MemorySearcher: the read-only search a
// running agent calls (`itervox action memory-search`). It ranks the active
// entries in scope for the run's profile like run selection (BM25, fused
// with embeddings when hybrid search is on, the query embedded here, off the
// event loop) and returns the best limit, text redacted. It never records
// usage.
func (a *memoryAdapter) SearchMemory(ctx context.Context, query, profile string, limit int) server.MemorySearchView {
	target := memory.SearchTarget(query, profile)
	a.warmQuery(ctx, target)
	entries, errs := memory.ReadEntries(a.cfg.WorkflowPath)
	hits, mode := memory.SearchEntries(entries, query, profile, limit, a.semantic.Lookup())
	out := server.MemorySearchView{Search: mode, Results: make([]server.MemorySearchEntry, 0, len(hits))}
	for _, e := range errs {
		out.Partial = true
		out.Unreadable = append(out.Unreadable, e.Scope)
		slog.Warn("memory: memory file ignored by memory search", "scope", e.Scope, "path", e.Path, "error", e.Message)
		if a.failures != nil {
			a.failures(orchestrator.FailureRecord{
				Kind: orchestrator.FailureKindPersist, Source: "memory",
				Message: fmt.Sprintf("memory search read only part of the memory: %s file unreadable: %s", e.Scope, e.Message),
			})
		}
	}
	for _, h := range hits {
		out.Results = append(out.Results, server.MemorySearchEntry{
			ID: h.ID, Type: h.Type, Text: logging.RedactString(h.Text), Tags: h.Tags, Score: h.Score,
		})
	}
	return out
}

// UpdateMemory implements server.MemoryClient.
func (a *memoryAdapter) UpdateMemory(id string, p memory.Patch) (server.MemoryEntryView, error) {
	out, err := a.store().Update(id, p)
	if err != nil {
		return server.MemoryEntryView{}, err
	}
	slog.Info("memory: entry updated from the dashboard", "id", out.ID, "scope", out.Scope)
	return a.view(out, a.runRefs()), nil
}

// DeleteMemory implements server.MemoryClient.
func (a *memoryAdapter) DeleteMemory(id string) (server.MemoryEntryView, error) {
	out, err := a.store().Delete(id)
	if err != nil {
		return server.MemoryEntryView{}, err
	}
	slog.Info("memory: entry deleted from the dashboard", "id", out.ID, "scope", out.Scope)
	return a.view(out, a.runRefs()), nil
}

// PinMemory implements server.MemoryClient.
func (a *memoryAdapter) PinMemory(id string, pinned bool) (server.MemoryEntryView, error) {
	out, err := a.store().Pin(id, pinned)
	if err != nil {
		return server.MemoryEntryView{}, err
	}
	return a.view(out, a.runRefs()), nil
}

// PromoteMemory implements server.MemoryClient: the entry moves into
// .itervox/memory.json and the result carries that file's git diff, so the
// operator sees exactly what the commit will add.
func (a *memoryAdapter) PromoteMemory(ctx context.Context, id string) (server.MemoryPromoteResult, error) {
	out, err := a.store().Promote(id)
	if err != nil {
		return server.MemoryPromoteResult{}, err
	}
	slog.Info("memory: entry promoted to the project memory", "id", out.ID)
	path := memory.ProjectPath(a.cfg.WorkflowPath)
	res := server.MemoryPromoteResult{Entry: a.view(out, a.runRefs()), Path: path}
	dctx, cancel := context.WithTimeout(ctx, memoryPromoteDiffTimeout)
	defer cancel()
	res.Diff, res.DiffNote = memoryFileDiff(dctx, path)
	return res, nil
}

// memoryFileDiff is `git diff` of path in its repository: the working-tree
// change of a tracked file, or the whole file as new when git does not track
// it yet. Outside a repository (or when git fails) the diff is empty and the
// note says why. Read-only: it never writes the index (gitexec.ReadCommand),
// which the person may be writing to at the same time.
func memoryFileDiff(ctx context.Context, path string) (diff, note string) {
	// git prints the toplevel with symlinks resolved (macOS /var and /tmp
	// are symlinks), so resolve path too or Rel climbs out of the repo and
	// a tracked file reads as untracked.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	dir := filepath.Dir(path)
	top, err := gitexec.Command(ctx, dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", "not a git repository: no diff to show"
	}
	root := strings.TrimSpace(string(top))
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	if gitexec.Command(ctx, root, "ls-files", "--error-unmatch", "--", rel).Run() == nil {
		b, err := gitexec.ReadCommand(ctx, root, "diff", "--no-color", "--", rel).Output()
		if err != nil {
			return "", fmt.Sprintf("git diff failed: %v", err)
		}
		return string(b), ""
	}
	// Untracked: show the whole file as added. `git diff --no-index` exits
	// 1 when the files differ, which is the expected outcome here.
	b, err := gitexec.ReadCommand(ctx, root, "diff", "--no-color", "--no-index", "--", "/dev/null", rel).Output()
	var exitErr *exec.ExitError
	if err != nil && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 1) {
		return "", fmt.Sprintf("git diff failed: %v", err)
	}
	return string(b), "the file is not committed yet: the diff shows it as new"
}

// ensure the adapter keeps the interface's shape.
var _ server.MemoryClient = (*memoryAdapter)(nil)
