//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package filelock

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"
	"time"
)

// Acquire takes an exclusive flock(2) on lockPath, polling until deadline.
// The lock file is never deleted (unlinking a lock file another process
// may have open would let a third process lock a fresh inode alongside
// it), and the kernel releases the lock if the holder dies.
//
// Hardening (BH4): the file is created 0600 and opened with O_NOFOLLOW (a
// planted symlink would make every caller create and lock a file of the
// attacker's choosing), and one left wider by an older build is tightened
// with fchmod when we own it (flock works on a read-only descriptor, so
// any local user who can open the file can hold LOCK_EX on it). The lock
// is LOCK_NB polled up to deadline, never a blocking LOCK_EX: a holder that
// never lets go costs one failed call, not a hang. A lock still held
// elsewhere at the deadline is an error wrapping ErrLocked; any other
// failure (open, flock) is not.
func Acquire(lockPath string, deadline time.Time) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("filelock: open %s: %w", lockPath, err)
	}
	if info, statErr := f.Stat(); statErr == nil && info.Mode().Perm() != 0o600 {
		if chErr := f.Chmod(0o600); chErr != nil {
			slog.Warn("filelock: lock file is accessible to other users and cannot be tightened",
				"path", lockPath, "mode", info.Mode().Perm().String(), "error", chErr)
		}
	}
	wait := time.Millisecond
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("filelock: %s: %w", lockPath, err)
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("%w (%s): %w", ErrLocked, lockPath, err)
		}
		time.Sleep(min(wait, time.Until(deadline)))
		wait = min(2*wait, pollMax)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
