package orchestrator

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
)

// worktree_files.go — the daemon's reads and writes of files in the
// folders agents write into (.itervox/handoff, .itervox/review,
// .itervox/evidence) and of the files a pack run delivers (pack_skills.go,
// pack_mcp.go). The agent owns its worktree, so each goes through an
// os.Root of it: no path, symlink or `..` reaches outside the worktree. A
// read opens a regular file only, never through a symlink at the path and
// never blocking (openInRoot: a FIFO cannot hang the reader, and the event
// loop reads reviewer verdicts), and reads at most a bound. A write goes to
// a temporary file renamed over the path, so whatever is at the path, a
// symlink included, is replaced and never written through.

// Bounds of the files the daemon reads back from a reviewer's folder and
// the evidence folder: far above what Itervox or an agent writes there.
const (
	maxReviewVerdictBytes    = 1 << 20
	maxReviewerBaselineBytes = 8 << 20
	maxEvidenceFileBytes     = 1 << 20
)

// handoffRedactSlack is how far past its bound a handoff for a prompt is
// read, so a secret that crosses the bound is still redacted whole before
// the cut.
const handoffRedactSlack = 4 << 10

// readWorktreeFile reads rel (slash-separated) in worktree: at most max
// bytes, truncated when the file is longer. rel must be a regular file, not
// a symlink; anything else, or no file, is an error wrapping
// fs.ErrNotExist (errNotAWorktreeFile).
func readWorktreeFile(worktree, rel string, max int) (data []byte, truncated bool, err error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = root.Close() }()
	return readInRoot(root, rel, max)
}

// readInRoot reads rel (slash-separated) through root: at most max bytes,
// truncated when the file is longer. rel must be a regular file, not a
// symlink; anything else, or no file, is an error wrapping fs.ErrNotExist
// (errNotAWorktreeFile).
func readInRoot(root *os.Root, rel string, max int) ([]byte, bool, error) {
	f, err := openInRoot(root, rel, false)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > max {
		return data[:max], true, nil
	}
	return data, false, nil
}

// removeWorktreeFile removes rel (slash-separated) in worktree, through
// its root: a symlink at rel is removed itself, and a folder that leads
// outside the worktree is an error. No file is not an error.
func removeWorktreeFile(worktree, rel string) error {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// writeWorktreeFile replaces rel (slash-separated) in worktree with data,
// creating rel's folders: data goes to a temporary file in rel's folder,
// synced, then renamed over rel. A folder that leads outside the worktree
// is an error; whatever is at rel (a symlink, a FIFO) is replaced, never
// written through; a directory at rel is an error.
func writeWorktreeFile(worktree, rel string, data []byte, perm fs.FileMode) error {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return writeInRoot(root, rel, data, perm)
}

// writeInRoot is writeWorktreeFile through an open root.
func writeInRoot(root *os.Root, rel string, data []byte, perm fs.FileMode) (err error) {
	dir := path.Dir(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := path.Join(dir, "."+path.Base(rel)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, rel)
}

// handoffPromptBody reads the handoff name through root for a prompt
// block: redacted, trimmed, and at most max bytes, cut on a rune boundary
// with an ellipsis and cut reports a cut. It reads handoffRedactSlack past
// max, so a secret across the bound is redacted before the cut.
func handoffPromptBody(root *os.Root, name string, max int) (body string, cut bool, err error) {
	data, truncated, err := readInRoot(root, HandoffDirRelPath+"/"+name, max+handoffRedactSlack)
	if err != nil {
		return "", false, err
	}
	body = strings.TrimSpace(logging.RedactString(string(data)))
	if truncated || len(body) > max {
		return boundUTF8(body, max), true, nil
	}
	return body, false, nil
}
