package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/tracker"
)

// withRunLabelTransitions commits a project settings file with one label
// transition into the rig's repository and labels ENG-1 for dispatch.
func withRunLabelTransitions(t *testing.T, r *runRig, onState string) {
	t.Helper()
	p := filepath.Join(r.repo, ".itervox", "settings.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(`{ "tracker": { "label_transitions": [
  { "on_state": "`+onState+`", "remove": ["itervox-compatible"], "add": ["itervox-built"] } ] } }
`), 0o644))
	rigGit(t, r.repo, "add", "-A")
	rigGit(t, r.repo, "commit", "--quiet", "-m", "label transitions")
	rigGit(t, r.repo, "push", "--quiet", "origin", "main")
	require.NoError(t, r.mt.EditIssueLabels(context.Background(), "1", []string{"itervox-compatible"}, nil))
}

// TestRunAppliesLabelTransition (#368): `itervox run` applies the label
// transition of the state its run moved the issue into (here the
// completion state) before it exits, with no further agent turn.
func TestRunAppliesLabelTransition(t *testing.T) {
	r := newRunRig(t, "", "", implementerTurn())
	withRunLabelTransitions(t, r, "In Review")
	calls := r.mt.LabelEditCalls()

	code, out, errOut := r.run("", "--issue", "ENG-1", "--log-dir", filepath.Join(r.root, "logs"))
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	assert.Equal(t, "In Review", r.issue().State)
	assert.Equal(t, []string{"itervox-built"}, r.issue().Labels, "the run's transition was applied before it exited")
	assert.Equal(t, calls+1, r.mt.LabelEditCalls(), "one label write")
	assert.Equal(t, 1, int(r.runner.calls.Load()), "no extra agent turn")
	assert.NotContains(t, out, "label transition")
	_, err := os.Stat(filepath.Join(r.root, "logs", "label_transitions.json"))
	assert.NoError(t, err, "the ledger is kept in --log-dir")
}

// TestRunReportsUnappliedLabelTransition: a transition the tracker refuses
// is reported in the run's summary, never silently dropped.
func TestRunReportsUnappliedLabelTransition(t *testing.T) {
	prev := runLabelSettleTimeout
	runLabelSettleTimeout = 2 * time.Second
	t.Cleanup(func() { runLabelSettleTimeout = prev })
	r := newRunRig(t, "", "", implementerTurn())
	withRunLabelTransitions(t, r, "In Review")
	r.mt.FailLabelEdits(&tracker.LabelNotFoundError{Adapter: "memory", Labels: []string{"itervox-built"}})

	code, out, errOut := r.run("", "--issue", "ENG-1")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	assert.Contains(t, out+errOut, "label transition for In Review not applied")
	assert.Contains(t, out+errOut, "itervox-built")
	assert.Equal(t, []string{"itervox-compatible"}, r.issue().Labels)
}
