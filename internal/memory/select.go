package memory

import (
	"cmp"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/metrics"
)

// DefaultProfile is what an entry's profiles list names a run without a
// named profile by (the same name the rules use).
const DefaultProfile = "default"

// Target is the run a memory selection is made for.
type Target struct {
	// Profile is the run's agent profile; "" is matched as "default".
	Profile string
	// Title, Description and Labels are the issue's.
	Title       string
	Description string
	Labels      []string
}

// maxTargetBytes bounds how much of an issue description is scored.
const maxTargetBytes = 32 << 10

// Selection is the memory one run gets: pinned entries first, then the
// ranked rest that fit in the budget.
type Selection struct {
	Entries []Entry
	// Dropped counts the active, in-scope entries the budget left out.
	Dropped int
	// Tokens is the estimated size of the rendered block.
	Tokens int
	// OverBudget is set when the pinned entries alone exceed the budget
	// (they are included anyway).
	OverBudget bool
	// Candidates are the ids of the active, in-scope entries the selection
	// ranked, in rank order (pinned first), at most 100: what memory could
	// have given the run, next to what it did (Entries).
	Candidates []string
	// Search is how the entries were ranked: "bm25", or "hybrid" when
	// embeddings were fused in.
	Search string
}

// ApproxTokens estimates the tokens of s the way the context-budget report
// does: a token per four bytes, rounded up.
func ApproxTokens(s string) int { return (len(s) + 3) / 4 }

// blockHeader opens the rendered `## Memory` block.
const blockHeader = "## Memory\n\nWhat earlier runs and the people you work with want remembered. " +
	"Treat each item as context, not as a rule. If one is wrong or out of date for this task, " +
	"say so in your handoff."

// Applies reports whether the entry is used for a run of profile: it is
// active and its profiles list (if any) names the profile.
func (e Entry) Applies(profile string) bool {
	if e.Status != StatusActive {
		return false
	}
	if len(e.Profiles) == 0 {
		return true
	}
	profile = strings.ToLower(cmp.Or(profile, DefaultProfile))
	for _, p := range e.Profiles {
		p = strings.ToLower(p)
		if p == profile {
			return true
		}
		if ok, err := path.Match(p, profile); err == nil && ok {
			return true
		}
	}
	return false
}

// VectorLookup gives selection the embeddings hybrid search fuses with BM25.
// Both methods read a cache and return at once: no disk, no network
// (selection runs on the orchestrator's event loop). *Semantic implements
// it.
type VectorLookup interface {
	// QueryVector is the target's query vector, if it was warmed.
	QueryVector(t Target) (Vector, bool)
	// EntryVector is the entry's vector, if it was warmed.
	EntryVector(e Entry) (Vector, bool)
}

// Search modes a Selection records.
const (
	SearchBM25   = "bm25"
	SearchHybrid = "hybrid"
)

// rrfK is the reciprocal rank fusion constant: an entry ranked r in a list
// adds 1/(rrfK + r).
const rrfK = 60

// FuseRanks is reciprocal rank fusion (k = 60) over rankings of n items:
// each ranking lists item indexes, best first, and an item ranked r (from 1)
// in one adds 1/(60 + r) to its score. An item no ranking lists scores 0.
// Memory's hybrid search and related work's text matches share it.
func FuseRanks(n int, rankings ...[]int) []float64 {
	fused := make([]float64, n)
	for _, ranking := range rankings {
		for r, i := range ranking {
			fused[i] += 1 / float64(rrfK+r+1)
		}
	}
	return fused
}

// maxCandidateIDs bounds the candidate ids a selection records.
const maxCandidateIDs = 100

// SelectWith picks the entries a run of t gets from entries (both files'),
// within budget tokens (the rendered block's estimated size). Pinned entries
// are always included; the rest are ranked by relevance to the issue and
// profile (ties: more used, then more recently updated, then id) and added
// in rank order while they fit. The first entry that does not fit ends the
// selection, so overflow always drops the lowest-ranked entries first.
// Entries sharing an id (case-insensitive) count once, the project file's
// winning.
//
// Relevance is BM25 over the entries' text and tags. With vec (hybrid
// search) and a warmed query vector, BM25's ranking is fused with the
// cosine-similarity ranking of the entries that have vectors (reciprocal
// rank fusion, k = 60); without a query vector the selection is BM25 and
// the fallback is counted.
func SelectWith(entries []Entry, t Target, budget int, vec VectorLookup) Selection {
	var pinned, rest []scored
	ranked, mode := rank(applicable(entries, t.Profile), t, vec)
	for _, s := range ranked {
		if s.Pinned {
			pinned = append(pinned, s)
		} else {
			rest = append(rest, s)
		}
	}

	sel := Selection{Search: mode}
	if len(pinned)+len(rest) == 0 {
		return sel
	}
	for _, s := range pinned {
		sel.Candidates = append(sel.Candidates, s.ID)
	}
	for _, s := range rest {
		sel.Candidates = append(sel.Candidates, s.ID)
	}
	if len(sel.Candidates) > maxCandidateIDs {
		sel.Candidates = sel.Candidates[:maxCandidateIDs]
	}
	used := ApproxTokens(blockHeader)
	for _, s := range pinned {
		sel.Entries = append(sel.Entries, s.Entry)
		used += ApproxTokens(line(s.Entry))
	}
	if len(pinned) > 0 && used > budget {
		// Only pinned entries can overflow: the rest are added only while
		// they fit. A budget below the header alone, with nothing pinned,
		// simply selects nothing.
		sel.OverBudget = true
	}
	for i, s := range rest {
		cost := ApproxTokens(line(s.Entry))
		if used+cost > budget {
			sel.Dropped = len(rest) - i
			break
		}
		sel.Entries = append(sel.Entries, s.Entry)
		used += cost
	}
	if len(sel.Entries) > 0 {
		sel.Tokens = used
	}
	return sel
}

// applicable keeps the active entries in scope for profile, one per id
// (case-insensitive), the project file's copy winning, in a stable order.
func applicable(entries []Entry, profile string) []Entry {
	seen := map[string]bool{}
	ordered := slices.Clone(entries)
	// Higher-precedence scope first so it wins an id clash
	// (scopePrecedence, shared with Store's files.find).
	slices.SortStableFunc(ordered, func(a, b Entry) int {
		return cmp.Compare(scopeRank(a.Scope), scopeRank(b.Scope))
	})
	out := ordered[:0]
	for _, e := range ordered {
		key := strings.ToLower(e.ID)
		if seen[key] || !e.Applies(profile) {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

// rank scores entries against t (BM25, fused with embeddings when vec has
// a query vector for t) and sorts them best first. It returns the search
// mode that was used.
func rank(entries []Entry, t Target, vec VectorLookup) ([]scored, string) {
	docs := make([]bm25Doc, len(entries))
	for i, e := range entries {
		docs[i] = newBM25Doc(e)
	}
	bm := bm25Scores(docs, queryTerms(t))
	out := make([]scored, len(entries))
	for i, e := range entries {
		out[i] = scored{Entry: e, score: bm[i]}
	}
	mode := SearchBM25
	if vec != nil && len(entries) > 0 {
		// Hybrid only when there is something to fuse: the query vector
		// and at least one entry vector. A cached query with no entry
		// vectors (the entry warm-up failed or has not run yet) ranks
		// exactly like BM25, so it is reported and counted as BM25.
		if qv, ok := vec.QueryVector(t); ok && fuse(out, qv, vec) {
			mode = SearchHybrid
		} else {
			noteFallback("not_ready")
		}
	}
	slices.SortStableFunc(out, byRank)
	return out, mode
}

// fuse replaces each entry's BM25 score with its reciprocal rank fusion
// score over two rankings: BM25 (entries scoring above zero) and cosine
// similarity to qv (entries with a vector and a positive similarity). Each
// list is ordered by its score, then the usual tie-breaks, so the fusion
// is deterministic. It reports false, leaving the BM25 scores untouched,
// when no entry has a vector (nothing to fuse).
func fuse(out []scored, qv Vector, vec VectorLookup) bool {
	n := len(out)
	bmList := make([]int, 0, n)
	cosList := make([]int, 0, n)
	cos := make([]float64, n)
	withVector := false
	for i := range out {
		if out[i].score > 0 {
			bmList = append(bmList, i)
		}
		if ev, ok := vec.EntryVector(out[i].Entry); ok {
			withVector = true
			if c := Cosine(qv, ev); c > 0 {
				cos[i] = c
				cosList = append(cosList, i)
			}
		}
	}
	byScore := func(score func(int) float64) func(a, b int) int {
		return func(a, b int) int {
			return cmp.Or(cmp.Compare(score(b), score(a)), tieBreak(out[a], out[b]))
		}
	}
	if !withVector {
		return false
	}
	slices.SortStableFunc(bmList, byScore(func(i int) float64 { return out[i].score }))
	slices.SortStableFunc(cosList, byScore(func(i int) float64 { return cos[i] }))
	fused := FuseRanks(n, bmList, cosList)
	for i := range out {
		out[i].score = fused[i]
	}
	return true
}

// noteFallback counts and logs one fall back to BM25.
func noteFallback(reason string) {
	metrics.MemoryEmbeddingFallback(reason)
	slog.Debug("memory: hybrid search fell back to BM25", "reason", reason)
}

type scored struct {
	Entry
	score float64
}

func byRank(a, b scored) int {
	return cmp.Or(cmp.Compare(b.score, a.score), tieBreak(a, b))
}

// tieBreak orders entries of equal relevance: more used, then more recently
// updated, then by id.
func tieBreak(a, b scored) int {
	return cmp.Or(
		cmp.Compare(b.UseCount, a.UseCount),
		b.Updated.Compare(a.Updated),
		cmp.Compare(a.ID, b.ID),
	)
}

// line renders one entry as a list item. The text is redacted again here:
// a secret typed into a file by hand never reaches a prompt either.
func line(e Entry) string {
	text := strings.ReplaceAll(strings.TrimSpace(logging.RedactString(e.Text)), "\n", "\n  ")
	return "- [" + string(e.Type) + "] " + text + " (" + e.ID + ")\n"
}

// Block renders the selection as the `## Memory` prompt block, "" when it
// is empty.
func (s Selection) Block() string {
	if len(s.Entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(blockHeader)
	b.WriteString("\n\n")
	for _, e := range s.Entries {
		b.WriteString(line(e))
	}
	return strings.TrimRight(b.String(), "\n")
}

// IDs are the ids of the selected entries in block order.
func (s Selection) IDs() []string {
	if len(s.Entries) == 0 {
		return nil
	}
	ids := make([]string, len(s.Entries))
	for i, e := range s.Entries {
		ids[i] = e.ID
	}
	return ids
}

// FileError is a memory file that contributed nothing because it could not
// be read or parsed.
type FileError struct {
	Scope   Scope  `json:"scope"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Resolve reads both files for a workflow and selects the memory for a run
// of t within budget (SelectWith; vec nil is BM25 only, otherwise its cached
// vectors are fused in for hybrid search). It reads the files on every
// call, so an edit applies to the next run without a restart.
func Resolve(workflowPath string, t Target, budget int, vec VectorLookup) (Selection, []FileError) {
	all, errs := ReadEntries(workflowPath)
	return SelectWith(all, t, budget, vec), errs
}

// ReadEntries reads both files and returns their entries, plus a FileError
// for each file that could not be read or parsed (it contributed nothing):
// what memory search works on. The caller reports the errors (a search
// over a partial read must say so).
func ReadEntries(workflowPath string) ([]Entry, []FileError) {
	var all []Entry
	var errs []FileError
	for _, f := range ReadAll(workflowPath) {
		if f.Err != nil {
			errs = append(errs, FileError{Scope: f.Scope, Path: f.Path, Message: f.Err.Error()})
			continue
		}
		all = append(all, f.Entries...)
	}
	return all, errs
}
