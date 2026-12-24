package orchestrator

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/vnovick/itervox/internal/logging"
)

// #390 — the merge base the verify gate reruns a failed check on is read
// once, when the issue's worktree is first dispatched (before any agent ran
// in it), and kept here, outside the worktree: a later run of the same
// issue (a retry, an answered question) reuses it instead of reading refs
// an earlier run's agent could have moved. A reused worktree with no record
// gets no base rerun. Not State: worker goroutines read and write it under
// verifyBasesMu; persisted through the ledger writer.

// verifyBasesFileVersion is the verify_bases.json envelope version.
const verifyBasesFileVersion = 1

// maxVerifyBases bounds the records kept; the oldest go first.
const maxVerifyBases = 500

// verifyBaseRecord is one issue's recorded merge base: the base commit, its
// tree, the worktree it was read in and when.
type verifyBaseRecord struct {
	Base       string    `json:"base"`
	Tree       string    `json:"tree"`
	Path       string    `json:"path"`
	RecordedAt time.Time `json:"recorded_at"`
}

type verifyBasesEnvelope struct {
	Version int                         `json:"version"`
	Bases   map[string]verifyBaseRecord `json:"bases"`
}

// SetVerifyBasesFile sets the path the recorded verify bases persist to and
// loads what it holds. A missing file is not an error; a corrupt one is
// logged and ignored. Call before Run.
func (o *Orchestrator) SetVerifyBasesFile(path string) {
	o.verifyBasesMu.Lock()
	defer o.verifyBasesMu.Unlock()
	o.verifyBasesFile = path
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("orchestrator: failed to load verify bases", "path", path, "error", err)
		}
		return
	}
	var env verifyBasesEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Version != verifyBasesFileVersion {
		slog.Warn("orchestrator: verify bases file unreadable, ignoring", "path", path, "error", err, "version", env.Version)
		return
	}
	if o.verifyBases == nil {
		o.verifyBases = make(map[string]verifyBaseRecord, len(env.Bases))
	}
	for id, rec := range env.Bases {
		if _, set := o.verifyBases[id]; !set && id != "" && rec.Base != "" && rec.Tree != "" {
			o.verifyBases[id] = rec
		}
	}
}

// recordVerifyBase keeps rec as identifier's base, replacing any earlier
// one (a new worktree), and persists it.
func (o *Orchestrator) recordVerifyBase(identifier string, rec verifyBaseRecord) {
	o.verifyBasesMu.Lock()
	defer o.verifyBasesMu.Unlock()
	if o.verifyBases == nil {
		o.verifyBases = make(map[string]verifyBaseRecord)
	}
	o.verifyBases[identifier] = rec
	for len(o.verifyBases) > maxVerifyBases {
		oldest := ""
		for id, r := range o.verifyBases {
			if oldest == "" || r.RecordedAt.Before(o.verifyBases[oldest].RecordedAt) {
				oldest = id
			}
		}
		delete(o.verifyBases, oldest)
	}
	o.saveVerifyBasesLocked()
}

// forgetVerifyBase drops identifier's base (its new worktree has none).
func (o *Orchestrator) forgetVerifyBase(identifier string) {
	o.verifyBasesMu.Lock()
	defer o.verifyBasesMu.Unlock()
	if _, ok := o.verifyBases[identifier]; !ok {
		return
	}
	delete(o.verifyBases, identifier)
	o.saveVerifyBasesLocked()
}

// verifyBaseFor is identifier's recorded base when it was read in the
// worktree at path.
func (o *Orchestrator) verifyBaseFor(identifier, path string) (verifyBaseRecord, bool) {
	o.verifyBasesMu.Lock()
	defer o.verifyBasesMu.Unlock()
	rec, ok := o.verifyBases[identifier]
	if !ok || rec.Path != path {
		return verifyBaseRecord{}, false
	}
	return rec, true
}

// saveVerifyBasesLocked hands the records to the ledger writer. The caller
// holds verifyBasesMu.
func (o *Orchestrator) saveVerifyBasesLocked() {
	path := o.verifyBasesFile
	if path == "" {
		return
	}
	data, err := json.Marshal(verifyBasesEnvelope{Version: verifyBasesFileVersion, Bases: o.verifyBases})
	if err != nil {
		slog.Warn("orchestrator: failed to marshal verify bases", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		slog.Warn("orchestrator: failed to create verify bases dir", "path", path, "error", err)
		return
	}
	o.persistLedger(ledgerVerifyBases, path, data, 0o644)
}

// verifyBaseForRun is the base a run's failed verify check may be rerun
// on. A worktree created for this run records it now, before any agent ran
// in it; a reused one (a retry, a resume, a restart) takes the record made
// at its first dispatch, and without one there is no base rerun (logged).
// Worker goroutine.
func (o *Orchestrator) verifyBaseForRun(ctx context.Context, identifier, wsPath string, createdNow, verify bool, baseRefs []string, runLogID string) verifyBaseRecord {
	if !verify || wsPath == "" {
		return verifyBaseRecord{}
	}
	logf := func(msg string) {
		if o.logBuf != nil {
			o.logBuf.Add(identifier, makeBufLineWithSession("INFO", msg, runLogID))
		}
	}
	if createdNow {
		rec, err := runStartBase(ctx, wsPath, baseRefs)
		if err != nil {
			o.forgetVerifyBase(identifier)
			logf("worker: verify: no merge base recorded for a later base rerun: " + logging.RedactString(err.Error()))
			return verifyBaseRecord{}
		}
		o.recordVerifyBase(identifier, rec)
		return rec
	}
	if rec, ok := o.verifyBaseFor(identifier, wsPath); ok {
		return rec
	}
	logf("worker: verify: this worktree has no merge base recorded at its first dispatch; a failed check is not rerun on the base")
	return verifyBaseRecord{}
}
