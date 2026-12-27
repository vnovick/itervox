package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/tracker"
)

// The surface the local issue sync (#118, internal/tracker/localsync) reads
// and writes the files through. Its writes are Itervox's own: they record
// the file's new stamp, so Watch does not report them as edits, and they
// re-read the file first, so a hand edit made since the last scan is never
// overwritten.

// SyncIssue is one issue file as the sync sees it.
type SyncIssue struct {
	Identifier  string
	Title       string
	State       string
	Description string
	Priority    *int
	Labels      []string // as written in the file
	BlockedBy   []string
	Comments    []SyncComment
	// Remote is the `remote:` front matter key: the linked remote issue's
	// identifier, empty when the issue is not linked.
	Remote string
	// ModTime is the file's modification time: when it was last written,
	// by a person or by Itervox.
	ModTime time.Time
}

// SyncComment is one comment in an issue file.
type SyncComment struct {
	At     time.Time
	Author string
	Body   string
	// Untimed: a comment file that names no time, so At is its modification
	// time, which a touch moves (the sync identifies it by File instead).
	Untimed bool
	// File is the comment file's name ("" for a comment in the issue file).
	File string
}

// SyncIssues returns every issue whose file parses now, sorted by
// identifier. A file that does not parse is left out, even when an earlier
// version did: the sync never reads or writes a malformed file, as Itervox
// never writes one for dispatch either.
func (t *Tracker) SyncIssues() ([]SyncIssue, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.refreshLocked(); err != nil {
		return nil, err
	}
	var out []SyncIssue
	for _, id := range t.sortedIdentifiersLocked(func(string, string) bool { return true }) {
		e := t.entries[id]
		if e.problem != "" {
			continue
		}
		out = append(out, syncIssueLocked(id, e))
	}
	return out, nil
}

// syncIssueLocked is e as the sync sees it: the issue file's fields, and
// its comments from the file and from its comment files in time order.
// ModTime is the issue file's: a comment is not a field edit. Caller holds
// mu.
func syncIssueLocked(ident string, e *entry) SyncIssue {
	f := e.file
	si := SyncIssue{Identifier: ident, Title: f.Title, State: f.State, Description: f.Body,
		Priority: f.Priority, Labels: append([]string{}, f.Labels...), BlockedBy: append([]string{}, f.BlockedBy...),
		Remote: f.Remote, ModTime: e.stamp.mod}
	files := fileCommentsSorted(e)
	for _, i := range commentOrder(f.Comments, files) { // as the issue shows them
		var c fileComment
		name := ""
		if i >= 0 {
			c = f.Comments[i]
		} else {
			c, name = files[-1-i].fileComment, files[-1-i].name
		}
		si.Comments = append(si.Comments, SyncComment{At: c.At, Author: c.Author, Body: c.Body, Untimed: c.untimed, File: name})
	}
	return si
}

// SyncEdit is a change the sync applies to one issue file. A nil field is
// left as it is; Comments are written as comment files (comment_files.go),
// so a comment alone never rewrites the issue file.
type SyncEdit struct {
	Title       *string
	State       *string
	Description *string
	// Priority sets the priority; ClearPriority removes it.
	Priority      *int
	ClearPriority bool
	Labels        *[]string
	BlockedBy     *[]string
	Remote        *string
	Comments      []SyncComment
}

// hasFieldEdit reports whether edit changes the issue file itself.
func (edit SyncEdit) hasFieldEdit() bool {
	return edit.Title != nil || edit.State != nil || edit.Description != nil || edit.Priority != nil ||
		edit.ClearPriority || edit.Labels != nil || edit.BlockedBy != nil || edit.Remote != nil
}

// syncComments is comments as their files keep them: the time to the
// second (what the sync compares), in time order. Comments in the same
// second are spaced a millisecond apart in the order given, so their files
// list in that order; the sync, which compares to the second, sees the same
// times.
func syncComments(comments []SyncComment) []fileComment {
	out := make([]fileComment, 0, len(comments))
	for _, c := range comments {
		out = append(out, fileComment{At: c.At.UTC().Truncate(time.Second), Author: c.Author, Body: strings.TrimSpace(c.Body)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	for i, run := 1, 0; i < len(out); i++ {
		if out[i].At.Equal(out[i-1].At.Truncate(time.Second)) && run < 999 {
			run++
			out[i].At = out[i].At.Add(time.Duration(run) * time.Millisecond)
		} else {
			run = 0
		}
	}
	return out
}

// ApplySync applies edit to the issue's file and comment folder and returns
// the issue as written. The issue file is rewritten only for a field edit.
func (t *Tracker) ApplySync(identifier string, edit SyncEdit) (SyncIssue, error) {
	// All or nothing, as when it was one file write: the comments go first,
	// then the fields, and a failure in either removes the comment files this
	// call wrote. The sync records nothing for an apply that failed and
	// applies the edit whole on its next cycle, so comment files left behind
	// would be written twice and pushed back as new local comments.
	var written []string
	if len(edit.Comments) > 0 {
		t.mu.Lock()
		e, err := t.writableLocked(identifier)
		if err == nil {
			if written, err = t.addCommentsLocked(identifier, e, syncComments(edit.Comments)); err != nil {
				t.removeCommentsLocked(identifier, written)
			}
		}
		t.mu.Unlock()
		if err != nil {
			return SyncIssue{}, err
		}
	}
	if edit.hasFieldEdit() {
		if _, err := t.update(identifier, func(f *issueFile) {
			if edit.Title != nil && strings.TrimSpace(*edit.Title) != "" {
				f.Title = strings.TrimSpace(*edit.Title)
			}
			if edit.State != nil && strings.TrimSpace(*edit.State) != "" {
				f.State = strings.TrimSpace(*edit.State)
			}
			if edit.Description != nil {
				f.Body = strings.TrimSpace(*edit.Description)
			}
			switch {
			case edit.ClearPriority:
				f.Priority = nil
			case edit.Priority != nil:
				p := *edit.Priority
				f.Priority = &p
			}
			if edit.Labels != nil {
				f.Labels = append([]string{}, (*edit.Labels)...)
			}
			if edit.BlockedBy != nil {
				f.BlockedBy = append([]string{}, (*edit.BlockedBy)...)
			}
			if edit.Remote != nil {
				f.Remote = strings.TrimSpace(*edit.Remote)
			}
		}); err != nil {
			t.mu.Lock()
			t.removeCommentsLocked(identifier, written) // the issue file may be gone: by name
			t.mu.Unlock()
			return SyncIssue{}, err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[identifier]
	if len(written) == 0 && !edit.hasFieldEdit() {
		var err error // nothing to write: the file must still be writable, as before
		if e, err = t.writableLocked(identifier); err != nil {
			return SyncIssue{}, err
		}
	}
	if e == nil || !e.good {
		return SyncIssue{}, &tracker.NotFoundError{Adapter: "local", Identifier: identifier}
	}
	return syncIssueLocked(identifier, e), nil
}

// CreateSyncIssue writes a new issue file for an issue pulled from the
// remote tracker, with the next free number for the prefix, and its
// comments as comment files, and returns it as written. Either all of it is
// written or none of it: a comment that fails to write removes the issue
// again, so the sync pulls it whole on its next cycle. si.Identifier and
// si.ModTime are ignored.
func (t *Tracker) CreateSyncIssue(si SyncIssue) (SyncIssue, error) {
	if strings.TrimSpace(si.Title) == "" || strings.TrimSpace(si.State) == "" {
		return SyncIssue{}, fmt.Errorf("local tracker: an issue needs a title and a state")
	}
	f := issueFile{Title: strings.TrimSpace(si.Title), State: strings.TrimSpace(si.State), Body: strings.TrimSpace(si.Description),
		Priority: si.Priority, Labels: si.Labels, BlockedBy: si.BlockedBy, Remote: strings.TrimSpace(si.Remote),
		Assignees: t.ownAssignees(nil)}
	floor := t.gitFloor(context.Background())
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(si.Comments) == 0 {
		ident, err := t.createLocked(f, floor)
		if err != nil {
			return SyncIssue{}, err
		}
		return syncIssueLocked(ident, t.entries[ident]), nil
	}
	// The comments first, the issue file last: until the file is written no
	// read serves the issue (a poll never sees it half made, and nobody can
	// comment on it), and its comment folder holds its number. A failure
	// removes the comment files this call wrote, and no issue is left for the
	// sync to take for a linked one.
	ident, err := t.nextIdentLocked(floor)
	if err != nil {
		return SyncIssue{}, err
	}
	if err := os.MkdirAll(t.dir, 0o755); err != nil { // the first file written may be a comment
		return SyncIssue{}, fmt.Errorf("local tracker: %w", err)
	}
	e := &entry{path: filepath.Join(t.dir, ident+".md")}
	written, err := t.addCommentsLocked(ident, e, syncComments(si.Comments))
	if err == nil {
		if _, serr := os.Lstat(e.path); serr == nil || t.entries[ident] != nil {
			err = fmt.Errorf("local tracker: %s was written by someone else while its comments were", e.path)
		}
	}
	if err == nil {
		err = t.writeNewLocked(ident, e, f)
	}
	if err != nil {
		t.removeCommentsLocked(ident, written)
		return SyncIssue{}, err
	}
	return syncIssueLocked(ident, e), nil
}
