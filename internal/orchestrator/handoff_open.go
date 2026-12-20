package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
)

// Reading from a worktree the agent controls. Every handoff listing
// (listHandoffs: the Handoffs view, both prompt blocks, the decision logs,
// the lesson recipe) and every read of a file an agent may have written
// (openInRoot: handoffs, their titles, OpenHandoff for research, plan
// checks, reviewer verdicts and baselines, evidence; worktree_files.go)
// go through an os.Root of the worktree, so nothing outside the worktree
// is reachable: a .itervox or .itervox/handoff that is a symlink is no
// handoff directory, and a file that is a symlink is no file. Every open
// is non-blocking and checked on the opened file, so a FIFO swapped in for
// a file (or for the directory) after it was listed cannot hang the
// reader; reads stay read-only.

// errNotAWorktreeFile: the path is absent, a symlink, or not the kind of
// file (a regular file, or a directory where one is wanted) asked for.
var errNotAWorktreeFile = fmt.Errorf("orchestrator: not a regular file in the worktree: %w", fs.ErrNotExist)

// openHandoffDir opens worktree's handoff directory: the worktree's root,
// for reading the files in it, and the directory itself, for listing it.
// A missing, symlinked or non-directory .itervox or .itervox/handoff is
// errNotAWorktreeFile; the caller closes both on success.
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
		return nil, nil, errNotAWorktreeFile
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
// otherwise errNotAWorktreeFile. The open is non-blocking, and what it opened is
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
		return nil, errNotAWorktreeFile
	case err != nil:
		return nil, err
	case !want(li.Mode()):
		return nil, errNotAWorktreeFile
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, errNotAWorktreeFile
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
		return nil, errNotAWorktreeFile
	}
	return f, nil
}

// listHandoffs lists the regular files in worktree's handoff directory
// whose name keep accepts, sorted (the ISO8601 prefix orders them oldest
// first), with the worktree's root to read them through (openInRoot); the
// caller closes the root. A worktree without a handoff directory, or whose
// handoff directory is not a directory inside it, has none: a nil root.
func listHandoffs(worktree string, keep func(name string) bool) (*os.Root, []string) {
	if worktree == "" {
		return nil, nil
	}
	root, dir, err := openHandoffDir(worktree)
	if err != nil {
		return nil, nil
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		_ = root.Close()
		return nil, nil
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && keep(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return root, names
}

// OpenHandoff opens the handoff file name (a file name, never a path) in
// worktree's handoff directory for reading, as the listing reads it: inside
// the worktree, never through a symlink, never blocking. A name that is
// absent, a symlink or not a regular file is an error wrapping
// fs.ErrNotExist; any other error (permissions, too many open files, I/O)
// is returned as it is. The caller closes the file.
func OpenHandoff(worktree, name string) (*os.File, error) {
	if worktree == "" || name == "" || name != path.Base(name) || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, errNotAWorktreeFile
	}
	root, dir, err := openHandoffDir(worktree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	_ = dir.Close()
	return openInRoot(root, HandoffDirRelPath+"/"+name, false)
}
