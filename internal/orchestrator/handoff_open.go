package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// Reading handoffs from a worktree the agent controls. The listing
// (Handoffs) and every read (its titles, OpenHandoff for research) go
// through an os.Root of the worktree, so nothing outside the worktree is
// reachable: a .itervox or .itervox/handoff that is a symlink is no handoff
// directory, and a handoff that is a symlink is no handoff. Every open is
// non-blocking and checked on the opened file, so a FIFO swapped in for a
// handoff (or for the directory) after it was listed cannot hang the
// reader; reads stay read-only.

// errNotAHandoff: the path is absent, a symlink, or not the kind of file a
// handoff (or its directory) is.
var errNotAHandoff = fmt.Errorf("orchestrator: not a handoff: %w", fs.ErrNotExist)

// openHandoffDir opens worktree's handoff directory: the worktree's root,
// for reading the files in it, and the directory itself, for listing it.
// A missing, symlinked or non-directory .itervox or .itervox/handoff is
// errNotAHandoff; the caller closes both on success.
func openHandoffDir(worktree string) (*os.Root, *os.File, error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, nil, err
	}
	parent := path.Dir(HandoffDirRelPath)
	if fi, err := root.Lstat(parent); err != nil || !fi.IsDir() {
		_ = root.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, nil, err
		}
		return nil, nil, errNotAHandoff
	}
	dir, err := openInRoot(root, HandoffDirRelPath, true)
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	return root, dir, nil
}

// openInRoot opens rel (slash-separated) under root for reading. rel itself
// must not be a symlink, and must be a directory (dir) or a regular file:
// otherwise errNotAHandoff. The open is non-blocking, and what it opened is
// checked to be what rel named, so a swap between the checks is refused too.
// Other errors (permissions, too many open files, I/O) come back as they are.
func openInRoot(root *os.Root, rel string, dir bool) (*os.File, error) {
	want := func(m fs.FileMode) bool {
		if dir {
			return m.IsDir()
		}
		return m.IsRegular()
	}
	li, err := root.Lstat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return nil, errNotAHandoff
	case err != nil:
		return nil, err
	case !want(li.Mode()):
		return nil, errNotAHandoff
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, errNotAHandoff
	}
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !want(fi.Mode()) || !os.SameFile(li, fi) {
		_ = f.Close()
		return nil, errNotAHandoff
	}
	return f, nil
}

// OpenHandoff opens the handoff file name (a file name, never a path) in
// worktree's handoff directory for reading, as the listing reads it: inside
// the worktree, never through a symlink, never blocking. A name that is
// absent, a symlink or not a regular file is an error wrapping
// fs.ErrNotExist; any other error (permissions, too many open files, I/O)
// is returned as it is. The caller closes the file.
func OpenHandoff(worktree, name string) (*os.File, error) {
	if worktree == "" || name == "" || name != path.Base(name) || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, errNotAHandoff
	}
	root, dir, err := openHandoffDir(worktree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	_ = dir.Close()
	return openInRoot(root, HandoffDirRelPath+"/"+name, false)
}
