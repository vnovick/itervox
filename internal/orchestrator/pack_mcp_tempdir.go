package orchestrator

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/filelock"
)

// A Claude run of a pack profile with MCP servers gets a private temp dir
// (packMCPTempPrefix + random) holding its --mcp-config file and a lock
// file the run holds until its cleanup. A daemon killed mid-run (SIGKILL,
// OOM, a crash) never runs that cleanup; the kernel releases the lock, so
// the next process's janitor can tell a leftover from a live run's dir (of
// this daemon or another) and removes it.

const (
	packMCPTempPrefix = "itervox-mcp-"
	packMCPLockName   = ".itervox-run.lock"
	packMCPConfigName = "mcp.json"
)

// packMCPStaleAfter is how old a leftover dir must be before the janitor
// removes it, on top of its lock being free.
var packMCPStaleAfter = time.Hour

var packMCPJanitorOnce sync.Once

// makePackMCPTempDir creates a run's MCP temp dir under base and takes its
// lock. The returned release unlocks and removes the dir, and returns
// what it could not remove.
func makePackMCPTempDir(base string) (dir string, release func() error, err error) {
	dir, err = os.MkdirTemp(base, packMCPTempPrefix)
	if err != nil {
		return "", nil, err
	}
	unlock, err := filelock.Acquire(filepath.Join(dir, packMCPLockName), time.Now())
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return dir, func() error {
		unlock()
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("packs: remove the run's MCP config dir %s: %w", dir, err)
		}
		return nil
	}, nil
}

// sweepStalePackMCPDirs removes, under base, the MCP temp dirs runs left
// behind: only a real directory named packMCPTempPrefix*, holding nothing
// but the config and the lock file, older than packMCPStaleAfter, whose
// lock no process holds. It returns the dirs it removed.
func sweepStalePackMCPDirs(base string, now time.Time) []string {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), packMCPTempPrefix) || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || now.Sub(info.ModTime()) < packMCPStaleAfter {
			continue
		}
		if !onlyPackMCPFiles(dir) {
			continue
		}
		unlock, err := filelock.Acquire(filepath.Join(dir, packMCPLockName), now)
		if err != nil {
			continue // a live run's (filelock.ErrLocked), or not ours to judge
		}
		unlock()
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("packs: could not remove a stale MCP config dir", "dir", dir, "error", err)
			continue
		}
		removed = append(removed, dir)
	}
	return removed
}

// onlyPackMCPFiles reports whether dir holds regular files named like a
// run's MCP dir contents and nothing else.
func onlyPackMCPFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if (e.Name() != packMCPConfigName && e.Name() != packMCPLockName) || !e.Type().IsRegular() {
			return false
		}
	}
	return true
}

// sweepStalePackMCPDirsOnce runs the janitor over the system temp dir once
// per process (leftovers come from a process that died, so a restarted
// daemon cleans them at its first pack MCP delivery).
func sweepStalePackMCPDirsOnce() {
	packMCPJanitorOnce.Do(func() {
		for _, d := range sweepStalePackMCPDirs(os.TempDir(), time.Now()) {
			slog.Info("packs: removed an MCP config dir a run that never finished left behind", "dir", d)
		}
	})
}
