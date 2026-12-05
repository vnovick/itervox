package main

import (
	"context"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/extsessions"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tmuxctl"
)

// Discovery of the Sessions panel (#178), run off the event loop by the
// orchestrator every 15 s: hand-started sessions (extsessions, when
// sessions.external is on), tmux availability, and the tmux pane each
// session runs in.

// tmuxStatusTTL is how long a tmux availability answer is reused by reads
// that do not re-detect (GET /api/v1/sessions between discovery passes).
const tmuxStatusTTL = 15 * time.Second

// tmuxStatus is one detection of tmux.
type tmuxStatus struct {
	Available bool
	Version   string
}

// tmuxDetector caches whether tmux is installed. Once tmux is found its
// `tmux -V` answer is kept for the daemon's lifetime (#210): it was a
// fork/exec on every 15 s discovery pass and every write, for a version
// that does not change under a running daemon. Until tmux is found, every
// pass and write re-detects — a PATH lookup that starts no process while
// tmux is missing — so installing tmux lifts the warning without a restart.
type tmuxDetector struct {
	client tmuxctl.Client
	// probeMu serializes detections, so concurrent callers share one probe.
	probeMu sync.Mutex
	mu      sync.Mutex
	st      tmuxStatus
	at      time.Time
}

// refresh returns the lifetime answer once tmux was found, else detects
// tmux now.
func (d *tmuxDetector) refresh() tmuxStatus {
	if st, ok := d.found(); ok {
		return st
	}
	d.probeMu.Lock()
	defer d.probeMu.Unlock()
	if st, ok := d.found(); ok { // another caller's probe found it meanwhile
		return st
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxctl.DefaultTimeout)
	defer cancel()
	v, err := d.client.Version(ctx)
	st := tmuxStatus{Available: err == nil, Version: v}
	d.mu.Lock()
	d.st, d.at = st, time.Now()
	d.mu.Unlock()
	return st
}

// found returns the cached detection when it found tmux and the binary is
// still on PATH. The PATH lookup is a stat, not a process, so the lifetime
// cache keeps its saving while still noticing tmux being uninstalled or
// dropped from PATH (that answer is then re-detected like any miss).
func (d *tmuxDetector) found() (tmuxStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st.Available {
		if _, err := exec.LookPath("tmux"); err != nil {
			d.st, d.at = tmuxStatus{}, time.Time{}
		}
	}
	return d.st, d.st.Available
}

// current returns the last detection, re-detecting a "not installed"
// answer once it is stale.
func (d *tmuxDetector) current() tmuxStatus {
	if st, ok := d.found(); ok {
		return st
	}
	d.mu.Lock()
	st, at := d.st, d.at
	d.mu.Unlock()
	if at.IsZero() || time.Since(at) > tmuxStatusTTL {
		return d.refresh()
	}
	return st
}

// tmuxInstallHint says how to install tmux on the daemon's platform.
func tmuxInstallHint() string {
	if runtime.GOOS == "darwin" {
		return "brew install tmux"
	}
	return "sudo apt install tmux (or your distribution's package manager)"
}

// sessionSource is the orchestrator's ExternalSessionSource.
type sessionSource struct {
	// scanner discovers hand-started sessions; nil when sessions.external
	// is off (tmux is still detected and listed for itervox's own).
	scanner *extsessions.Scanner
	detect  *tmuxDetector
	// project is the daemon's project directory: the tmux sessions tagged
	// with it are offered for re-adoption (sessions_adopt.go).
	project string
}

// ownSessions lists the tmux sessions itervox started for this project
// (read only: `tmux list-sessions`), only when a listed pane belongs to a
// session named like one, so a pass costs no extra tmux process otherwise
// (#210). A listing error offers none.
func (s sessionSource) ownSessions(panes []tmuxctl.Pane) []orchestrator.TmuxSession {
	if s.project == "" || !slices.ContainsFunc(panes, func(p tmuxctl.Pane) bool {
		return itervoxSessionNameRe.MatchString(p.Session)
	}) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxctl.DefaultTimeout)
	defer cancel()
	list, err := s.detect.client.ListSessions(ctx)
	if err != nil {
		return nil
	}
	return adoptableSessions(list, s.project)
}

// Discover runs one pass. Reads only: transcript files, the process list,
// `tmux -V` (until tmux is found), `tmux list-panes` and `tmux
// list-sessions` (itervox's tags, for re-adoption) — skipped when no
// tmux server socket exists, since there are no panes to list (#210).
func (s sessionSource) Discover(now time.Time) (orchestrator.ExternalScan, error) {
	scan := orchestrator.ExternalScan{ScannedAt: time.Now()}
	var panes []tmuxctl.Pane
	switch {
	case !s.detect.refresh().Available:
	case !s.detect.client.ServerMayRun():
		// No server: the listing is known to be empty, as list-panes
		// reports it (TmuxListed lets a vanished session end).
		scan.TmuxListed = true
	default:
		ctx, cancel := context.WithTimeout(context.Background(), tmuxctl.DefaultTimeout)
		list, err := s.detect.client.ListPanes(ctx)
		cancel()
		if err == nil {
			panes, scan.TmuxListed = list, true
			for _, p := range panes {
				scan.TmuxPanes = append(scan.TmuxPanes, paneRef(p))
			}
			scan.TmuxOwned = s.ownSessions(panes)
		}
	}
	if s.scanner == nil {
		return scan, nil
	}
	sessions, procs, err := s.scanner.Scan(now)
	matchSessionPanes(sessions, procs, panes)
	scan.Sessions = sessions
	return scan, err
}

func paneRef(p tmuxctl.Pane) extsessions.TmuxPane {
	return extsessions.TmuxPane{ID: p.ID, Label: p.Label(), Session: p.Session}
}

// matchSessionPanes attaches to each session the tmux pane its CLI process
// runs in: the process is the pane's own or a descendant of it, and the
// pane's directory is the session's. Liveness ties a session to its
// process either certainly (the process has the transcript open, holds
// omp's ownership lease or was started for the session) or only as a
// guess (a process of that CLI runs in the session's directory — Claude
// Code does not keep its transcript open). So:
//
//   - a guessed session is never matched through a process that certainly
//     belongs to another session;
//   - when several sessions reach one pane, a certain one beats a guessed
//     one, and among equals the most recently written wins (the one that
//     CLI is most likely writing now).
func matchSessionPanes(sessions []extsessions.Session, procs []extsessions.Process, panes []tmuxctl.Pane) {
	if len(panes) == 0 || len(procs) == 0 {
		return
	}
	claimed := map[int]bool{} // PIDs certainly some session's
	for _, s := range sessions {
		if s.PID > 0 && s.PIDCertain {
			claimed[s.PID] = true
		}
	}
	beats := func(a, b extsessions.Session) bool {
		if a.PIDCertain != b.PIDCertain {
			return a.PIDCertain
		}
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	owner := map[string]int{} // pane id -> session index
	for i := range sessions {
		s := &sessions[i]
		if s.PID <= 0 || !tmuxControllableBackend(s.Backend) || (!s.PIDCertain && claimed[s.PID]) {
			continue
		}
		pane, ok := tmuxctl.MatchPane(panes, s.PID, extsessions.Ancestors(procs, s.PID), s.Cwd)
		if !ok {
			continue
		}
		if j, taken := owner[pane.ID]; taken && !beats(*s, sessions[j]) {
			continue
		} else if taken {
			sessions[j].TmuxPane = extsessions.TmuxPane{}
		}
		owner[pane.ID] = i
		s.TmuxPane = paneRef(pane)
	}
}

// tmuxControllableBackend reports whether a hand-started session of
// backend may be controlled through its tmux pane: a CLI whose keys
// itervox knows (cliPaneKeys: Claude Code, Codex, omp). Any other CLI's
// session stays read-only even in a pane.
func tmuxControllableBackend(backend string) bool {
	_, ok := cliPaneKeys[backend]
	return ok
}

// sessionPane returns the first pane (lowest window, then pane index) of
// tmux session name.
func sessionPane(panes []tmuxctl.Pane, name string) (tmuxctl.Pane, bool) {
	var mine []tmuxctl.Pane
	for _, p := range panes {
		if p.Session == name {
			mine = append(mine, p)
		}
	}
	if len(mine) == 0 {
		return tmuxctl.Pane{}, false
	}
	sort.Slice(mine, func(i, j int) bool {
		if mine[i].Window != mine[j].Window {
			return mine[i].Window < mine[j].Window
		}
		return mine[i].Index < mine[j].Index
	})
	return mine[0], true
}
