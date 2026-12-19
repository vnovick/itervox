package issueplan

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goldenPlan exercises every part of the rendered handoff: a summary, steps
// with detail, files, size and shared code, the flow, decided, recommended
// and open questions, the lists, the checks and the operator's note.
func goldenPlan() Plan {
	at := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	return Plan{
		Identifier: "DEMO-12", Revision: 3, Grounded: false, ApprovedAt: &at,
		Summary: "Round totals to the cent once, on the order total.",
		Steps: []Step{
			{ID: "s1", Title: "Round once, on the total", Detail: "Drop the per-line rounding.\nKeep the half-even rule.",
				Files: []string{"internal/money/round.go", "internal/money/round_test.go"}, Size: "S"},
			{ID: "s2", Title: "Same rounding in the receipt", Files: []string{"web/src/receipt/Total.tsx"}, Size: "M",
				Shared: true, DependsOn: []string{"s1"}},
			{ID: "s3", Title: "Document the rule"},
		},
		Flow: &Flow{
			Nodes: []FlowNode{{ID: "n1", Label: "Cart", Status: NodeUnchanged}, {ID: "n2", Label: "Rounding", Status: NodeChanged},
				{ID: "n3", Label: "Receipt", Status: NodeNew}},
			Edges: []FlowEdge{{From: "n1", To: "n2", Label: "totals"}, {From: "n2", To: "n3", New: true}},
		},
		Questions: []Question{
			{ID: "q1", Text: "Round half up or half even?", Options: []string{"half up", "half even"}, Recommended: intp(1)},
			{ID: "q2", Text: "Show the unrounded total?", Options: []string{"yes", "no"}, Recommended: intp(1)},
			{ID: "q3", Text: "Which currencies?"},
		},
		Answers:     map[string]string{"q1": "half even"},
		Assumptions: []string{"Totals are in minor units."},
		Risks:       []string{"Old receipts show other totals."},
		Checks:      []string{"go test ./internal/money/...", "pnpm test `receipt`"},
		Note:        "Keep it to the money package.",
	}
}

// TestRenderHandoffGolden pins the rendered handoff of a plan byte for
// byte. testdata/handoff_golden.md was rendered before failure hotspots
// could reach the handoff, so a plan without hotspot matches keeps exactly
// the handoff it had.
func TestRenderHandoffGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/handoff_golden.md")
	require.NoError(t, err)
	assert.Equal(t, string(want), RenderHandoff(goldenPlan(), nil))
}

// TestRenderHandoffWithoutMatchesIsGolden: no matches, an empty map and
// matches for steps the plan does not have all render the golden bytes.
func TestRenderHandoffWithoutMatchesIsGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/handoff_golden.md")
	require.NoError(t, err)
	assert.Equal(t, string(want), RenderHandoff(goldenPlan(), map[string][]HotspotMatch{}))
	files, dirs := hotspotRows()
	other := MatchHotspots([]Step{{ID: "s9", Files: []string{"internal/money/round.go"}}}, files, dirs)
	require.Contains(t, other, "s9")
	assert.Equal(t, string(want), RenderHandoff(goldenPlan(), other))
	assert.Nil(t, MatchHotspots(goldenPlan().Steps, nil, nil), "no hotspots result yet: nothing to note")
}

// TestRenderHandoffHotspotNotes: a step whose files fall on hotspot rows
// gets a short note under it naming each path, its counts and its issues;
// everything else is the golden handoff, byte for byte.
func TestRenderHandoffHotspotNotes(t *testing.T) {
	golden, err := os.ReadFile("testdata/handoff_golden.md")
	require.NoError(t, err)
	files, dirs := hotspotRows()
	p := goldenPlan()
	md := RenderHandoff(p, MatchHotspots(p.Steps, files, dirs))

	head := "   Earlier agent runs went wrong here. Before you change these files, look at what went wrong in those runs' issues:\n"
	want := string(golden)
	for _, ins := range []struct{ after, note string }{
		{"   Files: `internal/money/round.go`, `internal/money/round_test.go`\n", head +
			"   - `internal/money/round.go`: 2 failed, 1 PR reverted (DEMO-3, DEMO-7)\n" +
			"   - `internal/money/`: 2 failed, 1 PR reverted (DEMO-3, DEMO-7)\n"},
		{"   Files: `web/src/receipt/Total.tsx`\n", head +
			"   - `web/src/receipt/Total.tsx`: 1 change requested (DEMO-9)\n"},
	} {
		require.Equal(t, 1, strings.Count(want, ins.after))
		want = strings.Replace(want, ins.after, ins.after+ins.note, 1)
	}
	assert.Equal(t, want, md)
	assert.Equal(t, 2, strings.Count(md, "Earlier agent runs went wrong here"), "step 3 matches nothing and gets no note")
}

func TestRenderHandoffHotspotNoteIsBounded(t *testing.T) {
	var ms []HotspotMatch
	for i := range 5 {
		ms = append(ms, HotspotMatch{HotspotRow: HotspotRow{Path: "pkg" + strconv.Itoa(i) + "/", Stalled: 1, Total: 1,
			Issues: []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5", "DEMO-6", "DEMO-7"}}})
	}
	ms[0].Path = "odd`name\nnext.go"
	p := Plan{Identifier: "DEMO-12", Revision: 1, Grounded: true, Steps: []Step{{ID: "s1", Title: "Touch it all"}}}
	md := RenderHandoff(p, map[string][]HotspotMatch{"s1": ms})
	assert.Contains(t, md, "   - `odd'name next.go`: 1 stalled (DEMO-1, DEMO-2, DEMO-3, DEMO-4, DEMO-5 and 2 more)\n",
		"one line, no backtick inside the code span, at most 5 issues")
	assert.Contains(t, md, "   - `pkg2/`: 1 stalled")
	assert.NotContains(t, md, "pkg3/", "at most 3 paths")
	assert.Contains(t, md, "   - and 2 more\n")
}
