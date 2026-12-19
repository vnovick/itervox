package related

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The relevance bar (docs/design/manager.md §3.2): five is a ceiling, not a
// target. A declared link always qualifies; file overlap when at least one
// file is shared; an answered question or a text match only when its score
// is at least half the best one's, and no more than maxTextMatches text
// matches.
const (
	// maxTextMatches is the most text matches a selection keeps.
	maxTextMatches = 2
	// scoreBar is the share of the best score a scored match needs.
	scoreBar = 0.5
	// maxReasonFiles / maxReasonWords bound what a reason names.
	maxReasonFiles = 2
	maxReasonWords = 3
	// maxQuestionBytes bounds the answered question a reason quotes.
	maxQuestionBytes = 80
)

// Query is the issue a selection is for.
type Query struct {
	Identifier  string
	Title       string
	Description string
	// BlockedBy are the issue's own tracker blockers.
	BlockedBy []Blocker
	// DuplicatedBy are the issues the tracker marks as duplicates of it.
	DuplicatedBy []Duplicate
	// Links are declared links the caller knows beyond the tracker blockers
	// (inferred dependency edges, the goal chain's parent), strongest first.
	Links []Link
	// Live names the issues an agent is running for now.
	Live map[string]bool
	// Answers are answered questions that match the issue (an AnswerSource's
	// result).
	Answers []Answer
}

// Link is a declared relation between another issue and the query's.
type Link struct {
	Identifier string
	Reason     string
	// State and URL describe an issue the index does not hold (a blocker in
	// another project); the index's copy wins when it has one.
	State string
	URL   string
}

// Answer is an answered question that matches the query's issue
// (docs/design/manager.md §4.2).
type Answer struct {
	// Identifier is the issue the question was asked on.
	Identifier string
	// Question is the question's first line, redacted by the source.
	Question string
	Score    float64
	At       time.Time
}

// AnswerSource finds the answered questions that match an issue. The
// daemon's reads the answers log's in-memory copy (manager.md §4.2,
// cmd/itervox relatedAnswers); without one no item is picked for an
// answer. Answered is called on the
// orchestrator's event loop (a dispatch) and on HTTP goroutines, so it must
// answer from memory and never block; its scores are compared with each
// other only (the half-of-best bar).
type AnswerSource interface {
	Answered(q Query) []Answer
}

// Item is one picked issue.
type Item struct {
	Identifier string
	Title      string
	State      string
	// URL is the issue's link.
	URL string
	// PR is the issue's latest pull request, nil for none.
	PR *PR
	// Live: an agent is running for the issue.
	Live bool
	// Kind is the signal that picked it; Reason says why in a few words.
	Kind   string
	Reason string
}

// candidate is an item still being ranked.
type candidate struct {
	item     Item
	score    float64
	tier     int
	activity time.Time
}

// Select picks the items for q, strongest signal first, at most maxItems:
// declared links, then file overlap, then answered questions, then text
// matches. An issue appears once, under its strongest signal; q's own issue
// never does. Ties go to the most recently active issue.
func (x *Index) Select(q Query, maxItems int) []Item {
	if x == nil || maxItems <= 0 {
		return nil
	}
	seen := map[string]bool{q.Identifier: true}
	var out []Item
	take := func(cands []candidate) {
		for _, c := range cands {
			if len(out) == maxItems {
				return
			}
			if seen[c.item.Identifier] {
				continue
			}
			seen[c.item.Identifier] = true
			out = append(out, c.item)
		}
	}
	take(x.declared(q))
	take(x.fileOverlap(q, seen))
	take(x.answered(q, seen))
	take(x.textMatches(q, seen))
	return out
}

// item builds the item of the indexed issue at i for q.
func (x *Index) item(i int, q Query, kind, reason string) Item {
	e := x.entries[i]
	return Item{
		Identifier: e.Identifier, Title: e.Title, State: e.State, URL: e.URL, PR: e.pr,
		Live: q.Live[e.Identifier], Kind: kind, Reason: reason,
	}
}

// byStrength orders candidates by tier, score, recency, then identifier.
func byStrength(a, b candidate) int {
	return cmp.Or(
		cmp.Compare(a.tier, b.tier),
		cmp.Compare(b.score, a.score),
		b.activity.Compare(a.activity),
		cmp.Compare(a.item.Identifier, b.item.Identifier),
	)
}

// declared is q's declared links: its own blockers, its duplicates, the
// issues whose blockers or duplicates name it, then the caller's links.
// Stale terminal issues stay: a declared link always qualifies. An
// identifier the index does not hold is kept with what the link says about
// it.
func (x *Index) declared(q Query) []candidate {
	var links []Link
	for _, b := range q.BlockedBy {
		reason := ReasonBlocksThis
		if b.SubIssue {
			reason = ReasonSubIssueOfThis
		}
		links = append(links, Link{Identifier: b.Identifier, Reason: reason})
	}
	for _, d := range q.DuplicatedBy {
		links = append(links, Link{Identifier: d.Identifier, Reason: ReasonDuplicateOfThis, State: d.State, URL: d.URL})
	}
	links = append(links, x.reverse[q.Identifier]...)
	links = append(links, q.Links...)
	var out []candidate
	have := map[string]bool{}
	for _, l := range links {
		if l.Identifier == "" || l.Identifier == q.Identifier || have[l.Identifier] {
			continue
		}
		have[l.Identifier] = true
		c := candidate{item: Item{Identifier: l.Identifier, State: l.State, URL: l.URL,
			Live: q.Live[l.Identifier], Kind: KindDeclared, Reason: l.Reason}}
		if i, ok := x.byID[l.Identifier]; ok {
			c.item = x.item(i, q, KindDeclared, l.Reason)
			c.activity = x.entries[i].activity
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, byStrength)
	return out
}

// ownFiles is what q's issue changes: its plan's files and its own diff (a
// retry or a continuation of earlier work), sorted and distinct.
func (x *Index) ownFiles(q Query) []string {
	i, ok := x.byID[q.Identifier]
	if !ok {
		return nil
	}
	e := x.entries[i]
	files := slices.Concat(e.planFiles.paths, e.diff.paths)
	slices.Sort(files)
	return slices.Compact(files)
}

// fileOverlap is the issues that change a file q's issue changes: a live
// run's diff ("also edits"), else a recent plan ("plans to edit").
func (x *Index) fileOverlap(q Query, seen map[string]bool) []candidate {
	own := x.ownFiles(q)
	if len(own) == 0 {
		return nil
	}
	var out []candidate
	for i, e := range x.entries {
		if seen[e.Identifier] || e.stale {
			continue
		}
		live := q.Live[e.Identifier]
		var shared []string
		verb := ""
		if live {
			shared, verb = sharedFiles(own, e.diff), "also edits"
		}
		if len(shared) == 0 && e.planRecent {
			verb = "plans to edit"
			if e.Terminal {
				verb = "planned to edit"
			}
			shared = sharedFiles(own, e.planFiles)
		}
		if len(shared) == 0 {
			continue
		}
		tier := 1
		if live {
			tier = 0
		}
		out = append(out, candidate{
			item:  x.item(i, q, KindFiles, verb+" "+namedFiles(shared)),
			score: float64(len(shared)), tier: tier, activity: e.activity,
		})
	}
	// More shared files first; a live run before a plan when tied.
	slices.SortFunc(out, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.tier, b.tier),
			b.activity.Compare(a.activity), cmp.Compare(a.item.Identifier, b.item.Identifier))
	})
	return out
}

// sharedFiles is the files of own that theirs changes too: the same path,
// or a path under a directory either side names ("src/export/").
func sharedFiles(own []string, theirs fileSet) []string {
	if len(theirs.paths) == 0 {
		return nil
	}
	var out []string
	for _, f := range own {
		if theirs.has(f) {
			out = append(out, f)
		}
	}
	return out
}

// namedFiles names up to maxReasonFiles files and counts the rest.
func namedFiles(files []string) string {
	if len(files) <= maxReasonFiles {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(files[:maxReasonFiles], ", "), len(files)-maxReasonFiles)
}

// answered is q's answered questions that clear the bar, best first.
func (x *Index) answered(q Query, seen map[string]bool) []candidate {
	best := 0.0
	for _, a := range q.Answers {
		best = max(best, a.Score)
	}
	if best <= 0 {
		return nil
	}
	var out []candidate
	for _, a := range q.Answers {
		if a.Score < best*scoreBar || seen[a.Identifier] || a.Identifier == "" {
			continue
		}
		reason := "answered here"
		if qs := strings.TrimSpace(strings.ReplaceAll(cutBytes(oneLine(a.Question), maxQuestionBytes), `"`, "'")); qs != "" {
			reason += `: "` + qs + `"`
		}
		c := candidate{item: Item{Identifier: a.Identifier, Live: q.Live[a.Identifier], Kind: KindAnswer, Reason: reason},
			score: a.Score, activity: a.At}
		if i, ok := x.byID[a.Identifier]; ok {
			if x.entries[i].stale {
				continue
			}
			c.item = x.item(i, q, KindAnswer, reason)
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, byStrength)
	return out
}

// oneLine collapses whitespace.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
