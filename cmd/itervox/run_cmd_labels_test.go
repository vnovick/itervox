package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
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

// writeStaleLedger writes a label transitions ledger with n watched issues
// the tracker does not have, all seen long ago: a --log-dir shared with
// earlier runs.
func writeStaleLedger(t *testing.T, dir string, n int) {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	ledger := map[string]orchestrator.LabelWatch{}
	for i := range n {
		id := "stale-" + strconv.Itoa(i)
		ledger[id] = orchestrator.LabelWatch{IssueID: id, Identifier: "OLD-" + strconv.Itoa(i), Managed: true,
			State: "In Review", EnteredAt: old, SeenAt: old}
	}
	data, err := json.Marshal(ledger)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "label_transitions.json"), data, 0o644))
}

// TestRunAppliesLabelTransitionWithFullLedger (#368): with three times
// more watched issues in the shared --log-dir ledger than one by-ID read
// takes,
// the run still reads its own issue (it just left the poll, so it is read
// first) and settles only on that read: the label lands.
func TestRunAppliesLabelTransitionWithFullLedger(t *testing.T) {
	r := newRunRig(t, "", "", implementerTurn())
	// The earlier runs' issues still exist, in review: every read returns
	// them, so they are never dropped and fill every batch.
	const stale = 150
	issues := []domain.Issue{{ID: "1", Identifier: "ENG-1", Title: "Add the feature", State: "Todo"}}
	for i := range stale {
		issues = append(issues, domain.Issue{ID: "stale-" + strconv.Itoa(i), Identifier: "OLD-" + strconv.Itoa(i), Title: "old", State: "In Review"})
	}
	r.mt = tracker.NewMemoryTracker(issues, []string{"Todo", "In Progress"}, []string{"Done"})
	withRunLabelTransitions(t, r, "Done")
	logs := filepath.Join(r.root, "logs")
	writeStaleLedger(t, logs, stale)
	// The agent moves its issue to Done during the run (move_state).
	r.runner.fn = func(rt runTurn) (agent.TurnResult, error) {
		res, err := implementerTurn()(rt)
		r.mt.SetIssueState("1", "Done")
		return res, err
	}

	code, out, errOut := r.run("", "--issue", "ENG-1", "--log-dir", logs)
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	assert.Equal(t, "Done", r.issue().State)
	assert.Equal(t, []string{"itervox-built"}, r.issue().Labels, "the run's own issue was read and transitioned")
	assert.NotContains(t, out+errOut, "not applied")
}

// failingStateReads fails every by-ID state read once fail is set.
type failingStateReads struct {
	*tracker.MemoryTracker
	fail atomic.Bool
}

// UpdateIssueState moves the issue; the move to the completion state (the
// run's last tracker write) turns the state reads off.
func (f *failingStateReads) UpdateIssueState(ctx context.Context, id, state string) error {
	err := f.MemoryTracker.UpdateIssueState(ctx, id, state)
	if state == "In Review" {
		f.fail.Store(true)
	}
	return err
}

func (f *failingStateReads) FetchIssueStatesByIDs(ctx context.Context, ids []string) ([]domain.Issue, error) {
	if f.fail.Load() {
		return nil, errors.New("tracker down")
	}
	return f.MemoryTracker.FetchIssueStatesByIDs(ctx, ids)
}

// TestRunWarnsWhenItsIssueCannotBeRead (#368): when the reads after the
// run fail, the run does not count that as settled: it waits out the cap
// and warns that the transition may not have been applied.
func TestRunWarnsWhenItsIssueCannotBeRead(t *testing.T) {
	prev := runLabelSettleTimeout
	runLabelSettleTimeout = 2 * time.Second
	t.Cleanup(func() { runLabelSettleTimeout = prev })
	r := newRunRig(t, "", "", implementerTurn())
	withRunLabelTransitions(t, r, "In Review")
	tr := &failingStateReads{MemoryTracker: r.mt}
	prevDeps := newIssueRunDeps
	newIssueRunDeps = func() issueRunDeps {
		d := prevDeps()
		d.tracker = func(*config.Config) (tracker.Tracker, error) { return tr, nil }
		return d
	}
	t.Cleanup(func() { newIssueRunDeps = prevDeps })

	code, out, errOut := r.run("", "--issue", "ENG-1")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	assert.Contains(t, out+errOut, "was not read, so a transition may not have been applied")
	assert.Equal(t, []string{"itervox-compatible"}, r.issue().Labels)
}

// TestRunLabelsSettledPredicate: settled only on the run's own issue's
// read after the run settled; another issue's read (the global stamp), an
// older read, or an owed edit is not.
func TestRunLabelsSettledPredicate(t *testing.T) {
	since := time.Now()
	snap := orchestrator.State{TerminalStates: []string{"Done"}, LabelWatch: map[string]orchestrator.LabelWatch{}}
	assert.True(t, runLabelsSettled(snap, "1", since), "not watched: nothing to do")

	snap.LabelWatchReadAt = since.Add(time.Second) // some read ran, of other issues
	snap.LabelWatch["1"] = orchestrator.LabelWatch{IssueID: "1", State: "In Progress"}
	assert.False(t, runLabelsSettled(snap, "1", since), "a read that did not return this issue does not count")
	snap.LabelWatch["1"] = orchestrator.LabelWatch{IssueID: "1", State: "In Progress", ReadAt: since.Add(-time.Second)}
	assert.False(t, runLabelsSettled(snap, "1", since), "a read launched before the run settled does not count")
	snap.LabelWatch["1"] = orchestrator.LabelWatch{IssueID: "1", State: "In Review", ReadAt: since.Add(time.Second)}
	assert.True(t, runLabelsSettled(snap, "1", since), "its own read after the run settled")
	snap.LabelWatch["1"] = orchestrator.LabelWatch{IssueID: "1", State: "Done", Owed: "Done", ReadAt: since.Add(time.Second)}
	assert.False(t, runLabelsSettled(snap, "1", since), "an owed edit is not settled")
	snap.LabelWatch["1"] = orchestrator.LabelWatch{IssueID: "1", State: "Done"}
	assert.True(t, runLabelsSettled(snap, "1", since), "a recorded terminal state with nothing owed")
}
