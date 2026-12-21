package orchestrator

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
)

// prLanesDisk is the pr_lanes.json shape (#389).
type prLanesDisk struct {
	Version int               `json:"version"`
	Lanes   map[string]PRLane `json:"lanes,omitempty"`
}

// SetPRLanesFile sets the path that persists State.PRLanes (#389), so a
// restart keeps each lane's rounds, heads and pending events. Must be
// called before Run.
func (o *Orchestrator) SetPRLanesFile(path string) { o.prLanesFile = path }

// loadPRLanesFromDisk restores the PR lanes at startup. A missing file is
// normal; an unreadable one is quarantined and the daemon starts with no
// lane state. A lane the configuration no longer has is dropped with its
// events. A run the file names as in flight did not survive the restart:
// the first pump frees the lane (releasePRLaneGone), while a run waiting
// in the automation queue (restored with it) keeps the lane waiting.
func (o *Orchestrator) loadPRLanesFromDisk(state State) State {
	path := o.prLanesFile
	if path == "" {
		return state
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("orchestrator: failed to read PR lanes", "path", path, "error", err)
		}
		return state
	}
	var disk prLanesDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		o.quarantineLedgerFile(path, data, err)
		return state
	}
	if state.PRLanes == nil {
		state.PRLanes = make(map[string]PRLane, len(disk.Lanes))
	}
	for key, l := range disk.Lanes {
		if l.Lane == "" || l.PRURL == "" || l.Identifier == "" || key != prLaneKey(l.Lane, l.PRURL) {
			continue
		}
		if _, ok := o.cfg.PRLane(l.Lane); !ok {
			slog.Info("orchestrator: PR lane no longer configured; its state is dropped",
				"lane", l.Lane, "pr_url", l.PRURL, "pending", len(l.Pending))
			continue
		}
		state.PRLanes[key] = l
	}
	if len(state.PRLanes) > 0 {
		slog.Info("orchestrator: loaded PR lanes", "path", path, "count", len(state.PRLanes))
	}
	return state
}

// savePRLanesToDisk persists the PR lanes from a snapshot clone. The
// ledger writer's dirty check makes an unchanged ledger free.
func (o *Orchestrator) savePRLanesToDisk(snap State) {
	path := o.prLanesFile
	if path == "" {
		return
	}
	data, err := json.Marshal(prLanesDisk{Version: 1, Lanes: snap.PRLanes})
	if err != nil {
		slog.Warn("orchestrator: failed to marshal PR lanes", "error", err)
		return
	}
	o.persistLedger(ledgerPRLanes, path, data, 0o600)
}
