// Package related picks the work next to an issue (docs/design/manager.md
// §3): the few other issues a run should know about, chosen without a model
// call from data Itervox already holds, and rendered as the run's
// `## Related work` block. The block carries titles and links only, never
// another issue's description or comments (the goal-chain rule of the
// project brief).
//
// Signals, strongest first: declared links (tracker blockers, parent and
// sub-issues, duplicates, inferred dependency edges above their confidence
// threshold),
// file overlap (the files this issue's plan names, or its own diff on a
// retry, against the diffs of other live runs and the files in recent
// plans), answered questions (an AnswerSource over the answers log) and text
// similarity (BM25 over what work changes first, then over issue titles and
// descriptions; fused with the issues' embeddings by reciprocal rank when
// the index was given vectors, embed.go).
//
// An Index is built off the event loop from a Corpus and never changed
// afterwards (WithVectors returns a new one), so Select is safe from any
// goroutine. Nothing here reads a tracker, a file or the network.
package related

import (
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/memory"
)

// Kinds of signal an item was picked by, strongest first.
const (
	KindDeclared = "declared"
	KindFiles    = "files"
	KindAnswer   = "answer"
	KindText     = "text"
)

// Reasons a declared link is picked, from the point of view of the issue the
// selection is for.
const (
	ReasonBlocksThis        = "blocks this"
	ReasonBlockedByThis     = "blocked by this"
	ReasonParentOfThis      = "parent of this"
	ReasonSubIssueOfThis    = "sub-issue of this"
	ReasonInferredBlocks    = "may block this (inferred)"
	ReasonInferredBlockedBy = "may be blocked by this (inferred)"
	// ReasonDuplicateOfThis: the tracker marks the item a duplicate of this
	// issue; ReasonThisIsDuplicate: it marks this issue a duplicate of the
	// item.
	ReasonDuplicateOfThis = "duplicate of this"
	ReasonThisIsDuplicate = "this is a duplicate of it"
)

// Bounds of what the index keeps per issue.
const (
	// maxDescriptionBytes bounds the description text indexed per issue.
	maxDescriptionBytes = 4 << 10
	// maxFilesPerIssue bounds the plan and diff files kept per issue.
	maxFilesPerIssue = 200
	// maxChangeTitles bounds the plan step and handoff titles kept per issue.
	maxChangeTitles = 50
)

// Blocker is one of an issue's tracker blockers.
type Blocker struct {
	Identifier string
	// SubIssue marks a blocker the tracker derived from a sub-issue: the
	// blocked issue is its parent.
	SubIssue bool
}

// Duplicate is an issue the tracker marks as a duplicate of another one.
type Duplicate struct {
	Identifier string
	// State and URL describe it when the index does not hold it.
	State string
	URL   string
}

// ReverseLink is the declared link a tracker blocker gives the blocker's
// own issue: blocked is blocked by b's issue, so seen from b's issue it is
// "blocked by this", or "parent of this" when the tracker derived b from a
// sub-issue. Build and the orchestrator's dependency-audit links both use
// it, so a blocker edge reads the same from either.
func ReverseLink(blocked string, b Blocker) Link {
	reason := ReasonBlockedByThis
	if b.SubIssue {
		reason = ReasonParentOfThis
	}
	return Link{Identifier: blocked, Reason: reason}
}

// Issue is one tracked issue as the index holds it.
type Issue struct {
	// ID is the tracker's id of the issue, for the caller's own look-ups
	// (the goal chain is cached by it); never printed.
	ID         string
	Identifier string
	Title      string
	// Description is indexed for text similarity and never printed.
	Description string
	State       string
	URL         string
	// Terminal marks an issue in a terminal tracker state.
	Terminal  bool
	UpdatedAt time.Time
	BlockedBy []Blocker
	// DuplicatedBy are the issues the tracker marks as duplicates of this
	// one.
	DuplicatedBy []Duplicate
}

// Plan is an issue's plan as the index reads it.
type Plan struct {
	Identifier string
	// StepTitles say what the work changes.
	StepTitles []string
	// Files are the repository paths the steps name.
	Files     []string
	UpdatedAt time.Time
}

// PR is a pull request an issue's run opened, as the PR outcome ledger
// records it.
type PR struct {
	Identifier string
	URL        string
	// Number is the PR number in URL, 0 when it has none.
	Number int
	// State is open, merged, closed or reverted.
	State     string
	UpdatedAt time.Time
}

// PRMerged is the PR state whose issue title counts as a change.
const PRMerged = "merged"

// Corpus is what an index is built from.
type Corpus struct {
	Issues []Issue
	Plans  []Plan
	PRs    []PR
	// Handoffs are each issue's handoff titles: what its earlier runs did.
	Handoffs map[string][]string
	// Diffs are the files each issue's worktree changes: the live runs and
	// the runs that will continue (a retry, a paused or waiting run).
	Diffs map[string][]string
	// MaxAge leaves out terminal issues last active longer ago than this,
	// unless a query declares them. Zero keeps them all; an issue with no
	// known activity time is kept.
	MaxAge time.Duration
	// Now is the build time; zero means time.Now().
	Now time.Time
}

// Index is a built related-work index. It is never changed after Build, so
// any goroutine may read it.
type Index struct {
	builtAt time.Time
	entries []entry
	byID    map[string]int
	// postings lists, per stem, the issues whose change or description text
	// holds it (its length is the stem's document frequency).
	postings map[string][]int
	// avgChange / avgDesc are the mean term counts of the change texts
	// (over the issues that have one) and of the descriptions.
	avgChange, avgDesc float64
	// reverse lists, per identifier, the issues whose tracker blockers or
	// duplicates name it.
	reverse map[string][]Link
	// hybrid: the selections fuse embeddings into the text matches
	// (WithVectors). vectors is how many entries have one, and centered
	// whether they are stored less their mean (embed.go).
	hybrid   bool
	vectors  int
	centered bool
}

// entry is one indexed issue.
type entry struct {
	Issue
	// activity is the issue's most recent activity: its tracker update, its
	// plan's update or its PR's.
	activity time.Time
	// stale: terminal and last active longer ago than the corpus's MaxAge.
	stale        bool
	change, desc termDoc
	// planFiles / planTitles / planRecent describe the issue's plan.
	planFiles  fileSet
	planTitles []string
	planRecent bool
	// diff is the files the issue's worktree changes.
	diff fileSet
	pr   *PR
	// vec is the embedding of the issue's EmbedText, centered when the
	// index is (hasVec: it has one).
	vec    memory.Vector
	hasVec bool
}

// BuiltAt is when the index was built.
func (x *Index) BuiltAt() time.Time {
	if x == nil {
		return time.Time{}
	}
	return x.builtAt
}

// Len is the number of issues indexed.
func (x *Index) Len() int {
	if x == nil {
		return 0
	}
	return len(x.entries)
}

// Lookup returns the indexed issue with identifier.
func (x *Index) Lookup(identifier string) (Issue, bool) {
	if x == nil {
		return Issue{}, false
	}
	i, ok := x.byID[identifier]
	if !ok {
		return Issue{}, false
	}
	return x.entries[i].Issue, true
}

// Build indexes c. Issues are keyed by identifier (the most recently
// updated copy wins); plans, PRs, handoffs and diffs of issues the corpus
// does not hold are dropped.
func Build(c Corpus) *Index {
	now := c.Now
	if now.IsZero() {
		now = time.Now()
	}
	x := &Index{builtAt: now, byID: map[string]int{}, postings: map[string][]int{}, reverse: map[string][]Link{}}
	plans := map[string]Plan{}
	for _, p := range c.Plans {
		if prev, ok := plans[p.Identifier]; !ok || p.UpdatedAt.After(prev.UpdatedAt) {
			plans[p.Identifier] = p
		}
	}
	prs := map[string]PR{}
	for _, p := range c.PRs {
		if prev, ok := prs[p.Identifier]; !ok || p.UpdatedAt.After(prev.UpdatedAt) {
			prs[p.Identifier] = p
		}
	}
	for _, is := range c.Issues {
		if strings.TrimSpace(is.Identifier) == "" {
			continue
		}
		if i, ok := x.byID[is.Identifier]; ok {
			if !is.UpdatedAt.After(x.entries[i].UpdatedAt) {
				continue
			}
			x.entries[i] = newEntry(is, plans, prs, c, now)
			continue
		}
		x.byID[is.Identifier] = len(x.entries)
		x.entries = append(x.entries, newEntry(is, plans, prs, c, now))
	}
	var changeTotal, changeDocs, descTotal float64
	for i, e := range x.entries {
		for stem := range e.change.tf {
			x.postings[stem] = append(x.postings[stem], i)
		}
		for stem := range e.desc.tf {
			if _, both := e.change.tf[stem]; !both {
				x.postings[stem] = append(x.postings[stem], i)
			}
		}
		if e.change.n > 0 {
			changeTotal += e.change.n
			changeDocs++
		}
		descTotal += e.desc.n
		for _, b := range e.BlockedBy {
			x.reverse[b.Identifier] = append(x.reverse[b.Identifier], ReverseLink(e.Identifier, b))
		}
		for _, d := range e.DuplicatedBy {
			x.reverse[d.Identifier] = append(x.reverse[d.Identifier], Link{Identifier: e.Identifier, Reason: ReasonThisIsDuplicate})
		}
	}
	if changeDocs > 0 {
		x.avgChange = changeTotal / changeDocs
	}
	if len(x.entries) > 0 {
		x.avgDesc = descTotal / float64(len(x.entries))
	}
	return x
}

// newEntry indexes one issue with its plan, PR, handoffs and diff.
func newEntry(is Issue, plans map[string]Plan, prs map[string]PR, c Corpus, now time.Time) entry {
	e := entry{Issue: is, activity: is.UpdatedAt}
	var changes []string
	if p, ok := plans[is.Identifier]; ok {
		e.planFiles = newFileSet(p.Files)
		e.planTitles = boundList(p.StepTitles, maxChangeTitles)
		changes = append(changes, e.planTitles...)
		e.planRecent = c.MaxAge <= 0 || now.Sub(p.UpdatedAt) <= c.MaxAge
		e.activity = latest(e.activity, p.UpdatedAt)
	}
	changes = append(changes, boundList(c.Handoffs[is.Identifier], maxChangeTitles)...)
	if p, ok := prs[is.Identifier]; ok {
		e.pr = &p
		e.activity = latest(e.activity, p.UpdatedAt)
		if p.State == PRMerged {
			changes = append(changes, is.Title)
		}
	}
	e.diff = newFileSet(c.Diffs[is.Identifier])
	// A zero activity time is unknown, not old (now.Sub would saturate).
	e.stale = is.Terminal && c.MaxAge > 0 && !e.activity.IsZero() && now.Sub(e.activity) > c.MaxAge
	e.change = newTermDoc(strings.Join(changes, "\n"))
	e.desc = newTermDoc(is.Title + "\n" + cutBytes(is.Description, maxDescriptionBytes))
	return e
}

// latest is the later of a and b.
func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// boundList keeps the first max non-empty entries of in.
func boundList(in []string, max int) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
			if len(out) == max {
				break
			}
		}
	}
	return out
}

// fileSet is a set of repository paths: files, and directories (a
// trailing slash) that stand for every file under them.
type fileSet struct {
	// paths are sorted and distinct, so the files under a directory follow
	// it.
	paths []string
	// dirs are the directories in paths.
	dirs []string
}

// newFileSet cleans files into a set (cleanFiles).
func newFileSet(files []string) fileSet {
	s := fileSet{paths: cleanFiles(files)}
	for _, p := range s.paths {
		if strings.HasSuffix(p, "/") {
			s.dirs = append(s.dirs, p)
		}
	}
	return s
}

// has reports whether the set holds f: the same path, a directory of the
// set that holds f (a file or a directory under it), or, for a directory f,
// any path under it.
func (s fileSet) has(f string) bool {
	i, found := slices.BinarySearch(s.paths, f)
	if found {
		return true
	}
	if strings.HasSuffix(f, "/") && i < len(s.paths) && strings.HasPrefix(s.paths[i], f) {
		return true
	}
	return slices.ContainsFunc(s.dirs, func(d string) bool { return strings.HasPrefix(f, d) })
}

// CleanFile is f as the index keeps a repository path: forward slashes,
// trimmed, cleaned, without a leading "./", a directory keeping its
// trailing slash. ok is false for an empty path or one that leaves the
// repository. A caller that filters paths before the index (the
// orchestrator drops lockfiles) judges this form, the one the index keeps.
func CleanFile(f string) (string, bool) {
	f = strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(f, `\`, "/")), "./")
	if f == "" || strings.HasPrefix(f, "/") {
		return "", false
	}
	c := path.Clean(f)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	if strings.HasSuffix(f, "/") {
		c += "/"
	}
	return c, true
}

// cleanFiles returns the repository-relative paths in files, cleaned
// (CleanFile), distinct and sorted; a path that leaves the repository is
// dropped.
func cleanFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if c, ok := CleanFile(f); ok {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxFilesPerIssue {
		out = out[:maxFilesPerIssue]
	}
	return out
}

// cutBytes cuts s to at most max bytes on a rune boundary.
func cutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
