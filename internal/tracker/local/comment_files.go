package local

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/domain"
)

// Comments Itervox writes go to files of their own, one per comment, in a
// folder next to the issue file (ITX-4.md, ITX-4.comments/), so adding a
// comment never rewrites the issue file: two branches that each comment on
// an issue, or one that moves it while the other comments, merge without a
// conflict. Comments under the issue file's `## Comments` heading (the
// format before, and still the easiest one to write by hand) are read as
// before and never moved; the issue shows both kinds in time order.
//
// A comment file:
//
//	---
//	author: Itervox
//	created: 2026-12-27T10:15:30.123Z
//	---
//
//	The comment, in Markdown.
//
// Its name starts with the time, so the folder lists in time order, and
// ends with random hex, so two clones never write the same name:
// 20261227T101530.123Z-itervox-3f9a1c.md. Itervox never rewrites a comment
// file once written; an edit made by hand is read like any other.

// commentsDirSuffix names an issue's comment folder: ITX-4.comments.
const commentsDirSuffix = ".comments"

// maxCommentFile bounds one comment file read.
const maxCommentFile = 1 << 20

const (
	commentNameTime = "20060102T150405.000Z"
	commentFileTime = "2006-01-02T15:04:05.000Z07:00"
)

// commentEntry is one comment file as last read.
type commentEntry struct {
	stamp   stamp
	readAt  time.Time
	comment fileComment
	good    bool // comment holds a successfully parsed version
	problem string
}

func commentsDirFor(dir, ident string) string {
	return filepath.Join(dir, ident+commentsDirSuffix)
}

// commentFileName is a new comment file's name: its time, its author and
// six random hex digits.
func commentFileName(at time.Time, author string) (string, error) {
	var rnd [3]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", fmt.Errorf("local tracker: comment file name: %w", err)
	}
	return at.UTC().Format(commentNameTime) + "-" + authorSlug(author) + "-" + hex.EncodeToString(rnd[:]) + ".md", nil
}

// authorSlug is the author as it appears in a comment file's name: lower
// case letters and digits, other runs as one dash, at most 24 characters.
func authorSlug(author string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(author) {
		if b.Len() >= 24 {
			break
		}
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	if s := strings.Trim(b.String(), "-"); s != "" {
		return s
	}
	return "comment"
}

// renderCommentFile serialises a comment as a comment file.
func renderCommentFile(c fileComment) []byte {
	var b bytes.Buffer
	b.WriteString("---\n")
	author, _ := yaml.Marshal(map[string]string{"author": strings.TrimSpace(strings.ReplaceAll(c.Author, "\n", " "))})
	b.Write(author)
	b.WriteString("created: " + c.At.UTC().Format(commentFileTime) + "\n")
	if c.hasFollows {
		fmt.Fprintf(&b, "follows: %d\n", c.follows)
	}
	b.WriteString("---\n\n")
	if body := strings.TrimSpace(c.Body); body != "" {
		b.WriteString(body + "\n")
	}
	return b.Bytes()
}

// parseCommentFile parses a comment file. A file without front matter is
// all body; a missing time comes from the file name, else the file's
// modification time (untimed).
func parseCommentFile(data []byte, name string, mod time.Time) (fileComment, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	c := fileComment{At: mod, untimed: true}
	if at, ok := commentNameTimeOf(name); ok {
		c.At, c.untimed = at, false
	}
	front, body, ok, err := splitFrontMatter(text)
	if !ok {
		c.Body = strings.TrimSpace(text)
		return c, nil
	}
	if err != nil {
		return fileComment{}, err
	}
	raw := map[string]any{}
	if err := yaml.Unmarshal([]byte(front), &raw); err != nil {
		return fileComment{}, fmt.Errorf("front matter: %w", err)
	}
	if author, ok := stringKey(raw, "author"); ok {
		c.Author = strings.TrimSpace(author)
	}
	at, err := timeKey(raw, "created")
	if err != nil {
		return fileComment{}, err
	}
	if at != nil {
		c.At, c.untimed = *at, false
	}
	if v, ok := raw["follows"]; ok {
		n, isInt := v.(int)
		if !isInt || n < 0 {
			return fileComment{}, fmt.Errorf("follows must be a number of comments, got %v", v)
		}
		c.follows, c.hasFollows = n, true
	}
	c.Body = strings.TrimSpace(body)
	return c, nil
}

// commentNameTimeOf reads the time a comment file's name starts with.
func commentNameTimeOf(name string) (time.Time, bool) {
	if len(name) >= len(commentNameTime) {
		if at, err := time.Parse(commentNameTime, name[:len(commentNameTime)]); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// readCommentFile reads a regular file only (never a symlink, a FIFO or a
// device), opened without blocking, at most maxCommentFile bytes.
func readCommentFile(path string) ([]byte, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return nil, errors.New("changed while it was read")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCommentFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCommentFile {
		return nil, fmt.Errorf("larger than %d KiB", maxCommentFile>>10)
	}
	return data, nil
}

// refreshCommentsLocked brings e's comment files up to date: has says the
// last directory listing showed ident's comment folder. It reports whether
// a comment file was added, edited or removed. A folder that cannot be
// listed keeps its last good comments. Caller holds mu.
func (t *Tracker) refreshCommentsLocked(ident string, e *entry, has bool) bool {
	if !has {
		if len(e.comments) == 0 {
			return false
		}
		e.comments = nil
		return true
	}
	dir := commentsDirFor(t.dir, ident)
	des, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			changed := len(e.comments) > 0
			e.comments = nil
			return changed
		}
		slog.Warn("local tracker: cannot read a comment folder; serving its last good comments", "dir", dir, "error", err)
		return false
	}
	if e.comments == nil {
		e.comments = map[string]*commentEntry{}
	}
	seen := map[string]bool{}
	changed := false
	for _, de := range des {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
			continue // includes atomicfs temp files (.name.tmp-*)
		}
		info, err := commentFileInfo(de)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the listing
		}
		if err != nil {
			// Cannot be looked at now: keep its last good version, as for a
			// folder that cannot be listed.
			if e.comments[name] != nil {
				seen[name] = true
			}
			slog.Warn("local tracker: cannot read a comment file; serving its last good version, if any",
				"path", filepath.Join(dir, name), "error", err)
			continue
		}
		if !info.Mode().IsRegular() {
			continue // a symlink or a FIFO is never read
		}
		seen[name] = true
		st := stamp{mod: info.ModTime(), size: info.Size()}
		ce := e.comments[name]
		if ce != nil && ce.stamp.settled(st, ce.readAt) {
			continue
		}
		if ce == nil {
			ce = &commentEntry{}
			e.comments[name] = ce
		}
		// A racy re-read of an unchanged stamp is not a change.
		changed = changed || ce.stamp != st
		ce.stamp = st
		readCommentLocked(filepath.Join(dir, name), name, ce)
	}
	for name := range e.comments {
		if !seen[name] {
			delete(e.comments, name)
			changed = true
		}
	}
	return changed
}

// commentFileInfo looks at one entry of a comment folder; a variable so a
// test can make it fail.
var commentFileInfo = func(de fs.DirEntry) (fs.FileInfo, error) { return de.Info() }

// readCommentLocked reads and parses one comment file. On failure the last
// good version stays and the problem is recorded (and logged when it
// changes).
func readCommentLocked(path, name string, ce *commentEntry) {
	ce.readAt = time.Now() // compared with file mtimes, so the wall clock
	data, err := readCommentFile(path)
	if err == nil {
		var c fileComment
		if c, err = parseCommentFile(data, name, ce.stamp.mod); err == nil {
			if c.untimed && ce.good && ce.comment.untimed {
				// Timed by its modification time: an editor's save or a
				// checkout that touches it does not move it (nor its place).
				c.At = ce.comment.At
			}
			ce.comment, ce.good, ce.problem = c, true, ""
			return
		}
	}
	msg := err.Error()
	if msg != ce.problem {
		slog.Warn("local tracker: cannot read a comment file; serving its last good version, if any",
			"path", path, "error", msg)
	}
	ce.problem = msg
}

// addCommentsLocked writes each comment as a new file in ident's comment
// folder and records it, so the next scan does not count Itervox's own
// write as an edit from outside. It returns the file names written (on an
// error, those written before it). Caller holds mu and has refreshed.
//
// Between two files it releases mu: every file costs a sync to disk, and a
// batch the sync pulls can be long, so the tracker's readers (the event
// loop's among them) wait for one file at most. Once mu is taken again it
// stops with an error when ident's entry is no longer e or its file no
// longer parses. e may be the entry of an issue whose file is not written
// yet (CreateSyncIssue writes it last); it then stops when ident has an
// entry at all (someone wrote that file meanwhile).
func (t *Tracker) addCommentsLocked(ident string, e *entry, cs []fileComment) ([]string, error) {
	published := t.entries[ident] == e
	dir := commentsDirFor(t.dir, ident)
	// Every write goes through the issues directory's root, and only into a
	// real folder: a scan skips a comment folder that is a symlink (git can
	// bring one in) or a file, so a comment written there would land
	// wherever it points and then be lost.
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return nil, fmt.Errorf("local tracker: %w", err)
	}
	defer func() { _ = root.Close() }()
	rel := filepath.Base(dir)
	if err := realCommentFolder(root, rel, dir, true); err != nil {
		return nil, err
	}
	if t.commentDirs == nil {
		t.commentDirs = map[string]bool{}
	}
	t.commentDirs[ident] = true
	names := make([]string, 0, len(cs))
	for i, c := range cs {
		if i > 0 {
			t.mu.Unlock()
			betweenCommentWrites()
			t.mu.Lock()
			cur := t.entries[ident]
			if published && (cur != e || !e.good || e.problem != "") || !published && cur != nil {
				return names, fmt.Errorf("local tracker: %s changed while its comments were written", ident)
			}
			if err := realCommentFolder(root, rel, dir, false); err != nil {
				return names, err
			}
		}
		if e.comments == nil {
			e.comments = map[string]*commentEntry{}
		}
		c.Body = strings.TrimSpace(c.Body)
		name, err := freeCommentName(dir, e, c)
		if err != nil {
			return names, err
		}
		path := filepath.Join(dir, name)
		data := renderCommentFile(c)
		if err := writeCommentFile(root, rel+"/"+name, data, 0o644); err != nil {
			return names, fmt.Errorf("local tracker: write %s: %w", path, err)
		}
		ce := &commentEntry{comment: c, good: true, readAt: time.Now()}
		if again, err := parseCommentFile(data, name, c.At); err == nil {
			ce.comment = again // what is on disk now
		}
		if info, err := os.Lstat(path); err == nil {
			// An edit between the rename and this stat is caught by the racy
			// window: the file is read again on the next scan.
			ce.stamp = stamp{mod: info.ModTime(), size: info.Size()}
		}
		e.comments[name] = ce
		names = append(names, name)
	}
	return names, nil
}

// realCommentFolder checks that rel (ident's comment folder, dir) is a real
// folder under root, making it when create is set and it does not exist.
func realCommentFolder(root *os.Root, rel, dir string, create bool) error {
	switch info, err := root.Lstat(rel); {
	case err == nil && !info.IsDir():
		return fmt.Errorf("local tracker: %s is not a folder (a symlink or a file): comments are written only into a real folder", dir)
	case errors.Is(err, fs.ErrNotExist) && create:
		if err := root.Mkdir(rel, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("local tracker: %w", err)
		}
	case err != nil:
		return fmt.Errorf("local tracker: %w", err)
	}
	return nil
}

// betweenCommentWrites runs while addCommentsLocked has released mu between
// two files; a variable so a test can read the tracker there.
var betweenCommentWrites = func() {}

// writeCommentFile writes one comment file; a variable so a test can fail a
// write partway through a batch.
var writeCommentFile = atomicfs.WriteFileInRoot

// removeCommentsLocked removes comment files this tracker has just written
// in ident's folder (a write that failed partway takes back what it wrote,
// and only that), and the folder when it is empty, as when the first write
// failed. ident need not have an entry (its file may be gone, or not
// written yet). Through the issues directory's root, like the writes.
// Caller holds mu.
func (t *Tracker) removeCommentsLocked(ident string, names []string) {
	dir := commentsDirFor(t.dir, ident)
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		slog.Warn("local tracker: comment files written by a failed write could not be removed", "dir", dir, "error", err)
		return
	}
	defer func() { _ = root.Close() }()
	rel := filepath.Base(dir)
	e := t.entries[ident]
	for _, name := range names {
		if err := root.Remove(rel + "/" + name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("local tracker: a comment file written by a failed write could not be removed", "path", filepath.Join(dir, name), "error", err)
		}
		if e != nil {
			delete(e.comments, name)
		}
	}
	if root.Remove(rel) == nil { // only when empty
		delete(t.commentDirs, ident)
	}
}

// freeCommentName picks a comment file name no file in dir has.
func freeCommentName(dir string, e *entry, c fileComment) (string, error) {
	for range 5 {
		name, err := commentFileName(c.At, c.Author)
		if err != nil {
			return "", err
		}
		if _, taken := e.comments[name]; taken {
			continue
		}
		_, err = os.Lstat(filepath.Join(dir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return name, nil
		case err != nil:
			return "", fmt.Errorf("local tracker: %w", err)
		}
	}
	return "", fmt.Errorf("local tracker: no free comment file name in %s", dir)
}

// fileCommentsSorted returns e's readable comment files in time order, ties
// by name.
func fileCommentsSorted(e *entry) []namedComment {
	out := make([]namedComment, 0, len(e.comments))
	for name, ce := range e.comments {
		if ce.good {
			out = append(out, namedComment{name: name, fileComment: ce.comment})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].name < out[j].name
	})
	return out
}

type namedComment struct {
	name string
	fileComment
}

// fileCommentID is a comment file's comment ID: the issue's identifier and
// the file name without .md. A comment in the issue file itself keeps its
// `<identifier>-c<n>` ID.
func fileCommentID(ident, name string) string {
	return ident + "-c-" + strings.TrimSuffix(name, ".md")
}

// withFileComments adds e's comment files to is.Comments, in time order
// among the comments the issue file holds (which come first on a tie).
// Without comment files is is returned as it was.
func withFileComments(is domain.Issue, ident string, e *entry) domain.Issue {
	files := fileCommentsSorted(e)
	if len(files) == 0 {
		return is
	}
	inFile := is.Comments // toIssue's: one per e.file.Comments, in file order
	is.Comments = make([]domain.Comment, 0, len(inFile)+len(files))
	for _, i := range commentOrder(e.file.Comments, files) {
		if i >= 0 {
			is.Comments = append(is.Comments, inFile[i])
			continue
		}
		c := files[-1-i]
		at := c.At
		is.Comments = append(is.Comments, domain.Comment{
			ID:         fileCommentID(ident, c.name),
			Body:       c.Body,
			CreatedAt:  &at,
			AuthorID:   c.Author,
			AuthorName: c.Author,
		})
	}
	return is
}

// commentOrder is the order of an issue's comments: those in its file keep
// their file order, and each comment file (files, in time order) goes right
// after the file comments it follows: as many as it records (follows: one
// Itervox wrote, so a reply added below an agent's question in the file
// comes after it whatever time its header says), else those not later than
// it (a hand-written or pulled comment, by time). An index i >= 0 is file
// comment i, -1-k is comment file k.
func commentOrder(inFile []fileComment, files []namedComment) []int {
	n := len(inFile)
	slots := make([][]int, n+1)
	for k, fc := range files {
		slot := n
		if fc.hasFollows {
			slot = min(fc.follows, n)
		} else {
			for i, c := range inFile {
				if c.At.After(fc.At) {
					slot = i
					break
				}
			}
		}
		slots[slot] = append(slots[slot], -1-k)
	}
	out := make([]int, 0, n+len(files))
	for i, slot := range slots {
		out = append(out, slot...)
		if i < n {
			out = append(out, i)
		}
	}
	return out
}

// newestCommentAt is the time of e's newest comment, in the issue file or
// in a comment file; zero without comments.
func newestCommentAt(e *entry) time.Time {
	var newest time.Time
	for _, c := range e.file.Comments {
		if c.At.After(newest) {
			newest = c.At
		}
	}
	for _, ce := range e.comments {
		if ce.good && ce.comment.At.After(newest) {
			newest = ce.comment.At
		}
	}
	return newest
}
