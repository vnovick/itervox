package workflow

import "time"

// SetDebounceInterval overrides the watcher's quiet period for tests and
// returns the previous value so the caller can restore it.
//
// The production default is deliberately seconds-long — it exists so a
// multi-part WORKFLOW.md edit coalesces into one daemon reload — which would
// make every watcher test wait that long for real. Tests shrink it instead of
// sleeping.
func SetDebounceInterval(d time.Duration) (prev time.Duration) {
	prev = debounceInterval
	debounceInterval = d
	return prev
}

// SetPollInterval overrides the watcher's stat interval for tests and returns
// the previous value. Callers must stop every Watch goroutine before
// restoring it.
func SetPollInterval(d time.Duration) (prev time.Duration) {
	prev = pollInterval
	pollInterval = d
	return prev
}

// SetEditLockTimeout overrides how long an edit waits for the WORKFLOW.md
// edit lock and returns the previous value. Stress tests that queue hundreds
// of writers on one lock raise it: the last writer legitimately waits for
// every earlier one, which on a loaded Windows runner exceeds the 10s
// production bound meant for a stuck holder.
func SetEditLockTimeout(d time.Duration) (prev time.Duration) {
	prev = editLockTimeout
	editLockTimeout = d
	return prev
}

// ApplyAndWriteFrontMatter (test only: production writes go to the settings
// files, or through RemoveFrontMatterKeys and WriteAndReload) reads the file at path, splits it into front
// matter and body, runs each mutator in sequence on the front-matter lines,
// reassembles the file, and writes it back atomically. If any mutator
// returns an error, the file is left untouched.
//
// Concurrent calls for the same path are serialized via lockForPath (editMu
// plus the inter-process sidecar flock) so that multi-tab editors and
// separate itervox processes cannot lose writes to read-modify-write races.
//
// The write is registered as a self-write (CORE-116): this process's
// WORKFLOW.md watcher will not reload for it, because every daemon caller
// applies the same value in memory under cfgMu. A caller whose value has
// no in-memory setter must use WriteAndReload instead.
func ApplyAndWriteFrontMatter(path string, mutators ...Mutator) error {
	return applyAndWrite(path, true, false, mutators)
}
