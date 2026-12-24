package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestLabelTransitionsLoad (#368): tracker.label_transitions loads from the
// front matter and from the project settings file (tracker is a layered
// section), and a malformed entry fails the load.
func TestLabelTransitionsLoad(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal(
		"  label_transitions:\n    - on_state: Done\n      remove: [itervox-compatible]\n      add: [itervox-built]\n")))
	require.NoError(t, err)
	assert.Equal(t, []config.LabelTransition{{OnState: "Done", Remove: []string{"itervox-compatible"},
		Add: []string{"itervox-built"}, OnlyManaged: true}}, cfg.Tracker.LabelTransitions)

	path := workflowWithContent(t, minimal(""))
	dir := filepath.Join(filepath.Dir(path), ".itervox")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.jsonc"), []byte(`{
  // the team's swap
  "tracker": { "label_transitions": [ { "on_state": "Done", "add": ["itervox-built"], "only_managed": false } ] }
}`), 0o644))
	cfg, err = config.Load(path)
	require.NoError(t, err)
	require.Len(t, cfg.Tracker.LabelTransitions, 1)
	assert.False(t, cfg.Tracker.LabelTransitions[0].OnlyManaged)

	_, err = config.Load(workflowWithContent(t, minimal("  label_transitions:\n    - on_state: Done\n")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tracker.label_transitions[0]")
}
