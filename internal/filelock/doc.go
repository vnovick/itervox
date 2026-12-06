// Package filelock is the one cross-process file lock: an exclusive
// flock(2) (Unix) or LockFileEx (Windows, through winflock) on a sidecar
// lock file, polled until a deadline. It serializes a read-modify-write of
// a shared file by two processes (WORKFLOW.md and its settings edits, the
// API token store, the packs lock). Stdlib only, plus winflock on Windows;
// it imports no other internal package.
package filelock

import (
	"errors"
	"time"
)

// ErrLocked marks a lock another process still held at the deadline.
var ErrLocked = errors.New("filelock: locked by another process")

// pollMax caps the back-off between non-blocking attempts while another
// process holds the lock.
const pollMax = 50 * time.Millisecond
