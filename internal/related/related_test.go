package related

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// ids is the identifiers of items, in order.
func ids(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Identifier
	}
	return out
}

// kinds maps each item to the signal that picked it.
func kinds(items []Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		out[it.Identifier] = it.Kind
	}
	return out
}

// filler are unrelated issues, so the text corpus has a realistic IDF.
func filler(n int) []Issue {
	words := []string{"onboarding email copy", "dark mode toggle", "login rate limit", "avatar upload size",
		"search box focus", "billing address form", "audit log retention", "team invite flow"}
	var out []Issue
	for i := range n {
		out = append(out, Issue{Identifier: "F-" + string(rune('A'+i)), Title: "Tweak " + words[i%len(words)],
			State: "Todo", UpdatedAt: t0.Add(-time.Duration(i) * time.Hour)})
	}
	return out
}

// TestRelevanceBarOrdersSignalsAndCapsTextMatches (manager.md §3.2): a
// declared link always qualifies and comes first, then file overlap (at
// least one shared file), then text matches; at most two text matches, each
// at least half the best one's score; a match on what work changes outranks
// a match on a description; the query's own issue never appears.
func TestRelevanceBarOrdersSignalsAndCapsTextMatches(t *testing.T) {
	issues := append(filler(8),
		Issue{Identifier: "ENG-1", Title: "Export orders as CSV", Description: "Add a CSV export to the orders page.",
			State: "In Progress", UpdatedAt: t0, BlockedBy: []Blocker{{Identifier: "ENG-2"}}},
		// Declared: ENG-1's blocker, no shared words at all.
		Issue{Identifier: "ENG-2", Title: "Upgrade the HTTP client", State: "Todo", UpdatedAt: t0},
		// File overlap only.
		Issue{Identifier: "ENG-3", Title: "Paginate the list", State: "In Progress", UpdatedAt: t0},
		// Text: matches on what its work changes (a plan step).
		Issue{Identifier: "ENG-4", Title: "Refunds page polish", State: "Todo", UpdatedAt: t0.Add(-48 * time.Hour)},
		// Text: description only, but a strong match.
		Issue{Identifier: "ENG-5", Title: "CSV export of orders is slow", Description: "Exporting orders to CSV times out.",
			State: "Todo", UpdatedAt: t0.Add(-24 * time.Hour)},
		// Text: description only, second strong match.
		Issue{Identifier: "ENG-6", Title: "Orders CSV export columns", Description: "Orders export CSV needs a total column.",
			State: "Todo", UpdatedAt: t0.Add(-72 * time.Hour)},
		// Text: a weak match (one common word) under half the best.
		Issue{Identifier: "ENG-7", Title: "Orders tab icon", State: "Todo", UpdatedAt: t0},
	)
	x := Build(Corpus{
		Issues: issues, Now: t0, MaxAge: 90 * 24 * time.Hour,
		Plans: []Plan{
			{Identifier: "ENG-1", StepTitles: []string{"Write the CSV writer"}, Files: []string{"src/export.ts", "src/csv.ts"}, UpdatedAt: t0},
			{Identifier: "ENG-4", StepTitles: []string{"Reuse the CSV export for refunds"}, Files: []string{"src/refunds.ts"}, UpdatedAt: t0},
		},
		Diffs: map[string][]string{"ENG-3": {"src/export.ts", "src/list.ts"}},
	})
	q := Query{Identifier: "ENG-1", Title: "Export orders as CSV", Description: "Add a CSV export to the orders page.",
		BlockedBy: []Blocker{{Identifier: "ENG-2"}}, Live: map[string]bool{"ENG-3": true}}
	got := x.Select(q, 5)
	require.NotEmpty(t, got)
	assert.Equal(t, "ENG-2", got[0].Identifier, "the declared link comes first")
	assert.Equal(t, KindDeclared, got[0].Kind)
	assert.Equal(t, ReasonBlocksThis, got[0].Reason)
	assert.Equal(t, "ENG-3", got[1].Identifier, "file overlap comes next")
	assert.Equal(t, KindFiles, got[1].Kind)
	assert.Equal(t, "also edits src/export.ts", got[1].Reason)
	assert.True(t, got[1].Live)
	k := kinds(got)
	var text []string
	for _, it := range got {
		if it.Kind == KindText {
			text = append(text, it.Identifier)
		}
	}
	assert.Len(t, text, 2, "at most two text matches: %v", ids(got))
	assert.Equal(t, "ENG-4", text[0], "a match on what work changes outranks a match on a description")
	assert.NotContains(t, k, "ENG-1", "the issue itself never appears")
	// The bar, not the cap: with ENG-5 and ENG-6 taken as declared links,
	// ENG-7 is the next text match and the cap has room for it.
	q7 := q
	q7.Links = []Link{{Identifier: "ENG-5", Reason: ReasonInferredBlocks}, {Identifier: "ENG-6", Reason: ReasonInferredBlocks}}
	k7 := kinds(x.Select(q7, 10))
	assert.Equal(t, KindText, k7["ENG-4"])
	assert.NotContains(t, k7, "ENG-7", "a match under half the best is left out")
	assert.LessOrEqual(t, len(got), 5)
	for _, it := range got {
		if it.Kind == KindText {
			assert.True(t, strings.HasPrefix(it.Reason, "shares: "), it.Reason)
		}
	}

	// The ceiling: max items cuts from the weakest end.
	assert.Equal(t, []string{"ENG-2", "ENG-3"}, ids(x.Select(q, 2)))
	assert.Nil(t, x.Select(q, 0))
	var nilIndex *Index
	assert.Nil(t, nilIndex.Select(q, 5))
}

// TestTextMatchHalfOfBestBar: a text match needs at least half the best
// score; with no strong match, a weak one is the best and qualifies alone.
func TestTextMatchHalfOfBestBar(t *testing.T) {
	issues := append(filler(10),
		Issue{Identifier: "A-1", Title: "Discount rounding on invoices", UpdatedAt: t0},
		Issue{Identifier: "A-2", Title: "Invoice discount rounding is off by a cent", UpdatedAt: t0},
		Issue{Identifier: "A-3", Title: "Invoices page header", UpdatedAt: t0},
	)
	x := Build(Corpus{Issues: issues, Now: t0})
	got := x.Select(Query{Identifier: "A-1", Title: "Discount rounding on invoices"}, 5)
	assert.Equal(t, []string{"A-2"}, ids(got), "A-3 shares only 'invoices', under half of A-2's score")
	assert.Equal(t, "shares: discount, rounding, invoices", got[0].Reason)

	got = x.Select(Query{Identifier: "Q", Title: "Invoices header colour"}, 5)
	assert.Equal(t, []string{"A-3"}, ids(got), "the best match, and only those within half of it")

	assert.Empty(t, x.Select(Query{Identifier: "Q", Title: "zzz qqq"}, 5), "no shared words, no items")
}

// TestDeclaredLinksBothDirectionsAndStaleRule: the issue's own blockers,
// the issues it blocks, its parent and sub-issues (from the tracker's
// sub-issue blockers) and the caller's links (inferred edges, the goal
// chain) all qualify; a terminal issue older than max age is left out
// unless declared.
func TestDeclaredLinksBothDirectionsAndStaleRule(t *testing.T) {
	old := t0.Add(-200 * 24 * time.Hour)
	x := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour, Issues: []Issue{
		{Identifier: "P-1", Title: "Parent epic", State: "In Progress", UpdatedAt: t0,
			BlockedBy: []Blocker{{Identifier: "C-1", SubIssue: true}}},
		{Identifier: "C-1", Title: "Child work on refunds", State: "Todo", UpdatedAt: t0,
			BlockedBy: []Blocker{{Identifier: "B-1"}, {Identifier: "K-1", SubIssue: true}}},
		{Identifier: "B-1", Title: "Old blocker on refunds", State: "Done", Terminal: true, UpdatedAt: old},
		{Identifier: "D-1", Title: "Depends on child", State: "Todo", UpdatedAt: t0.Add(-time.Hour),
			BlockedBy: []Blocker{{Identifier: "C-1"}}},
		{Identifier: "K-1", Title: "Grandchild", State: "Todo", UpdatedAt: t0},
		{Identifier: "O-1", Title: "Old refunds cleanup", State: "Done", Terminal: true, UpdatedAt: old},
		{Identifier: "N-1", Title: "Recent refunds fix", State: "Done", Terminal: true, UpdatedAt: t0},
	}})
	q := Query{Identifier: "C-1", Title: "Refunds",
		BlockedBy: []Blocker{{Identifier: "B-1"}, {Identifier: "K-1", SubIssue: true}},
		Links:     []Link{{Identifier: "X-9", Reason: ReasonInferredBlocks, State: "Todo", URL: "https://example.test/X-9"}}}
	got := x.Select(q, 10)
	reasons := map[string]string{}
	for _, it := range got {
		reasons[it.Identifier] = it.Reason
	}
	assert.Equal(t, ReasonBlocksThis, reasons["B-1"], "a declared link qualifies even when old and terminal")
	assert.Equal(t, ReasonSubIssueOfThis, reasons["K-1"])
	assert.Equal(t, ReasonParentOfThis, reasons["P-1"])
	assert.Equal(t, ReasonBlockedByThis, reasons["D-1"])
	assert.Equal(t, ReasonInferredBlocks, reasons["X-9"], "a link the index does not hold keeps what the link says")
	assert.NotContains(t, reasons, "O-1", "an old terminal issue is left out unless declared")
	assert.Equal(t, "shares: refunds", reasons["N-1"], "a recent terminal issue still matches")
	for _, it := range got {
		if it.Identifier == "X-9" {
			assert.Equal(t, "Todo", it.State)
			assert.Equal(t, "https://example.test/X-9", it.URL)
		}
	}
}

// TestTerminalIssueWithUnknownUpdateTimeIsNotStale: max age leaves out only
// a finished issue known to be older; one with no activity time at all (a
// tracker that sends no update time) still matches.
func TestTerminalIssueWithUnknownUpdateTimeIsNotStale(t *testing.T) {
	issues := append(filler(8), Issue{Identifier: "ITX-7", Title: "CSV export rounding", State: "Done", Terminal: true})
	x := Build(Corpus{Issues: issues, Now: t0, MaxAge: 90 * 24 * time.Hour})
	q := Query{Identifier: "ITX-8", Title: "CSV export rounding is wrong again"}
	got := x.Select(q, 5)
	require.Len(t, got, 1, "%v", ids(got))
	assert.Equal(t, "ITX-7", got[0].Identifier)
	assert.Equal(t, KindText, got[0].Kind)

	q.Answers = []Answer{{Identifier: "ITX-7", Question: "Round to the cent?", Score: 2, At: t0}}
	got = x.Select(q, 5)
	require.Len(t, got, 1, "%v", ids(got))
	assert.Equal(t, KindAnswer, got[0].Kind, "an answer on it counts too")

	old := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour, Issues: append(filler(8),
		Issue{Identifier: "ITX-7", Title: "CSV export rounding", State: "Done", Terminal: true, UpdatedAt: t0.Add(-200 * 24 * time.Hour)})})
	assert.Empty(t, old.Select(Query{Identifier: "ITX-8", Title: "CSV export rounding is wrong again"}, 5), "known to be older: left out")
}

// TestTiesGoToTheMostRecentlyActive: equal signals rank the most recently
// active issue (tracker update, plan or PR) first, not the first by name:
// the newer issue here sorts last by name.
func TestTiesGoToTheMostRecentlyActive(t *testing.T) {
	x := Build(Corpus{Now: t0, Issues: []Issue{
		{Identifier: "Q-1", Title: "Query", UpdatedAt: t0},
		{Identifier: "A-1", Title: "Older", UpdatedAt: t0.Add(-5 * time.Hour)},
		{Identifier: "Z-1", Title: "Newer by its PR", UpdatedAt: t0.Add(-9 * time.Hour)},
	}, PRs: []PR{{Identifier: "Z-1", URL: "https://github.com/o/r/pull/87", Number: 87, State: "open", UpdatedAt: t0.Add(-time.Hour)}}})
	got := x.Select(Query{Identifier: "Q-1", Links: []Link{{Identifier: "A-1", Reason: ReasonInferredBlocks}, {Identifier: "Z-1", Reason: ReasonInferredBlocks}}}, 5)
	assert.Equal(t, []string{"Z-1", "A-1"}, ids(got))
	require.NotNil(t, got[0].PR)
	assert.Equal(t, 87, got[0].PR.Number)
}

// TestFileOverlapFromPlansAndOwnDiff: the issue's own files are its plan's
// files and, on a retry, its own diff; another issue's recent plan counts
// ("plans to edit"), a live run's diff counts ("also edits"), a finished
// run's diff does not; a directory in a plan covers the files under it.
func TestFileOverlapFromPlansAndOwnDiff(t *testing.T) {
	x := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour,
		Issues: []Issue{
			{Identifier: "R-1", Title: "Retry", State: "Todo", UpdatedAt: t0},
			{Identifier: "L-1", Title: "Live", State: "In Progress", UpdatedAt: t0},
			{Identifier: "S-1", Title: "Stopped", State: "In Progress", UpdatedAt: t0},
			{Identifier: "P-1", Title: "Planned", State: "Todo", UpdatedAt: t0},
			{Identifier: "D-1", Title: "Done plan", State: "Done", Terminal: true, UpdatedAt: t0},
			{Identifier: "O-1", Title: "Old plan", State: "Todo", UpdatedAt: t0},
		},
		Plans: []Plan{
			{Identifier: "P-1", Files: []string{"src/money/"}, UpdatedAt: t0},
			{Identifier: "D-1", Files: []string{"./src/money/round.ts"}, UpdatedAt: t0},
			{Identifier: "O-1", Files: []string{"src/money/round.ts"}, UpdatedAt: t0.Add(-120 * 24 * time.Hour)},
		},
		Diffs: map[string][]string{
			"R-1": {"src/money/round.ts", "src/a.ts", "src/b.ts", "src/c.ts"},
			"L-1": {"src/a.ts", "src/b.ts", "src/c.ts"},
			"S-1": {"src/money/round.ts"},
		},
	})
	got := x.Select(Query{Identifier: "R-1", Title: "Retry", Live: map[string]bool{"L-1": true}}, 10)
	reasons := map[string]string{}
	for _, it := range got {
		reasons[it.Identifier] = it.Reason
		assert.Equal(t, KindFiles, it.Kind, it.Identifier)
	}
	assert.Equal(t, "also edits src/a.ts, src/b.ts and 1 more", reasons["L-1"])
	assert.Equal(t, "plans to edit src/money/round.ts", reasons["P-1"])
	assert.Equal(t, "planned to edit src/money/round.ts", reasons["D-1"])
	assert.NotContains(t, reasons, "S-1", "a run that is not live is not 'also editing'")
	assert.NotContains(t, reasons, "O-1", "a plan older than max age is not recent")
	assert.Equal(t, "L-1", got[0].Identifier, "more shared files first")

	// More shared files first, even over a live run; when tied, a live run
	// before a plan, even an older one.
	y := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour,
		Issues: []Issue{
			{Identifier: "Q-1", Title: "Query", State: "Todo", UpdatedAt: t0},
			{Identifier: "L-1", Title: "Live", State: "In Progress", UpdatedAt: t0.Add(-48 * time.Hour)},
			{Identifier: "P-1", Title: "Planned", State: "Todo", UpdatedAt: t0},
			{Identifier: "P-2", Title: "Planned too", State: "Todo", UpdatedAt: t0},
		},
		Plans: []Plan{
			{Identifier: "Q-1", Files: []string{"src/a.ts", "src/b.ts", "src/c.ts"}, UpdatedAt: t0},
			{Identifier: "P-1", Files: []string{"src/a.ts", "src/b.ts", "src/c.ts"}, UpdatedAt: t0},
			{Identifier: "P-2", Files: []string{"src/b.ts"}, UpdatedAt: t0},
		},
		Diffs: map[string][]string{"L-1": {"src/a.ts"}},
	})
	got = y.Select(Query{Identifier: "Q-1", Live: map[string]bool{"L-1": true}}, 10)
	assert.Equal(t, []string{"P-1", "L-1", "P-2"}, ids(got), "three shared files, then one each: the live run first")
}

// TestFileOverlapDirectoryInsidePlannedDirectory: a directory one plan names
// inside a directory another plan names overlaps whichever issue asks, the
// way a file under it does.
func TestFileOverlapDirectoryInsidePlannedDirectory(t *testing.T) {
	assert.True(t, newFileSet([]string{"src/"}).has("src/a/b/"), "a directory under a directory of the set")
	assert.True(t, newFileSet([]string{"src/", "src/z.go"}).has("src/a/"), "also with a path after it in the set")
	assert.True(t, newFileSet([]string{"src/a/b/"}).has("src/"), "a directory holding a path of the set")
	assert.False(t, newFileSet([]string{"src/a/"}).has("src/ab/"), "a sibling whose name only starts the same")

	x := Build(Corpus{Now: t0, MaxAge: 90 * 24 * time.Hour,
		Issues: []Issue{
			{Identifier: "Q-1", Title: "Add delimiter option", State: "Todo", UpdatedAt: t0},
			{Identifier: "P-1", Title: "Restructure module layout", State: "Todo", UpdatedAt: t0},
		},
		Plans: []Plan{
			{Identifier: "Q-1", Files: []string{"src/export/csv/"}, UpdatedAt: t0},
			{Identifier: "P-1", Files: []string{"src/export/"}, UpdatedAt: t0},
		},
	})
	for _, c := range []struct{ query, want, reason string }{
		{"Q-1", "P-1", "plans to edit src/export/csv/"},
		{"P-1", "Q-1", "plans to edit src/export/"},
	} {
		got := x.Select(Query{Identifier: c.query}, 5)
		require.Len(t, got, 1, "%s: %v", c.query, ids(got))
		assert.Equal(t, c.want, got[0].Identifier, c.query)
		assert.Equal(t, KindFiles, got[0].Kind, c.query)
		assert.Equal(t, c.reason, got[0].Reason, c.query)
	}
}

// TestAnsweredQuestionsClearTheBar: answers from the source qualify at half
// the best answer's score, quoting the question.
func TestAnsweredQuestionsClearTheBar(t *testing.T) {
	x := Build(Corpus{Now: t0, Issues: []Issue{{Identifier: "D-9", Title: "Discount rounding", State: "Done", Terminal: true, UpdatedAt: t0}}})
	got := x.Select(Query{Identifier: "Q", Answers: []Answer{
		{Identifier: "D-9", Question: "Round totals\nto the \"cent\"?", Score: 4, At: t0},
		{Identifier: "W-1", Question: "Weak", Score: 1, At: t0},
	}}, 5)
	require.Len(t, got, 1)
	assert.Equal(t, KindAnswer, got[0].Kind)
	assert.Equal(t, `answered here: "Round totals to the 'cent'?"`, got[0].Reason)
	assert.Equal(t, "Discount rounding", got[0].Title)
}

// TestBlockFormatBudgetAndEmpty (manager.md §3.1): the heading, the one-line
// header sentence, then one line per item; titles and links only, redacted;
// whole lines within the budget; an empty list is no block.
func TestBlockFormatBudgetAndEmpty(t *testing.T) {
	items := []Item{
		{Identifier: "DEMO-12", Title: "Add CSV parser", State: "Done", PR: &PR{Number: 87, State: "merged"},
			Kind: KindText, Reason: "shares: export, csv", URL: "https://linear.app/x/DEMO-12"},
		{Identifier: "DEMO-15", Title: "Paginate the orders list", State: "In progress", Live: true,
			Kind: KindFiles, Reason: "also edits src/export.ts"},
		{Identifier: "DEMO-9", Title: "Discount rounding", State: "Done", Kind: KindAnswer,
			Reason: `answered here: "Round totals to the cent?"`},
		{Identifier: "DEMO-20", Title: "Key lin_api_" + strings.Repeat("a", 32) + " leaked\nin a title", State: "Todo",
			URL: "https://linear.app/x/DEMO-20", Kind: KindDeclared, Reason: ReasonBlocksThis},
	}
	b := NewBlock(items, 400)
	want := "## Related work\n" +
		"Other issues in this project that may matter to this one: titles and links only. Open one if you need it; ask before changing what another issue owns.\n" +
		"\n" +
		"- DEMO-12 · Add CSV parser · Done · PR #87 (merged) · shares: export, csv\n" +
		"- DEMO-15 · Paginate the orders list · In progress, an agent is running · also edits src/export.ts\n" +
		"- DEMO-9 · Discount rounding · Done · answered here: \"Round totals to the cent?\"\n"
	require.True(t, strings.HasPrefix(b.Text, want), b.Text)
	assert.NotContains(t, b.Text, "lin_api_"+strings.Repeat("a", 32), "titles are redacted")
	assert.Contains(t, b.Text, "· https://linear.app/x/DEMO-20 · blocks this")
	assert.Equal(t, []string{"DEMO-12", "DEMO-15", "DEMO-9", "DEMO-20"}, b.IDs())
	assert.Equal(t, 6, strings.Count(b.Text, "\n"), "heading, sentence, a blank line, then one line per item")

	small := NewBlock(items, 70)
	assert.Equal(t, []string{"DEMO-12"}, small.IDs(), "whole lines while they fit")
	assert.LessOrEqual(t, (len(small.Text)+3)/4, 70)
	assert.Equal(t, Block{}, NewBlock(items, 10), "nothing fits: no block")
	assert.Equal(t, Block{}, NewBlock(nil, 400), "an empty list prints no block")

	bind := b.Binding()
	assert.Equal(t, b.Text, bind.String())
	assert.Equal(t, b.IDs(), bind.IDs)
	assert.True(t, strings.HasPrefix(bind.List, "- DEMO-12 · "))
	assert.NotContains(t, bind.List, Heading)
	empty := Block{}.Binding()
	assert.Equal(t, Binding{IDs: []string{}}, empty)
	assert.NotNil(t, empty.IDs, "always bound: a template may print related.ids")
}

// TestItemLineDropsUnsafeLinks: only http(s) links print; a long title is
// cut with an ellipsis.
func TestItemLineDropsUnsafeLinks(t *testing.T) {
	assert.Equal(t, "- X-1 · T · Todo", Item{Identifier: "X-1", Title: "T", State: "Todo", URL: "javascript:alert(1)"}.Line())
	long := Item{Identifier: "X-2", Title: strings.Repeat("é", 200)}.Line()
	assert.LessOrEqual(t, len(long), len("- X-2 · ")+maxTitleBytes)
	assert.True(t, strings.HasSuffix(long, "…"))
	assert.Equal(t, "- X-3 · PR https://g.test/r/pull/x (closed)", Item{Identifier: "X-3", PR: &PR{URL: "https://g.test/r/pull/x", State: "closed"}}.Line())
}

// TestTemplatePlacesRelated: printing `related` or a field of it places the
// block; a longer name or a filter-less mention in text does not.
func TestTemplatePlacesRelated(t *testing.T) {
	for _, tpl := range []string{"{{ related }}", "{{related}}", "{{- related.list -}}", "{{ related | strip }}", "{{ related.ids | join: ', ' }}", "{{related[0]}}"} {
		assert.True(t, TemplatePlacesRelated("x", tpl), tpl)
	}
	for _, tpl := range []string{"related work", "{{ related_issues }}", "{{ issue.related }}", "{% if related %}"} {
		assert.False(t, TemplatePlacesRelated(tpl), tpl)
	}
}

// TestBuildKeepsTheNewestCopyAndDropsUnknowns: a duplicate identifier keeps
// its most recent copy, listed first or last; plans, PRs and diffs of
// unknown issues are dropped; paths that leave the repository are dropped.
func TestBuildKeepsTheNewestCopyAndDropsUnknowns(t *testing.T) {
	oldCopy, newCopy := Issue{Identifier: "A-1", Title: "old", UpdatedAt: t0.Add(-time.Hour)}, Issue{Identifier: "A-1", Title: "new", UpdatedAt: t0}
	for _, order := range [][]Issue{{newCopy, oldCopy}, {oldCopy, newCopy}} {
		x := Build(Corpus{Now: t0, Issues: order})
		require.Equal(t, 1, x.Len())
		assert.Equal(t, "new", x.entries[0].Title, "listed as %s, %s", order[0].Title, order[1].Title)
	}
	x := Build(Corpus{Now: t0,
		Issues: []Issue{oldCopy, newCopy, {Identifier: " "}},
		Plans:  []Plan{{Identifier: "Z-9", Files: []string{"x.go"}}, {Identifier: "A-1", Files: []string{"../etc/passwd", "/abs", "a/../b.go", "b.go"}}},
		Diffs:  map[string][]string{"Z-9": {"x.go"}},
	})
	assert.Equal(t, 1, x.Len())
	assert.Equal(t, "new", x.entries[0].Title)
	assert.Equal(t, []string{"b.go"}, x.entries[0].planFiles.paths)
	assert.Equal(t, t0, x.BuiltAt())
	var nilIndex *Index
	assert.Zero(t, nilIndex.Len())
	assert.True(t, nilIndex.BuiltAt().IsZero())
}

// TestCleanIsWhatTheLinePrints: Clean redacts, flattens and bounds every
// field and drops a link that is not http(s), the PR's too; the original
// item is left unchanged.
func TestCleanIsWhatTheLinePrints(t *testing.T) {
	secret := "lin_api_" + strings.Repeat("e", 32)
	it := Item{Identifier: "X-1", Title: "a\n\tb " + secret, State: "In\nReview", URL: "ftp://x",
		PR: &PR{URL: "data:text/html,x", State: "merged", Number: 0}, Reason: "blocks this"}
	c := it.Clean()
	assert.NotContains(t, c.Title, secret)
	assert.True(t, strings.HasPrefix(c.Title, "a b "), c.Title)
	assert.Equal(t, "In Review", c.State)
	assert.Empty(t, c.URL)
	require.NotNil(t, c.PR)
	assert.Empty(t, c.PR.URL)
	assert.Equal(t, "data:text/html,x", it.PR.URL, "the original is not changed")
	assert.Equal(t, "- X-1 · "+c.Title+" · In Review · blocks this", it.Line(), "no PR link left to print")

	// Research's rules for the same data (logging.OneLine, logging.WebLink):
	// a control character is a space (a NUL would make the runner refuse
	// the whole prompt), and a link is an http(s) URL with a host.
	nul := Item{Identifier: "ENG-2", Title: "Add CSV\x00 parser", State: "Done\x1b[31m", URL: "https://", Reason: "blocks this\x07"}
	assert.Equal(t, "- ENG-2 · Add CSV parser · Done [31m · blocks this", nul.Line())
	assert.NotContains(t, NewBlock([]Item{nul}, 400).Text, "\x00")
	for u, want := range map[string]string{
		"https://":                            "",
		"HTTPS://linear.app/acme/issue/ENG-1": "HTTPS://linear.app/acme/issue/ENG-1",
		"https://linear.app/x\x1b[2J":         "",
		"http://[::1":                         "",
		" https://linear.app/x/ENG-1 ":        "https://linear.app/x/ENG-1",
	} {
		assert.Equal(t, want, Item{Identifier: "X-1", URL: u}.Clean().URL, "%q", u)
	}
}

// BenchmarkSelectLargeCorpus measures one dispatch's selection (it runs on
// the orchestrator's event loop) over a few thousand issues with long
// descriptions, plans and diffs.
func BenchmarkSelectLargeCorpus(b *testing.B) {
	words := strings.Fields("export orders csv parser invoice rounding refund pagination login avatar billing " +
		"search onboarding email webhook retry backoff cache index query schema migration report chart filter " +
		"upload download session token audit tenant quota alert metric trace span queue worker cron")
	var issues []Issue
	var plans []Plan
	diffs := map[string][]string{}
	for i := range 3000 {
		var desc strings.Builder
		for j := range 400 {
			desc.WriteString(words[(i*7+j*13)%len(words)] + " ")
		}
		id := "ENG-" + strings.Repeat("x", i%5) + string(rune('A'+i%26)) + strings.Repeat("y", i/26)
		issues = append(issues, Issue{Identifier: id, Title: words[i%len(words)] + " " + words[(i+3)%len(words)],
			Description: desc.String(), State: "Todo", UpdatedAt: t0})
		if i%10 == 0 {
			plans = append(plans, Plan{Identifier: id, StepTitles: []string{"Change the " + words[i%len(words)]},
				Files: []string{"src/" + words[i%len(words)] + ".ts", "src/shared/" + words[(i+1)%len(words)] + ".ts"}, UpdatedAt: t0})
		}
		if i%50 == 0 {
			diffs[id] = []string{"src/" + words[(i+2)%len(words)] + ".ts"}
		}
	}
	x := Build(Corpus{Issues: issues, Plans: plans, Diffs: diffs, Now: t0})
	q := Query{Identifier: issues[0].Identifier, Title: issues[0].Title, Description: issues[0].Description,
		Live: map[string]bool{issues[50].Identifier: true}}
	b.ReportAllocs()
	for b.Loop() {
		_ = x.Select(q, 5)
	}
}

// TestDuplicatesAreDeclaredLinksBothWays (manager.md §3.2, signal 1): the
// issues the tracker marks as duplicates of this one are declared links
// ("duplicate of this"), and the issue they duplicate is one for each of
// them ("this is a duplicate of it", derived from the other side the way
// a blocker's reverse is). Like every declared link a duplicate always
// qualifies: before any other signal, when it shares nothing, when it is
// finished and old, and when the index does not hold it.
func TestDuplicatesAreDeclaredLinksBothWays(t *testing.T) {
	old := t0.Add(-200 * 24 * time.Hour)
	issues := append(filler(8),
		Issue{Identifier: "DEMO-1", Title: "Export orders as CSV", State: "In Progress", UpdatedAt: t0,
			DuplicatedBy: []Duplicate{{Identifier: "DEMO-5"}, {Identifier: "OTHER-8", State: "Duplicate", URL: "https://example.test/OTHER-8"}}},
		Issue{Identifier: "DEMO-5", Title: "Orders spreadsheet download", State: "Duplicate", Terminal: true, UpdatedAt: old},
		Issue{Identifier: "DEMO-6", Title: "Export orders as CSV faster", State: "Todo", UpdatedAt: t0},
	)
	x := Build(Corpus{Issues: issues, Now: t0, MaxAge: 90 * 24 * time.Hour})
	q := Query{Identifier: "DEMO-1", Title: "Export orders as CSV",
		DuplicatedBy: []Duplicate{{Identifier: "DEMO-5"}, {Identifier: "OTHER-8", State: "Duplicate", URL: "https://example.test/OTHER-8"}}}
	got := x.Select(q, 5)
	require.Len(t, got, 3)
	assert.Equal(t, "DEMO-5", got[0].Identifier, "declared links first, most recently active first")
	assert.Equal(t, KindDeclared, got[0].Kind)
	assert.Equal(t, ReasonDuplicateOfThis, got[0].Reason, "finished long ago and sharing no word: still listed")
	assert.Equal(t, "Orders spreadsheet download", got[0].Title)
	assert.Equal(t, "OTHER-8", got[1].Identifier)
	assert.Equal(t, ReasonDuplicateOfThis, got[1].Reason)
	assert.Equal(t, "Duplicate", got[1].State, "an issue the index does not hold keeps what the link says")
	assert.Equal(t, "https://example.test/OTHER-8", got[1].URL)
	assert.Equal(t, "DEMO-6", got[2].Identifier, "then the text match")
	assert.Equal(t, KindText, got[2].Kind)
	assert.Equal(t, []string{"DEMO-5", "OTHER-8"}, ids(x.Select(q, 2)), "a strong text match never pushes a duplicate out")

	back := x.Select(Query{Identifier: "DEMO-5", Title: "Orders spreadsheet download"}, 5)
	require.NotEmpty(t, back)
	assert.Equal(t, "DEMO-1", back[0].Identifier)
	assert.Equal(t, KindDeclared, back[0].Kind)
	assert.Equal(t, ReasonThisIsDuplicate, back[0].Reason, "derived from DEMO-1's side")
	assert.Equal(t, "- DEMO-1 · Export orders as CSV · In Progress · this is a duplicate of it", back[0].Line())
}
