// Package filelock is the one cross-process file lock: an exclusive
// flock(2) (Unix) or LockFileEx (Windows, through winflock) on a sidecar
// lock file, polled until a deadline. It serializes a read-modify-write of
// a shared file by two processes (the API token store, the packs lock).
// Stdlib only, plus winflock on Windows; it imports no other internal
// package.
package filelock

import "errors"

// ErrLocked marks a lock another process still held at the deadline.
var ErrLocked = errors.New("filelock: locked by another process")
