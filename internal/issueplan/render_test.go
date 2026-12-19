package issueplan

import (
	"os"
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
	assert.Equal(t, string(want), RenderHandoff(goldenPlan()))
}
