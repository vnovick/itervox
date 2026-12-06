package orchestrator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// withPack makes the fixture's implementer profile come from a resolved
// pack (as the pack resolver leaves it), with a rules file of its own.
func withPack(t *testing.T, f *provenanceFixture, override bool) config.ResolvedPack {
	t.Helper()
	rulesFile := filepath.Join(t.TempDir(), "rules.json")
	require.NoError(t, os.WriteFile(rulesFile, []byte(`{"rules": [{"id": "no-downgrade", "severity": "must", "text": "PACK-RULE never downgrade"}]}`), 0o644))
	rp := config.ResolvedPack{
		Name: "acme/secfix", Short: "secfix", Version: "1.2.0", LockHash: "sha256:feed",
		Profiles: []string{"implementer"}, RulesFile: rulesFile, OverridePermissions: override,
	}
	f.cfg.Packs = []config.ResolvedPack{rp}
	p := f.cfg.Agent.Profiles["implementer"]
	p.Pack = rp.Ref()
	f.cfg.Agent.Profiles["implementer"] = p
	return rp
}

// TestRunRecordsPackProvenance (packs §8): a run of a pack profile records
// pack name@version and the lock hash on its RunEntry, its RunRecord and its
// CompletedRun; the pack is a prompt-digest component; the pack's rules
// reach the run.
func TestRunRecordsPackProvenance(t *testing.T) {
	f := newProvenanceFixture(t)
	noPack, noPackParts := f.digestFor(t, "")
	assert.Empty(t, noPackParts.Pack, "no pack, no pack part")

	withPack(t, f, true)
	entry := f.start(t)
	assert.Equal(t, "acme/secfix@1.2.0", entry.Pack)
	assert.Equal(t, "sha256:feed", entry.PackLockHash)
	assert.True(t, entry.PackOverridePermissions)
	assert.Len(t, entry.PromptParts.Pack, promptPartDigestLen)
	assert.NotEqual(t, noPack, entry.PromptDigest, "the pack is a digest component")
	assert.Contains(t, entry.RuleIDs, "secfix.no-downgrade", "the pack's rules layer reaches the run")
	rec := f.state.LatestRun[f.issue.ID]
	assert.Equal(t, "acme/secfix@1.2.0", rec.Pack)
	assert.Equal(t, "sha256:feed", rec.PackLockHash)

	got := f.exit(t, entry)
	assert.Equal(t, "acme/secfix@1.2.0", got.Pack)
	assert.Equal(t, "sha256:feed", got.PackLockHash)
	assert.True(t, got.PackOverridePermissions)
	assert.Equal(t, entry.PromptParts.Pack, got.PromptParts.Pack)

	// A new lock hash (other pack bytes) is another prompt version.
	f.cfg.Packs[0].LockHash = "sha256:beef"
	d, _ := f.digestFor(t, "")
	assert.NotEqual(t, entry.PromptDigest, d)
}

// TestStalledPackRunKeepsProvenance: the stall exit built by
// ReconcileStalls carries the pack provenance into history.
func TestStalledPackRunKeepsProvenance(t *testing.T) {
	f := newProvenanceFixture(t)
	withPack(t, f, false)
	f.cfg.Agent.StallTimeoutMs = 1
	entry := f.start(t)
	entry.StartedAt = time.Now().Add(-time.Minute)
	events := make(chan OrchestratorEvent, 4)
	f.state = ReconcileStalls(f.state, f.cfg, time.Now(), events, nil)
	f.state = f.o.handleEvent(t.Context(), f.state, <-events)
	hist := f.o.RunHistory()
	require.NotEmpty(t, hist)
	got := hist[len(hist)-1]
	assert.Equal(t, "stalled", got.Status)
	assert.Equal(t, "acme/secfix@1.2.0", got.Pack)
	assert.Equal(t, "sha256:feed", got.PackLockHash)
}

// TestCompletedRunWithoutPackWritesNoPackKeys: history of a project
// profile's run carries none of the pack keys.
func TestCompletedRunWithoutPackWritesNoPackKeys(t *testing.T) {
	blob, err := json.Marshal(CompletedRun{Identifier: "ENG-1", PromptParts: PromptParts{Soul: "x"}})
	require.NoError(t, err)
	for _, key := range []string{"pack", "packLockHash", "packOverridePermissions"} {
		assert.NotContains(t, string(blob), `"`+key+`"`)
	}
}
