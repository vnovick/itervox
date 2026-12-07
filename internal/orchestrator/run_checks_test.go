package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// TestRunChecksReachCompletedRun: the gate outcomes a worker records on its
// run handle reach the run's CompletedRun at exit (names and pass/fail
// only), the later evidence gate replacing the earlier one; a run without
// a handle, or whose gates never ran, records none.
func TestRunChecksReachCompletedRun(t *testing.T) {
	o := &Orchestrator{}
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1"}
	h := &runHandle{id: "run-1"}
	ctx := context.WithValue(context.Background(), runHandleKey{}, h)
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	recordSignedGate(ctx, []config.VerifyCheck{{Name: "lint"}, {Name: "test"}, {Name: "build"}}, verifyVerdict{
		Failed: []string{"`test`: exit 2"},
		Records: []attest.Record{
			{Kind: attest.KindCheck, Name: "lint"},
			{Kind: attest.KindCheck, Name: "test", ExitCode: 2},
			{Kind: attest.KindSeal},
		},
	}, "20261120T100000Z_coder", at)
	recordEvidenceGate(ctx, []string{"tests"}, evidenceVerdict{Missing: []string{"x"}, FailedNames: []string{"tests"}}, at)
	recordEvidenceGate(ctx, []string{"tests", "ci"}, evidenceVerdict{}, at.Add(time.Minute))

	o.recordHistory(&RunEntry{Issue: issue, RunID: "run-1", run: h, StartedAt: at}, issue, at.Add(2*time.Minute), "input_required")
	o.recordHistory(&RunEntry{Issue: issue, RunID: "run-2", StartedAt: at}, issue, at.Add(3*time.Minute), "failed")
	o.recordHistory(&RunEntry{Issue: issue, RunID: "run-3", run: &runHandle{id: "run-3"}, StartedAt: at}, issue, at.Add(4*time.Minute), "failed")

	hist := o.RunHistory()
	require.Len(t, hist, 3)
	c := hist[0].Checks
	require.NotNil(t, c)
	assert.Equal(t, &GateResult{Required: []string{"lint", "test", "build"}, Failed: []string{"test"}, Passed: false,
		CheckedAt: at, AttestRunID: "20261120T100000Z_coder"}, c.Signed)
	assert.Equal(t, &GateResult{Required: []string{"tests", "ci"}, Passed: true, CheckedAt: at.Add(time.Minute)}, c.Evidence)
	assert.Nil(t, hist[1].Checks, "no handle: nothing recorded")
	assert.Nil(t, hist[2].Checks, "no gate ran")
}

// TestStalledRunKeepsRunChecks: stall detection deletes the Running entry
// before the exit arrives, so the stall exit it sends must still carry what
// the run's gates recorded; the stalled run's CompletedRun keeps them.
func TestStalledRunKeepsRunChecks(t *testing.T) {
	f := newProvenanceFixture(t)
	f.cfg.Agent.StallTimeoutMs = 1
	entry := f.start(t)
	require.NotNil(t, entry.run)
	ctx := context.WithValue(t.Context(), runHandleKey{}, entry.run)
	at := time.Now().Add(-30 * time.Second)
	recordSignedGate(ctx, []config.VerifyCheck{{Name: "lint"}}, verifyVerdict{
		Records: []attest.Record{{Kind: attest.KindCheck, Name: "lint"}, {Kind: attest.KindSeal}},
	}, "20261120T100000Z_coder", at)
	recordEvidenceGate(ctx, []string{"tests"}, evidenceVerdict{}, at)
	entry.StartedAt = time.Now().Add(-time.Minute)

	events := make(chan OrchestratorEvent, 4)
	f.state = ReconcileStalls(f.state, f.cfg, nil, time.Now(), events, nil)
	ev := <-events
	require.Equal(t, TerminalStalled, ev.RunEntry.TerminalReason)
	f.state = f.o.handleEvent(t.Context(), f.state, ev)

	hist := f.o.RunHistory()
	require.NotEmpty(t, hist)
	got := hist[len(hist)-1]
	assert.Equal(t, "stalled", got.Status)
	require.NotNil(t, got.Checks, "the stalled run's gate outcomes reach its CompletedRun")
	require.NotNil(t, got.Checks.Signed)
	assert.True(t, got.Checks.Signed.Passed)
	assert.Equal(t, []string{"lint"}, got.Checks.Signed.Required)
	require.NotNil(t, got.Checks.Evidence)
	assert.True(t, got.Checks.Evidence.Passed)
}

// TestCheckEvidenceNamesFailedChecks: the verdict names each unmet check,
// "ci" included, alongside its reason.
func TestCheckEvidenceNamesFailedChecks(t *testing.T) {
	dir := t.TempDir()
	v := checkEvidence(context.Background(), dir, evidenceRelPathFor("implementer"), []string{"tests", "lint", "ci"}, "", noChecks)
	assert.False(t, v.ok())
	assert.Equal(t, []string{"tests", "lint", "ci"}, v.FailedNames)
	assert.Len(t, v.Missing, 3)
}

// TestSnapshotCopyCarriesRunChecks: a snapshot copy of a live run has no
// handle, so it carries the gate outcomes recorded so far as Checks (the
// evidence report reads a live run from the snapshot); a run whose gates
// have not run carries none.
func TestSnapshotCopyCarriesRunChecks(t *testing.T) {
	h := &runHandle{id: "run-1"}
	ctx := context.WithValue(t.Context(), runHandleKey{}, h)
	recordEvidenceGate(ctx, []string{"tests"}, evidenceVerdict{}, time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC))
	s := State{Running: map[string]*RunEntry{
		"id1": {Issue: domain.Issue{ID: "id1", Identifier: "ENG-1"}, RunID: "run-1", run: h},
		"id2": {Issue: domain.Issue{ID: "id2", Identifier: "ENG-2"}, RunID: "run-2", run: &runHandle{id: "run-2"}},
	}}

	snap := s.Clone()
	got := snap.Running["id1"]
	assert.Nil(t, got.run, "a copy never holds the worker's handle")
	require.NotNil(t, got.Checks)
	require.NotNil(t, got.Checks.Evidence)
	assert.True(t, got.Checks.Evidence.Passed)
	assert.Nil(t, snap.Running["id2"].Checks, "no gate ran")
	assert.Equal(t, got.Checks, snap.Clone().Running["id1"].Checks, "a copy of a copy keeps them")
}
