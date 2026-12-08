//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holdLock takes LOCK_EX on path through a separate open file description,
// as another process would, and returns its release.
func holdLock(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

// TestAcquireGivesUpAtTheDeadlineWithErrLocked (C10): a lock held elsewhere
// past the deadline is an error that errors.Is ErrLocked (apitokens
// branches on it), returned near the deadline, not before.
func TestAcquireGivesUpAtTheDeadlineWithErrLocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	release := holdLock(t, path)
	defer release()
	start := time.Now()
	unlock, err := Acquire(path, start.Add(150*time.Millisecond))
	require.Error(t, err)
	assert.Nil(t, unlock)
	assert.ErrorIs(t, err, ErrLocked)
	assert.Contains(t, err.Error(), path)
	assert.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond)
}

// TestAcquireReleaseLetsTheNextOneThrough (C10): the returned release
// unlocks; a waiter blocked on the lock gets it once it is released.
func TestAcquireReleaseLetsTheNextOneThrough(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := Acquire(path, time.Now().Add(time.Second))
	require.NoError(t, err)
	_, err = Acquire(path, time.Now().Add(50*time.Millisecond))
	require.ErrorIs(t, err, ErrLocked, "a second holder waits while the first holds it")

	got := make(chan error, 1)
	go func() {
		u, err := Acquire(path, time.Now().Add(5*time.Second))
		if err == nil {
			u()
		}
		got <- err
	}()
	time.Sleep(30 * time.Millisecond)
	unlock()
	select {
	case err := <-got:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never got the released lock")
	}
}

// TestAcquireRefusesASymlinkedLockPath (C10): O_NOFOLLOW refuses a lock
// path that is a symlink, and the error is not ErrLocked (no other
// process holds anything).
func TestAcquireRefusesASymlinkedLockPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	require.NoError(t, os.WriteFile(target, nil, 0o600))
	link := filepath.Join(dir, "x.lock")
	require.NoError(t, os.Symlink(target, link))
	unlock, err := Acquire(link, time.Now().Add(time.Second))
	require.Error(t, err)
	assert.Nil(t, unlock)
	assert.False(t, errors.Is(err, ErrLocked), "a refused open is not contention: %v", err)
	assert.ErrorIs(t, err, syscall.ELOOP)
}

// TestAcquireTightensAWideLockFile (S3, BH4): a lock file left 0644 by an
// older build is tightened to 0600.
func TestAcquireTightensAWideLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, os.Chmod(path, 0o644))
	unlock, err := Acquire(path, time.Now().Add(time.Second))
	require.NoError(t, err)
	defer unlock()
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
