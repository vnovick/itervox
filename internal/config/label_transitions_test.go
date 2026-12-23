package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseLabelTransitions (#368): entries parse with only_managed
// defaulting to true; names are trimmed and de-duplicated ignoring case.
func TestParseLabelTransitions(t *testing.T) {
	got, err := parseLabelTransitions([]any{
		map[string]any{"on_state": " Done ", "remove": []any{"itervox-compatible"}, "add": []any{"itervox-built", "Itervox-Built"}},
		map[string]any{"on_state": "Done", "add": []any{"closed-out"}, "only_managed": false},
	})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, LabelTransition{OnState: "Done", Remove: []string{"itervox-compatible"}, Add: []string{"itervox-built"}, OnlyManaged: true}, got[0])
	assert.False(t, got[1].OnlyManaged)

	none, err := parseLabelTransitions(nil)
	require.NoError(t, err)
	assert.Nil(t, none)
}

// TestParseLabelTransitionsRejects: a malformed entry fails the load.
func TestParseLabelTransitionsRejects(t *testing.T) {
	for name, raw := range map[string]any{
		"not a list":       map[string]any{"on_state": "Done"},
		"not an object":    []any{"Done"},
		"no on_state":      []any{map[string]any{"add": []any{"a"}}},
		"blank on_state":   []any{map[string]any{"on_state": " ", "add": []any{"a"}}},
		"nothing to do":    []any{map[string]any{"on_state": "Done"}},
		"unknown key":      []any{map[string]any{"on_state": "Done", "add": []any{"a"}, "labels": []any{"b"}}},
		"add and remove":   []any{map[string]any{"on_state": "Done", "add": []any{"a"}, "remove": []any{"A"}}},
		"blank label":      []any{map[string]any{"on_state": "Done", "add": []any{" "}}},
		"non-string label": []any{map[string]any{"on_state": "Done", "add": []any{3}}},
		"add not a list":   []any{map[string]any{"on_state": "Done", "add": "a"}},
		"only_managed str": []any{map[string]any{"on_state": "Done", "add": []any{"a"}, "only_managed": "no"}},
	} {
		_, err := parseLabelTransitions(raw)
		assert.Error(t, err, name)
	}
}

// TestLabelTransitionsFor: only the entries whose on_state is the state
// apply (Canceled never applies a Done entry), only_managed entries only
// to managed issues, and a label one entry adds is never removed.
func TestLabelTransitionsFor(t *testing.T) {
	tc := TrackerConfig{LabelTransitions: []LabelTransition{
		{OnState: "Done", Remove: []string{"itervox-compatible", "wip"}, Add: []string{"itervox-built"}, OnlyManaged: true},
		{OnState: "done", Add: []string{"wip"}, OnlyManaged: false},
	}}
	add, remove, ok := tc.LabelTransitionsFor("DONE", true)
	assert.True(t, ok)
	assert.Equal(t, []string{"itervox-built", "wip"}, add)
	assert.Equal(t, []string{"itervox-compatible"}, remove)

	add, remove, ok = tc.LabelTransitionsFor("Done", false)
	assert.True(t, ok)
	assert.Equal(t, []string{"wip"}, add)
	assert.Empty(t, remove)

	_, _, ok = tc.LabelTransitionsFor("Canceled", true)
	assert.False(t, ok, "Canceled does not trigger a Done transition")
	_, _, ok = TrackerConfig{LabelTransitions: tc.LabelTransitions[:1]}.LabelTransitionsFor("Done", false)
	assert.False(t, ok, "an only_managed entry never applies to an unmanaged issue")

	assert.True(t, tc.LabelTransitionsWatchAll())
	assert.False(t, TrackerConfig{LabelTransitions: tc.LabelTransitions[:1]}.LabelTransitionsWatchAll())
	assert.Equal(t, []string{"itervox-compatible", "wip", "itervox-built"}, tc.LabelTransitionLabels())
}
