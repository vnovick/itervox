package related

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// goldenCorpus is a fixture with every signal: a declared blocker, a live
// run's diff, a recent plan, an answered question, a merged PR, text matches
// on what work changes and on descriptions, and unrelated filler.
func goldenCorpus() Corpus {
	issues := append(filler(12),
		Issue{Identifier: "DEMO-1", Title: "Export orders as CSV", Description: "Add a CSV export to the orders page, with totals rounded to the cent.",
			State: "In Progress", URL: "https://example.test/DEMO-1", UpdatedAt: t0, BlockedBy: []Blocker{{Identifier: "DEMO-2"}}},
		Issue{Identifier: "DEMO-2", Title: "Upgrade the HTTP client", State: "Done", Terminal: true, URL: "https://example.test/DEMO-2", UpdatedAt: t0.Add(-2 * time.Hour)},
		Issue{Identifier: "DEMO-3", Title: "Paginate the orders list", State: "In Progress", URL: "https://example.test/DEMO-3", UpdatedAt: t0.Add(-3 * time.Hour)},
		Issue{Identifier: "DEMO-4", Title: "Add CSV parser", Description: "Parse uploaded CSV files.", State: "Done", Terminal: true,
			URL: "https://example.test/DEMO-4", UpdatedAt: t0.Add(-24 * time.Hour)},
		Issue{Identifier: "DEMO-5", Title: "Orders export is slow", Description: "The orders export to CSV times out on large shops.",
			State: "Todo", URL: "https://example.test/DEMO-5", UpdatedAt: t0.Add(-5 * time.Hour)},
		Issue{Identifier: "DEMO-6", Title: "Discount rounding", Description: "Round totals to the cent.", State: "Done", Terminal: true,
			URL: "https://example.test/DEMO-6", UpdatedAt: t0.Add(-48 * time.Hour)},
		Issue{Identifier: "DEMO-7", Title: "Refunds page polish", State: "Todo", URL: "https://example.test/DEMO-7", UpdatedAt: t0.Add(-6 * time.Hour)},
	)
	return Corpus{
		Issues: issues, Now: t0, MaxAge: 90 * 24 * time.Hour,
		Plans: []Plan{
			{Identifier: "DEMO-1", StepTitles: []string{"Write the CSV writer"}, Files: []string{"src/export.ts"}, UpdatedAt: t0},
			{Identifier: "DEMO-7", StepTitles: []string{"Reuse the orders CSV export for refunds"}, Files: []string{"src/refunds.ts"}, UpdatedAt: t0},
		},
		PRs:      []PR{{Identifier: "DEMO-4", URL: "https://github.com/o/r/pull/87", Number: 87, State: PRMerged, UpdatedAt: t0.Add(-20 * time.Hour)}},
		Handoffs: map[string][]string{"DEMO-4": {"Wired the CSV parser into uploads"}},
		Diffs:    map[string][]string{"DEMO-3": {"src/export.ts", "src/list.ts"}},
	}
}

// goldenQuery is DEMO-1's query: its blocker, the live run on DEMO-3 and an
// answered question on DEMO-6.
func goldenQuery() Query {
	return Query{Identifier: "DEMO-1", Title: "Export orders as CSV",
		Description: "Add a CSV export to the orders page, with totals rounded to the cent.",
		BlockedBy:   []Blocker{{Identifier: "DEMO-2"}}, Live: map[string]bool{"DEMO-3": true},
		Answers: []Answer{{Identifier: "DEMO-6", Question: "Round totals to the cent?", Score: 3, At: t0.Add(-48 * time.Hour)}}}
}

// goldenBlock is the block goldenQuery gets from goldenCorpus with BM25
// text matching: recorded before embeddings were added to related work, so a
// BM25 selection stays byte for byte what it was.
const goldenBlock = "## Related work\n" +
	"Other issues in this project that may matter to this one: titles and links only. Open one if you need it; ask before changing what another issue owns.\n" +
	"\n" +
	"- DEMO-2 · Upgrade the HTTP client · Done · https://example.test/DEMO-2 · blocks this\n" +
	"- DEMO-3 · Paginate the orders list · In Progress, an agent is running · https://example.test/DEMO-3 · also edits src/export.ts\n" +
	"- DEMO-6 · Discount rounding · Done · https://example.test/DEMO-6 · answered here: \"Round totals to the cent?\"\n" +
	"- DEMO-7 · Refunds page polish · Todo · https://example.test/DEMO-7 · shares: page, export, csv\n" +
	"- DEMO-4 · Add CSV parser · Done · PR #87 (merged) · shares: add, csv"

// goldenTextBlock is the block of DEMO-5, which only text relates to
// anything, recorded with goldenBlock.
const goldenTextBlock = "## Related work\n" +
	"Other issues in this project that may matter to this one: titles and links only. Open one if you need it; ask before changing what another issue owns.\n" +
	"\n" +
	"- DEMO-1 · Export orders as CSV · In Progress · https://example.test/DEMO-1 · shares: export, csv, orders\n" +
	"- DEMO-7 · Refunds page polish · Todo · https://example.test/DEMO-7 · shares: export, csv, orders"

// TestBM25BlockIsByteIdenticalToBefore pins the block of a fixture with
// every signal to the text related work printed before embeddings existed.
func TestBM25BlockIsByteIdenticalToBefore(t *testing.T) {
	x := Build(goldenCorpus())
	b := NewBlock(x.Select(goldenQuery(), 5), 400)
	assert.Equal(t, goldenBlock, b.Text)
	text := NewBlock(x.Select(Query{Identifier: "DEMO-5", Title: "Orders export is slow",
		Description: "The orders export to CSV times out on large shops."}, 5), 400)
	assert.Equal(t, goldenTextBlock, text.Text)
}
