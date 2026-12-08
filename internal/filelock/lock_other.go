//go:build !(darwin || linux || freebsd || openbsd || netbsd || dragonfly || windows)

package filelock

import "time"

// Acquire is a documented no-op on platforms without flock(2) or LockFileEx
// (lock_flock.go and lock_windows.go cover the release targets): callers
// still serialize within one process with their own mutex.
func Acquire(string, time.Time) (func(), error) {
	return func() {}, nil
}
