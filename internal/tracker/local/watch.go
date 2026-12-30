package local

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

// DefaultRescanInterval is how often Watch rescans the directory as a safety
// net for file events it missed (#133) while it holds no healthy watch: a
// filesystem without notifications, or a directory missing, removed or
// recreated after Watch started.
const DefaultRescanInterval = 10 * time.Second

// HealthyRescanInterval is Watch's default safety-net rescan while the
// directory is watched (#210): file events deliver edits, so the rescan only
// catches a dropped event, and a 10 s stat of every issue file was most of
// an idle daemon's wakeups.
const HealthyRescanInterval = 60 * time.Second

// watchDebounce lets an editor's burst of events for one save (write,
// chmod, rename) settle into one rescan.
const watchDebounce = 100 * time.Millisecond

// Watch calls changed whenever an issue file is added, edited or removed
// outside Itervox, until ctx ends: on a file event (debounced) or, as a safety
// net, on a rescan every rescan interval. Zero picks the defaults:
// HealthyRescanInterval while the directory is watched, DefaultRescanInterval
// while it is not; a non-zero rescan is used for both.
// The orchestrator wires changed to an immediate re-poll, so an edit is
// dispatched without waiting for the next poll. Itervox's own writes do not
// call it.
//
// While the directory is watched, reads are served from the entries the
// watch keeps current instead of rescanning on every call; writes still read
// the file first. When the directory is missing, removed or recreated, or
// file events are unavailable, reads rescan again and the watch is retried
// on each safety-net rescan.
func (t *Tracker) Watch(ctx context.Context, rescan time.Duration, changed func()) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		slog.Warn("local tracker: file events unavailable; rescanning", "error", err)
		t.watch(ctx, nil, nil, rescan, healthyRescan(rescan), changed, nil, nil)
		return
	}
	defer func() { _ = w.Close() }()
	// subs are the comment folders watched (file events are not recursive):
	// each issue's <identifier>.comments/ needs a watch of its own.
	subs := map[string]bool{}
	subWarned := false
	add := func() bool {
		// Only a directory: a file put at its path can be watched too, but
		// its events say nothing about the issues.
		if info, err := os.Stat(t.dir); err != nil || !info.IsDir() {
			return false
		}
		err := w.Add(t.dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("local tracker: cannot watch the issues directory; rescanning", "dir", t.dir, "error", err)
		}
		// A directory removed and made again took its comment folders'
		// watches with it: watch them again from scratch.
		for d := range subs {
			_ = w.Remove(d)
		}
		clear(subs)
		return err == nil
	}
	syncSubs := func(dirs []string) (added, ok bool) {
		want := make(map[string]bool, len(dirs))
		for _, d := range dirs {
			want[d] = true
		}
		for d := range subs {
			if !want[d] {
				_ = w.Remove(d)
				delete(subs, d)
			}
		}
		ok = true
		for _, d := range dirs {
			if subs[d] {
				continue
			}
			if err := w.Add(d); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue // removed since the scan; the next scan drops it
				}
				if !subWarned {
					slog.Warn("local tracker: cannot watch a comment folder; rescanning on every read", "dir", d, "error", err)
					subWarned = true
				}
				ok = false
				continue
			}
			subs[d], added = true, true
		}
		if ok {
			subWarned = false
		}
		return added, ok
	}
	forgetSub := func(d string) {
		if d == "" {
			for d := range subs {
				_ = w.Remove(d)
			}
			clear(subs)
			return
		}
		if subs[d] {
			_ = w.Remove(d) // usually gone with its folder already
			delete(subs, d)
		}
	}
	var sw *subWatches
	if watchCommentFolders {
		sw = &subWatches{sync: syncSubs, forget: forgetSub}
	}
	t.watch(ctx, w.Events, w.Errors, rescan, healthyRescan(rescan), changed, add, sw)
}

// watchCommentFolders is whether Watch adds a watch of its own for each
// comment folder (file events are not recursive). Only where that is cheap
// and safe: Linux's inotify watches a folder with one watch, added by a
// direct system call. kqueue (macOS, the BSDs) keeps a file descriptor open
// for every file in a watched folder, so the count would grow with every
// comment for the daemon's whole life; and on Windows adding a watch waits
// for fsnotify's reader goroutine, which can be blocked handing this
// goroutine an event (a deadlock). Elsewhere the safety-net rescan finds the
// comment files added from outside (git, a hand edit); Itervox records its
// own as it writes them. A variable so a test on Linux can run the other
// platforms' path.
var watchCommentFolders = runtime.GOOS == "linux" || runtime.GOOS == "android"

// subWatches is Watch's handle on the comment folders' watches. Both
// functions run on the watch goroutine only.
type subWatches struct {
	// sync watches the folders a scan listed and drops the rest; added is
	// whether it watched a folder it was not watching, ok whether every
	// folder is watched.
	sync func(dirs []string) (added, ok bool)
	// forget drops a folder's watch because the folder was removed or
	// renamed: a checkout removes it and makes it again, and the new folder
	// (which may even get the old inode number) needs a watch of its own.
	// An empty dir forgets every folder, after an event may have been lost.
	forget func(dir string)
}

// watchCommentDirsLocked hands the comment folders the scan just listed to
// subs. When a folder is watched for the first time it rescans, under mu
// again, so a comment written there before its watch held is not missed.
// It returns whether the watch is still healthy: a folder that cannot be
// watched makes reads rescan, as a directory without file events does.
// Caller holds mu; it is released while the watches are added.
func (t *Tracker) watchCommentDirsLocked(on bool, subs *subWatches) bool {
	if !on || subs == nil || subs.sync == nil {
		return on
	}
	dirs := t.commentDirsLocked()
	t.mu.Unlock()
	added, ok := subs.sync(dirs)
	t.mu.Lock()
	if added {
		_ = t.refreshLocked()
	}
	return ok
}

// healthyRescan is the safety-net interval while watched for Watch's rescan
// argument.
func healthyRescan(rescan time.Duration) time.Duration {
	if rescan <= 0 {
		return HealthyRescanInterval
	}
	return rescan
}

// watchAddedHook runs right after the directory watch is added and before
// the rescan that lets the watch serve reads. Tests use it to read in that
// gap; it does nothing in production.
var watchAddedHook = func() {}

// watch is Watch's loop over an event source. add (re)starts the directory
// watch and reports whether it holds; nil means there are no file events.
// subs watches the comment folders a scan listed and reports whether it
// added one and whether every one is watched; nil without file events.
// The safety-net rescan runs every healthy while the watch holds and every
// rescan while it does not.
func (t *Tracker) watch(ctx context.Context, events <-chan fsnotify.Event, errs <-chan error, rescan, healthy time.Duration,
	changed func(), add func() bool, subs *subWatches) {
	if rescan <= 0 {
		rescan = DefaultRescanInterval
	}
	if healthy <= 0 {
		healthy = rescan
	}
	ticker := time.NewTicker(rescan)
	defer ticker.Stop()
	interval := rescan
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()

	watching := false
	setWatching := func(on bool) {
		watching = on
		t.mu.Lock()
		t.watched = on
		t.mu.Unlock()
	}
	defer setWatching(false)
	// retime moves the safety net to the rate for the current watch health.
	retime := func() {
		want := rescan
		if watching {
			want = healthy
		}
		if want != interval {
			interval = want
			ticker.Reset(want)
		}
	}

	var seen uint64
	check := func() {
		on := watching
		if !watching && add != nil {
			// Before the rescan, so an edit made after the directory
			// (re)appeared is either rescanned now or seen as an event.
			on = add()
			watchAddedHook()
		}
		t.mu.Lock()
		_ = t.refreshLocked() // a failed scan is kept in scanErr: reads rescan and report it
		on = t.watchCommentDirsLocked(on, subs)
		// Marked watched only together with the rescan (#133): a read
		// between the two would otherwise be served stale entries.
		watching, t.watched = on, on
		n := t.changes
		t.mu.Unlock()
		// Compared with the count, not the result of this rescan: a tracker
		// call may have rescanned first and found the change already.
		if n != seen {
			seen = n
			changed()
		}
	}
	on := false
	if add != nil {
		on = add()
		watchAddedHook()
	}
	// Load the entries the watch now serves; what is already on disk is not
	// a change. The watch only serves reads once they are loaded: a read
	// between add and this rescan must rescan itself, not see no entries.
	t.mu.Lock()
	_ = t.refreshLocked()
	// The baseline is this scan: watchCommentDirsLocked releases mu while it
	// adds the folder watches and scans again, and a change made meanwhile
	// is a change (counted by that scan, reported by the first check).
	seen = t.changes
	on = t.watchCommentDirsLocked(on, subs)
	watching, t.watched = on, on
	t.mu.Unlock()
	retime()
	dir := filepath.Clean(t.dir)
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				events, add = nil, nil // closed: rescans only
				setWatching(false)
				retime()
				continue
			}
			if filepath.Clean(ev.Name) == dir && ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				// The directory itself went away, and its watch with it.
				setWatching(false)
				retime()
				debounce.Reset(watchDebounce)
				continue
			}
			// An issue file, a comment file (in a watched comment folder), or
			// a comment folder made or removed.
			name := filepath.Base(ev.Name)
			if strings.HasSuffix(name, commentsDirSuffix) && ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && subs != nil && subs.forget != nil {
				subs.forget(filepath.Clean(ev.Name))
			}
			if !strings.HasPrefix(name, ".") && (strings.HasSuffix(name, ".md") || strings.HasSuffix(name, commentsDirSuffix)) {
				debounce.Reset(watchDebounce)
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			// An event may be lost (queue overflow): rescan now, and watch
			// every comment folder again (one may have been made again).
			slog.Warn("local tracker: file watch error; rescanning", "error", err)
			if subs != nil && subs.forget != nil {
				subs.forget("")
			}
			debounce.Reset(watchDebounce)
		case <-debounce.C:
			check()
			retime()
		case <-ticker.C:
			check()
			retime()
		}
	}
}
