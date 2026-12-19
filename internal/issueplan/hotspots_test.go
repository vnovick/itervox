package issueplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hotspotRows are the Repo page's rows for these tests: files and
// directories, most problems first.
func hotspotRows() (files, dirs []HotspotRow) {
	files = []HotspotRow{
		{Path: "internal/money/round.go", Failed: 2, Reverted: 1, Total: 3, Issues: []string{"DEMO-3", "DEMO-7"}},
		{Path: "web/src/receipt/Total.tsx", ChangeRequests: 1, Total: 1, Issues: []string{"DEMO-9"}},
	}
	dirs = []HotspotRow{
		{Path: "internal/", Failed: 2, Stalled: 1, Reverted: 1, Total: 4, Issues: []string{"DEMO-3", "DEMO-7", "DEMO-8"}},
		{Path: "internal/money/", Failed: 2, Reverted: 1, Total: 3, Issues: []string{"DEMO-3", "DEMO-7"}},
		{Path: "web/", ChangeRequests: 1, Total: 1, Issues: []string{"DEMO-9"}},
		{Path: "internal/money/fx/", Stalled: 1, Total: 1, Issues: []string{"DEMO-8"}},
	}
	return files, dirs
}

func TestMatchHotspotsFileRow(t *testing.T) {
	files, dirs := hotspotRows()
	got := MatchHotspots([]Step{{ID: "s1", Files: []string{"internal/money/round.go"}}}, files, dirs)
	require.Len(t, got["s1"], 1)
	m := got["s1"][0]
	assert.Equal(t, "internal/money/round.go", m.Path, "the file's own row")
	assert.Equal(t, []string{"internal/money/round.go"}, m.Files)
	assert.Equal(t, 2, m.Failed)
	assert.Equal(t, 1, m.Reverted)
	assert.Equal(t, 3, m.Total)
	assert.Equal(t, []string{"DEMO-3", "DEMO-7"}, m.Issues)
}

func TestMatchHotspotsDirectoryRow(t *testing.T) {
	files, dirs := hotspotRows()
	got := MatchHotspots([]Step{
		{ID: "s1", Files: []string{"internal/money/ceil.go", "internal/money/ceil_test.go"}},
		{ID: "s2", Files: []string{"internal/tax/rate.go"}},
	}, files, dirs)
	require.Len(t, got["s1"], 1, "two files under one directory are one match")
	assert.Equal(t, "internal/money/", got["s1"][0].Path, "the closest directory row above the file")
	assert.Equal(t, []string{"internal/money/ceil.go", "internal/money/ceil_test.go"}, got["s1"][0].Files)
	assert.Equal(t, 3, got["s1"][0].Total)
	require.Len(t, got["s2"], 1)
	assert.Equal(t, "internal/", got["s2"][0].Path, "no closer directory row: the next one up")
	assert.Equal(t, []string{"DEMO-3", "DEMO-7", "DEMO-8"}, got["s2"][0].Issues)
}

func TestMatchHotspotsPrefersTheFileRow(t *testing.T) {
	files, dirs := hotspotRows()
	got := MatchHotspots([]Step{{ID: "s1", Files: []string{"internal/money/round.go", "internal/money/fx/rates.go"}}}, files, dirs)
	require.Len(t, got["s1"], 2)
	assert.Equal(t, "internal/money/round.go", got["s1"][0].Path,
		"round.go has its own row, so internal/money/ and internal/ above it are not matched for it")
	assert.Equal(t, "internal/money/fx/", got["s1"][1].Path)
	assert.Equal(t, []string{"internal/money/fx/rates.go"}, got["s1"][1].Files)
}

func TestMatchHotspotsDirectoryStepFile(t *testing.T) {
	files, dirs := hotspotRows()
	got := MatchHotspots([]Step{
		{ID: "s1", Files: []string{"internal/money/"}},
		{ID: "s2", Files: []string{"internal/money"}},
		{ID: "s3", Files: []string{"internal/money/fx/*_test.go"}},
	}, files, dirs)
	assert.Equal(t, "internal/money/", got["s1"][0].Path, "a directory matches its own row")
	assert.Equal(t, "internal/money/", got["s2"][0].Path, "also without its trailing slash")
	assert.Equal(t, "internal/money/fx/", got["s3"][0].Path, "a pattern matches the directory it names")
}

func TestMatchHotspotsNoMatch(t *testing.T) {
	files, dirs := hotspotRows()
	steps := []Step{
		{ID: "s1", Files: []string{"docs/rounding.md", "README.md", "internals/x.go", "money/round.go"}},
		{ID: "s2"},
	}
	assert.Nil(t, MatchHotspots(steps, files, dirs), "nothing under a hotspot row: no step is listed")
	got := MatchHotspots(append(steps, Step{ID: "s3", Files: []string{"web/src/receipt/Total.tsx"}}), files, dirs)
	assert.NotContains(t, got, "s1")
	assert.NotContains(t, got, "s2")
	assert.Contains(t, got, "s3")
}

// TestMatchHotspotsNoResultYet: before the hotspot job's first result
// there are no rows, so no step has matches.
func TestMatchHotspotsNoResultYet(t *testing.T) {
	steps := []Step{{ID: "s1", Files: []string{"internal/money/round.go"}}}
	assert.Nil(t, MatchHotspots(steps, nil, nil))
	assert.Nil(t, MatchHotspots(steps, []HotspotRow{}, []HotspotRow{}))
}

func TestMatchHotspotsOrderAndRowsUntouched(t *testing.T) {
	files, dirs := hotspotRows()
	got := MatchHotspots([]Step{{ID: "s1", Files: []string{
		"web/src/cart/Cart.tsx", "internal/tax/rate.go", "web/src/receipt/Total.tsx", "internal/money/round.go",
	}}}, files, dirs)
	var paths []string
	for _, m := range got["s1"] {
		paths = append(paths, m.Path)
	}
	assert.Equal(t, []string{"internal/money/round.go", "web/src/receipt/Total.tsx", "internal/", "web/"}, paths,
		"file rows first, then directory rows, each in the rows' own order")

	got["s1"][0].Issues[0] = "CHANGED"
	assert.Equal(t, "DEMO-3", files[0].Issues[0], "a match never shares the row's issue list")
}
