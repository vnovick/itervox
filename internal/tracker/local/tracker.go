// Package local is the file-based tracker (#85): one Markdown file per
// issue in a directory (by default <project>/.itervox/issues/), editable by
// hand, from the dashboard, or by agents through the agent actions.
//
// The directory is the source of truth. Every call rescans it, re-reading
// only files whose size or modification time changed, so edits made in an
// editor are picked up without a restart; Watch (#133) also wakes the
// orchestrator as soon as a file changes instead of at the next poll. A file
// that does not parse is reported (Problems, and a log line when it changes)
// and its last good version keeps being served; it is never fatal.
//
// The files are meant to be committed and shared, so Itervox writes them
// the way git merges best: a comment it adds is a file of its own in the
// issue's comment folder (comment_files.go) and never rewrites the issue
// file, no write stamps an `updated:` time, and a new issue skips every
// number git knows for the folder on any branch (ids_git.go).
package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// DefaultPrefix is the identifier prefix for new issues (ITX-1, ITX-2, …).
const DefaultPrefix = "ITX"

// ItervoxAuthor is the author name of comments Itervox writes.
const ItervoxAuthor = "Itervox"

// identifierRe is what an issue file name (without .md) must look like.
var identifierRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*-[0-9]+$`)

// Config configures a Tracker.
type Config struct {
	Dir            string // the issues directory
	Prefix         string // identifier prefix for CreateIssue; DefaultPrefix when empty
	ActiveStates   []string
	TerminalStates []string
	// Assignee narrows the issue lists (candidates and the board) to the
	// issues whose `assignee` names this person, ignoring case
	// (tracker.assignee): with the files shared in git, each person's
	// daemon then takes only their own issues. Reads by ID are not narrowed.
	// Empty lists every issue.
	Assignee string
}

// Problem is a file that could not be read.
type Problem struct {
	Path string
	Err  string
}

// Tracker is the local file tracker.
type Tracker struct {
	dir      string
	prefix   string
	assignee string // Config.Assignee, trimmed; read-only after New
	now      func() time.Time

	mu       sync.Mutex
	active   []string
	terminal []string
	entries  map[string]*entry // identifier → entry
	// changes counts rescans that found a file changed outside Itervox
	// (added, edited or removed); Watch wakes the orchestrator when it moves
	// (#133). Itervox's own writes record their stamp and do not count.
	changes uint64
	// watched is set while Watch holds a healthy watch on the directory:
	// reads are then served from the entries the watch keeps current, and
	// only writes rescan first (#133).
	watched bool
	// scanErr is the last directory scan's error, nil after a good scan. A
	// watch serves reads from the entries only while it is nil: a directory
	// that cannot be read is reported, never served as current.
	scanErr error
	// commentDirs are the identifiers whose comment folder the last scan
	// listed, whether or not their issue file is there: a new issue never
	// takes the number of a folder left behind.
	commentDirs map[string]bool

	// gitMu guards the cached git answer (ids_git.go). It is never taken
	// while mu is held, nor mu while it is held.
	gitMu  sync.Mutex
	gitMax int
	gitAt  time.Time
	gitTTL time.Duration
}

type entry struct {
	path    string
	file    issueFile
	good    bool // file holds a successfully parsed version
	stamp   stamp
	readAt  time.Time // when the file was last read
	problem string
	// firstMod is the file's modification time when this tracker first
	// listed it, the CreatedAt of an issue whose file has no `created:`
	// (see issueLocked). The file existed by then, so it is never earlier
	// than the issue's real creation; later edits (a state change) do not
	// move it.
	firstMod time.Time
	// comments are the issue's comment files, by file name
	// (comment_files.go); nil without a comment folder.
	comments map[string]*commentEntry
}

// racyWindow is how close to its read a file's modification time may be
// before the read is distrusted: a second edit in the same timestamp tick
// (filesystems with coarse mtimes) would otherwise keep the same stamp and
// never be read. Such a file is read again on the next call.
const racyWindow = 2 * time.Second

// settled reports whether a file whose stamp is now cur needs no new read:
// its stamp is the one read at readAt, and its modification time is older
// than the racy window before that read (an edit within the same timestamp
// tick as the read is read again).
func (s stamp) settled(cur stamp, readAt time.Time) bool {
	return s == cur && cur.mod.Before(readAt.Add(-racyWindow))
}

type stamp struct {
	mod  time.Time
	size int64
}

// New returns a tracker over cfg.Dir. The directory is created on the first
// write; a missing directory reads as no issues.
func New(cfg Config) *Tracker {
	prefix := strings.TrimSpace(cfg.Prefix)
	if prefix == "" {
		prefix = DefaultPrefix
	}
	return &Tracker{dir: cfg.Dir, prefix: prefix, assignee: strings.TrimSpace(cfg.Assignee), now: time.Now,
		active: append([]string{}, cfg.ActiveStates...), terminal: append([]string{}, cfg.TerminalStates...),
		entries: map[string]*entry{}, commentDirs: map[string]bool{}, gitTTL: defaultGitFloorTTL}
}

var (
	_ tracker.Tracker             = (*Tracker)(nil)
	_ tracker.DetailBatcher       = (*Tracker)(nil)
	_ tracker.IdempotentCommenter = (*Tracker)(nil)
	_ tracker.StateListSetter     = (*Tracker)(nil)
)

// Dir is the issues directory.
func (t *Tracker) Dir() string { return t.dir }

// SetStateLists replaces the active and terminal states (dashboard settings).
func (t *Tracker) SetStateLists(active, terminal []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active = append([]string{}, active...)
	t.terminal = append([]string{}, terminal...)
}

// Problems lists the files that currently fail to parse, and the issues
// directory itself when it cannot be listed.
func (t *Tracker) Problems() []Problem {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Problem
	if err := t.syncLocked(); err != nil {
		out = append(out, Problem{Path: t.dir, Err: err.Error()})
	}
	for ident, e := range t.entries {
		if e.problem != "" {
			out = append(out, Problem{Path: e.path, Err: e.problem})
		}
		for name, ce := range e.comments {
			if ce.problem != "" {
				out = append(out, Problem{Path: filepath.Join(commentsDirFor(t.dir, ident), name), Err: ce.problem})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// refreshLocked re-reads changed files and drops deleted ones. A missing
// directory means no issues; any other failure to list it is returned and
// the last good scan is kept, because callers treat an absent issue as
// deleted (reconcile stops its worker) and a read error is not a deletion.
func (t *Tracker) refreshLocked() error {
	dirEntries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			if len(t.entries) > 0 {
				t.changes++ // the directory, and every issue in it, is gone
			}
			t.entries = map[string]*entry{}
			t.scanErr = nil
			return nil
		}
		slog.Warn("local tracker: cannot read the issues directory", "dir", t.dir, "error", err)
		t.scanErr = fmt.Errorf("local tracker: read %s: %w", t.dir, err)
		return t.scanErr
	}
	t.scanErr = nil
	seen := map[string]bool{}
	dirs := map[string]bool{}
	changed := false
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue // includes atomicfs temp files (.name.tmp-*)
		}
		if de.IsDir() {
			if ident := strings.TrimSuffix(name, commentsDirSuffix); ident != name && identifierRe.MatchString(ident) {
				dirs[ident] = true
			}
			continue
		}
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		ident := strings.TrimSuffix(name, ".md")
		if !identifierRe.MatchString(ident) {
			continue
		}
		path := filepath.Join(t.dir, name)
		info, err := de.Info()
		if err != nil {
			continue
		}
		seen[ident] = true
		st := stamp{mod: info.ModTime(), size: info.Size()}
		e := t.entries[ident]
		if e != nil && e.stamp.settled(st, e.readAt) {
			continue
		}
		if e == nil {
			e = &entry{path: path, firstMod: st.mod}
			t.entries[ident] = e
		}
		// A racy re-read of an unchanged stamp is not a change.
		changed = changed || e.stamp != st
		e.stamp = st
		t.readLocked(e)
	}
	for ident := range t.entries {
		if !seen[ident] {
			delete(t.entries, ident)
			changed = true
		}
	}
	for ident, e := range t.entries {
		if t.refreshCommentsLocked(ident, e, dirs[ident]) {
			changed = true
		}
	}
	t.commentDirs = dirs
	if changed {
		t.changes++
	}
	return nil
}

// commentDirsLocked lists the comment folders of the issues the last scan
// found, for Watch to watch. Caller holds mu.
func (t *Tracker) commentDirsLocked() []string {
	out := make([]string, 0, len(t.commentDirs))
	for ident := range t.commentDirs {
		if _, ok := t.entries[ident]; ok {
			out = append(out, commentsDirFor(t.dir, ident))
		}
	}
	sort.Strings(out)
	return out
}

// syncLocked brings the entries up to date before a read: a rescan, unless
// a healthy watch keeps them current. A watch is healthy only while the last
// scan succeeded; otherwise the read rescans and returns the error. Caller
// holds mu.
func (t *Tracker) syncLocked() error {
	if t.watched && t.scanErr == nil {
		return nil
	}
	return t.refreshLocked()
}

// readLocked reads and parses e's file. On failure the last good version
// stays and the problem is recorded (and logged when it changes).
func (t *Tracker) readLocked(e *entry) {
	e.readAt = time.Now() // compared with file mtimes, so the wall clock
	data, err := os.ReadFile(e.path)
	// A conflict is a problem even when the file still parses (one confined
	// to the description does): serving it would hand an agent both sides
	// and the markers, and writing it would bury the conflict.
	conflict := err == nil && hasConflictMarkers(data)
	if err == nil {
		var f issueFile
		if f, err = parseIssueFile(data); err == nil && !conflict {
			e.file, e.good, e.problem = f, true, ""
			return
		}
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if conflict {
		detail := ""
		if msg != "" {
			detail = " (" + msg + ")"
		}
		msg = "git merge conflict markers in the file: two branches changed this issue, or each created an issue " +
			"under this identifier. Resolve the conflict; if the two sides are different issues, keep one here and " +
			"move the other to a new file under an identifier no file uses" + detail
	}
	if msg != e.problem {
		slog.Warn("local tracker: cannot read an issue file; serving its last good version, if any",
			"path", e.path, "error", msg)
	}
	e.problem = msg
}

// hasConflictMarkers reports whether data holds a merge conflict as git
// writes it: a `<<<<<<<` line, then a `=======` line, then a `>>>>>>>` line,
// at line starts. A conflict that starts in a fenced code block does not
// count, so an issue that shows one as an example is not one. One that
// starts outside a fence counts wherever its other two lines are: git
// writes them at line starts whatever the text around them, so a conflict
// whose sides open a code block, or hold an example of their own, has them
// inside what reads as a fence. Outside code blocks it errs toward a
// conflict: a line a person writes there that starts with `<<<<<<<`,
// followed by a fenced example, reads as one (a backslash in front of it
// keeps it text, as the guide says), since missing a real conflict would
// let a write bury it. A conflict whose start git puts inside a code block
// (both sides opened the same block, or edited a line in one) is missed;
// git reports every conflicted file itself, and the guide says to check.
// Itervox escapes a start line in text it writes (isStructural), so no
// description or comment it writes reads as one.
func hasConflictMarkers(data []byte) bool {
	lines := strings.Split(string(data), "\n")
	fence := ""
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if f := codeFence(line); f != "" {
			switch t := strings.TrimSpace(line); {
			case fence == "":
				fence = f
			case strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "":
				fence = "" // a closing fence: only fence characters
			}
			continue
		}
		if fence == "" && isConflictStart(line) {
			// The first start outside a fence decides: a conflict after a
			// later one would follow this one too.
			return conflictFollows(lines[i+1:])
		}
	}
	return false
}

// isConflictStart reports whether line opens a merge conflict as git writes
// it (`<<<<<<<`, alone or before a label).
func isConflictStart(line string) bool {
	return line == "<<<<<<<" || strings.HasPrefix(line, "<<<<<<< ")
}

// conflictFollows reports whether lines hold a `=======` line and, after it,
// a `>>>>>>>` line (alone or before a label).
func conflictFollows(lines []string) bool {
	separated := false
	for _, l := range lines {
		l = strings.TrimSuffix(l, "\r")
		switch {
		case !separated && l == "=======":
			separated = true
		case separated && (l == ">>>>>>>" || strings.HasPrefix(l, ">>>>>>> ")):
			return true
		}
	}
	return false
}

// codeFence returns the fence a Markdown code fence line opens or closes
// (three or more backticks or tildes, indented at most three spaces), or "".
func codeFence(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return ""
	}
	for _, ch := range []string{"`", "~"} {
		n := len(trimmed) - len(strings.TrimLeft(trimmed, ch))
		if n >= 3 {
			return strings.Repeat(ch, 3)
		}
	}
	return ""
}

// issueLocked builds the domain issue for ident, resolving blocker states
// and branches from the other files. A blocker with no file has no state,
// which keeps the dependent blocked (fail-safe).
func (t *Tracker) issueLocked(ident string) (domain.Issue, bool) {
	e := t.entries[ident]
	if e == nil || !e.good {
		return domain.Issue{}, false
	}
	is := withFileComments(e.file.toIssue(ident), ident, e)
	// No write stamps `updated:` any more (it would make every two
	// branches that touch an issue conflict): the issue was last updated
	// when its file last changed or its newest comment was written,
	// whichever is later; an `updated:` an earlier version wrote counts
	// until the file's next write drops it.
	updated := e.stamp.mod
	if e.file.Updated != nil && e.file.Updated.After(updated) {
		updated = *e.file.Updated
	}
	if newest := newestCommentAt(e); newest.After(updated) {
		updated = newest
	}
	if !updated.IsZero() {
		u := updated.UTC()
		is.UpdatedAt = &u
	}
	if is.CreatedAt == nil && !e.firstMod.IsZero() {
		// `created:` is optional in a hand-written file. Without it the
		// issue had no creation time, and the automation event poll never
		// counts a move into a polled state from an unpolled one
		// (enteredFromUnpolledState) for an issue with none. The file's
		// first-seen modification time stands in: it is not the current
		// mtime, which the state edit itself bumps (a moved issue would read
		// as just created), nor the birth time, which an atomic rename-on-save
		// (editors, Itervox's own writes) resets. Not written to the file.
		created := e.firstMod.UTC()
		is.CreatedAt = &created
	}
	for _, b := range e.file.BlockedBy {
		// The same resolver as a parent reference (family.go): an identifier
		// written in another case names the same issue.
		id, be := t.lookupLocked(b)
		ref := domain.BlockerRef{ID: &id, Identifier: &id}
		if be != nil && be.good {
			st := be.file.State
			ref.State = &st
			if be.file.Branch != "" {
				br := be.file.Branch
				ref.BranchName = &br
			}
		}
		is.BlockedBy = append(is.BlockedBy, ref)
	}
	return is, true
}

// sortedIdentifiersLocked orders the parsed issues keep accepts by prefix,
// then number. keep sees the identifier and the file's state, so callers
// filter before the issues are sorted and converted (#210).
func (t *Tracker) sortedIdentifiersLocked(keep func(ident, state string) bool) []string {
	ids := make([]string, 0, len(t.entries))
	for id, e := range t.entries {
		if e.good && keep(id, e.file.State) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		pi, ni := splitIdent(ids[i])
		pj, nj := splitIdent(ids[j])
		if pi != pj {
			return pi < pj
		}
		return ni < nj
	})
	return ids
}

// maxIssueNumber is the highest issue number Itervox counts or gives out:
// a larger one (a typo, a file made by hand, in git's history for good)
// would overflow the next number, so it counts as no number.
const maxIssueNumber = 1<<31 - 1

func splitIdent(id string) (string, int) {
	i := strings.LastIndex(id, "-")
	n, err := strconv.Atoi(id[i+1:])
	if err != nil || n > maxIssueNumber {
		n = 0
	}
	return strings.ToUpper(id[:i]), n
}

func matchesState(state string, states []string) bool {
	for _, s := range states {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(state)) {
			return true
		}
	}
	return false
}

// issuesWhere returns the issues keep accepts, in identifier order. keep
// is asked about each file's identifier (the issue's ID) and state before
// anything is converted, so a poll for a few active issues no longer builds
// and sorts every issue on the board (#210).
func (t *Tracker) issuesWhere(keep func(ident, state string) bool) ([]domain.Issue, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.syncLocked(); err != nil {
		return nil, err
	}
	var out []domain.Issue // nil when nothing matches, as before
	for _, id := range t.sortedIdentifiersLocked(keep) {
		if is, ok := t.issueLocked(id); ok {
			out = append(out, is)
		}
	}
	return out, nil
}

// FetchCandidateIssues returns the issues in an active state (in the
// assignee scope, when one is set).
func (t *Tracker) FetchCandidateIssues(_ context.Context) ([]domain.Issue, error) {
	t.mu.Lock()
	active := append([]string{}, t.active...)
	t.mu.Unlock()
	return t.issuesWhere(func(ident, state string) bool { return matchesState(state, active) && t.assignedLocked(ident) })
}

// FetchIssuesByStates returns the issues in any of stateNames (in the
// assignee scope, when one is set).
func (t *Tracker) FetchIssuesByStates(_ context.Context, stateNames []string) ([]domain.Issue, error) {
	if len(stateNames) == 0 {
		return []domain.Issue{}, nil
	}
	return t.issuesWhere(func(ident, state string) bool { return matchesState(state, stateNames) && t.assignedLocked(ident) })
}

// assignedLocked reports whether ident's issue is in the assignee scope
// (Config.Assignee): every issue is without one. Caller holds mu.
func (t *Tracker) assignedLocked(ident string) bool {
	if t.assignee == "" {
		return true
	}
	e := t.entries[ident]
	return e != nil && slices.ContainsFunc(e.file.Assignees, func(a string) bool {
		return strings.EqualFold(strings.TrimSpace(a), t.assignee)
	})
}

// FetchIssueStatesByIDs returns the issues with the given IDs; unknown IDs
// are left out.
func (t *Tracker) FetchIssueStatesByIDs(_ context.Context, issueIDs []string) ([]domain.Issue, error) {
	if len(issueIDs) == 0 {
		return []domain.Issue{}, nil
	}
	want := map[string]bool{}
	for _, id := range issueIDs {
		want[id] = true
	}
	return t.issuesWhere(func(ident, _ string) bool { return want[ident] }) // a local issue's ID is its identifier
}

// FetchIssueDetailsByIDs is FetchIssueStatesByIDs: comments are always
// included.
func (t *Tracker) FetchIssueDetailsByIDs(ctx context.Context, issueIDs []string) ([]domain.Issue, error) {
	return t.FetchIssueStatesByIDs(ctx, issueIDs)
}

// FetchIssueDetail returns one issue with its comments.
func (t *Tracker) FetchIssueDetail(_ context.Context, issueID string) (*domain.Issue, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.syncLocked(); err != nil {
		return nil, err
	}
	is, ok := t.issueLocked(issueID)
	if !ok {
		return nil, &tracker.NotFoundError{Adapter: "local", Identifier: issueID}
	}
	return &is, nil
}

// FetchIssueByIdentifier returns one issue; the ID is the identifier.
func (t *Tracker) FetchIssueByIdentifier(ctx context.Context, identifier string) (*domain.Issue, error) {
	return t.FetchIssueDetail(ctx, identifier)
}

// update applies change to issueID's file and writes it.
func (t *Tracker) update(issueID string, change func(f *issueFile)) (issueFile, error) {
	return t.updateIf(issueID, func(f *issueFile) bool { change(f); return true })
}

// updateIf applies change to issueID's file and writes it when change
// reports a change.
func (t *Tracker) updateIf(issueID string, change func(f *issueFile) bool) (issueFile, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.refreshLocked(); err != nil {
		return issueFile{}, err
	}
	e := t.entries[issueID]
	if e == nil {
		return issueFile{}, &tracker.NotFoundError{Adapter: "local", Identifier: issueID}
	}
	// Read the file itself, whatever its stamp says: the change is applied
	// to what is on disk now, never over an edit the scan has not seen.
	t.readLocked(e)
	if !e.good {
		return issueFile{}, &tracker.NotFoundError{Adapter: "local", Identifier: issueID}
	}
	if e.problem != "" {
		return issueFile{}, fmt.Errorf("local tracker: %s does not parse (%s); fix it before Itervox writes to it", e.path, e.problem)
	}
	f := e.file
	f.Labels = append([]string{}, f.Labels...)
	f.BlockedBy = append([]string{}, f.BlockedBy...)
	f.Comments = append([]fileComment{}, f.Comments...)
	if !change(&f) {
		return e.file, nil
	}
	// No `updated:` stamp: two branches that each change an issue would
	// otherwise always conflict on that line. One an earlier version wrote
	// is dropped (issueLocked reads the time from the file instead).
	f.Updated = nil
	if err := t.writeLocked(e, f); err != nil {
		return issueFile{}, err
	}
	return f, nil
}

// writeIssueFile writes an issue file; a variable so a test can fail it.
var writeIssueFile = atomicfs.WriteFile

func (t *Tracker) writeLocked(e *entry, f issueFile) error {
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return fmt.Errorf("local tracker: %w", err)
	}
	data := f.render()
	if err := writeIssueFile(e.path, data, 0o644); err != nil {
		return fmt.Errorf("local tracker: write %s: %w", e.path, err)
	}
	if again, err := parseIssueFile(data); err == nil {
		f = again // what is on disk now, including the front matter it edits next
	}
	e.file, e.good, e.problem = f, true, ""
	e.readAt = time.Now() // compared with file mtimes, so the wall clock
	if info, err := os.Stat(e.path); err == nil {
		// An edit between the rename and this stat is caught by the racy
		// window: the file is read again on the next call.
		e.stamp = stamp{mod: info.ModTime(), size: info.Size()}
	}
	return nil
}

// UpdateIssueState sets the issue's state.
func (t *Tracker) UpdateIssueState(_ context.Context, issueID, stateName string) error {
	_, err := t.update(issueID, func(f *issueFile) { f.State = stateName })
	return err
}

var _ tracker.LabelEditor = (*Tracker)(nil)

// EditIssueLabels implements tracker.LabelEditor (#368) on the issue file's
// labels front matter, read from the file itself. Labels are free-form
// here, so every add is written; an edit that changes nothing leaves the
// file alone.
func (t *Tracker) EditIssueLabels(_ context.Context, issueID string, add, remove []string) error {
	_, err := t.updateIf(issueID, func(f *issueFile) bool {
		out, changed := tracker.EditLabelNames(f.Labels, add, remove)
		f.Labels = out
		return changed
	})
	return err
}

// SetIssueBranch records the issue's branch.
func (t *Tracker) SetIssueBranch(_ context.Context, issueID, branchName string) error {
	_, err := t.update(issueID, func(f *issueFile) { f.Branch = branchName })
	return err
}

// CreateComment writes a comment by Itervox as a file of its own in the
// issue's comment folder; the issue file is not rewritten. Its time is
// after every comment the issue has, so comments Itervox writes keep the
// order it wrote them in. Like any write, it is refused while the issue file
// does not parse.
func (t *Tracker) CreateComment(_ context.Context, issueID, body string) (*domain.Comment, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.writableLocked(issueID)
	if err != nil {
		return nil, err
	}
	at := t.now().UTC().Truncate(time.Millisecond)
	if newest := newestCommentAt(e); !at.After(newest) {
		at = newest.Truncate(time.Millisecond).Add(time.Millisecond)
	}
	c := fileComment{At: at, Author: ItervoxAuthor, Body: strings.TrimSpace(body),
		follows: len(e.file.Comments), hasFollows: true}
	names, err := t.addCommentsLocked(issueID, e, []fileComment{c})
	if err != nil {
		return nil, err
	}
	return &domain.Comment{ID: fileCommentID(issueID, names[0]), Body: c.Body,
		CreatedAt: &at, AuthorID: ItervoxAuthor, AuthorName: ItervoxAuthor}, nil
}

// writableLocked rescans and returns issueID's entry when Itervox may write
// to the issue: its file exists and parses now. Caller holds mu.
func (t *Tracker) writableLocked(issueID string) (*entry, error) {
	if err := t.refreshLocked(); err != nil {
		return nil, err
	}
	e := t.entries[issueID]
	if e == nil {
		return nil, &tracker.NotFoundError{Adapter: "local", Identifier: issueID}
	}
	// The file itself, whatever its stamp says (as updateIf does): a conflict
	// git left within the scan's racy window still stops the write.
	t.readLocked(e)
	if !e.good {
		return nil, &tracker.NotFoundError{Adapter: "local", Identifier: issueID}
	}
	if e.problem != "" {
		return nil, fmt.Errorf("local tracker: %s does not parse (%s); fix it before Itervox writes to it", e.path, e.problem)
	}
	return e, nil
}

// CreateCommentWithKey writes a comment carrying an idempotency key.
func (t *Tracker) CreateCommentWithKey(ctx context.Context, issueID, key, body string) (*domain.Comment, error) {
	return t.CreateComment(ctx, issueID, tracker.MarkCommentKey(body, key))
}

// FindCommentByKey reports whether a comment with key exists on the issue.
func (t *Tracker) FindCommentByKey(ctx context.Context, issueID, key string) (*domain.Comment, bool, error) {
	is, err := t.FetchIssueDetail(ctx, issueID)
	if err != nil {
		return nil, false, err
	}
	for i := range is.Comments {
		if tracker.CommentHasKey(is.Comments[i].Body, key) {
			c := is.Comments[i]
			return &c, true, nil
		}
	}
	return nil, false, nil
}

// CreateIssue writes a new issue file with the next free number (one no
// file, comment folder or branch git knows uses). in.Labels go to its labels
// front matter and, with in.BlockedBySource, the source issue to its
// blocked_by front matter. in.BlocksID adds the new issue to that issue's
// blocked_by. in.ParentID is written as its parent (a link, not a blocker)
// and in.Assignees as its assignee: none given is none (an agent's issue
// and a split under plan_split.assignee none wait for a person, as on
// Linear), except for the operator's own task (in.OperatorTask:
// ownAssignees, as for an issue the sync pulls).
func (t *Tracker) CreateIssue(ctx context.Context, sourceIssueID string, in tracker.NewIssue) (*domain.Issue, error) {
	if strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("local tracker: an issue needs a title")
	}
	f := issueFile{Title: strings.TrimSpace(in.Title), State: in.State, Body: strings.TrimSpace(in.Body),
		Parent: strings.TrimSpace(in.ParentID), Assignees: distinctNames(in.Assignees)}
	if in.OperatorTask {
		f.Assignees = t.ownAssignees(f.Assignees)
	}
	f.Labels = distinctNames(in.Labels)
	if in.BlockedBySource {
		source := strings.TrimSpace(sourceIssueID)
		if source == "" {
			return nil, fmt.Errorf("local tracker: blocked_by_source needs a source issue")
		}
		f.BlockedBy = []string{source}
	}
	floor := t.gitFloor(ctx)
	t.mu.Lock()
	ident, err := t.createLocked(f, floor)
	if err != nil {
		t.mu.Unlock()
		return nil, err
	}
	is, _ := t.issueLocked(ident)
	t.mu.Unlock()
	if blocks := strings.TrimSpace(in.BlocksID); blocks != "" {
		if err := t.addBlocker(blocks, ident); err != nil {
			return &is, &tracker.FollowUpError{Identifier: ident, Failed: []string{tracker.FollowUpBlocks},
				Err: fmt.Errorf("local tracker: %s was created but adding it to %s's blocked_by failed: %w", ident, blocks, err)}
		}
	}
	return &is, nil
}

// ownAssignees is the assignee of an issue the operator's own daemon writes
// for itself (New task, an issue the sync pulls): names, or, when there are
// none and the tracker is narrowed to one person (Config.Assignee), that
// person. An issue with no assignee is nobody's under the scope, so the
// daemon that wrote it would never list or start it. An agent's issue
// never gets one (#182: no write made on an agent's behalf assigns).
func (t *Tracker) ownAssignees(names []string) []string {
	if out := distinctNames(names); len(out) > 0 || t.assignee == "" {
		return out
	}
	return []string{t.assignee}
}

// distinctNames trims names and drops empty ones and repeats (ignoring
// case), keeping the first spelling.
func distinctNames(names []string) []string {
	var out []string
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.ContainsFunc(out, func(have string) bool { return strings.EqualFold(have, n) }) {
			out = append(out, n)
		}
	}
	return out
}

// addBlocker adds blocker to issueID's blocked_by unless it is there.
func (t *Tracker) addBlocker(issueID, blocker string) error {
	_, err := t.update(issueID, func(f *issueFile) {
		if !slices.ContainsFunc(f.BlockedBy, func(b string) bool { return strings.EqualFold(b, blocker) }) {
			f.BlockedBy = append(f.BlockedBy, blocker)
		}
	})
	return err
}

var _ tracker.IssueLinker = (*Tracker)(nil)

// LinkIssue implements tracker.IssueLinker. Each blocked_by write leaves an
// entry already there alone; the parent write sets the issue's parent to
// in.ParentID (a plan split's Continue split redoing an owed link, #388).
func (t *Tracker) LinkIssue(_ context.Context, issueID, sourceIssueID string, in tracker.NewIssue, parts []string) error {
	var failed []string
	var errs []error
	for _, part := range parts {
		var err error
		switch part {
		case tracker.FollowUpBlockedBySource:
			if src := strings.TrimSpace(sourceIssueID); src != "" {
				err = t.addBlocker(issueID, src)
			}
		case tracker.FollowUpBlocks:
			if blocks := strings.TrimSpace(in.BlocksID); blocks != "" {
				err = t.addBlocker(blocks, issueID)
			}
		case tracker.FollowUpParent:
			if parent := strings.TrimSpace(in.ParentID); parent != "" {
				_, err = t.updateIf(issueID, func(f *issueFile) bool {
					if f.Parent == parent {
						return false
					}
					f.Parent = parent
					return true
				})
			}
		}
		if err != nil {
			failed, errs = append(failed, part), append(errs, err)
		}
	}
	if len(failed) > 0 {
		return &tracker.FollowUpError{Identifier: issueID, Failed: failed, Err: errors.Join(errs...)}
	}
	return nil
}

// createLocked writes f as a new issue with the next free number for the
// prefix, stamping created: past floor (the highest number git knows,
// gitFloor) and every issue file and comment folder the directory holds.
// Caller holds mu.
func (t *Tracker) createLocked(f issueFile, floor int) (string, error) {
	ident, err := t.nextIdentLocked(floor)
	if err != nil {
		return "", err
	}
	if err := t.writeNewLocked(ident, &entry{path: filepath.Join(t.dir, ident+".md")}, f); err != nil {
		return "", err
	}
	return ident, nil
}

// nextIdentLocked is the identifier a new issue gets: past every number an
// issue file, a comment folder or git (floor) has, with neither its file
// nor its comment folder on disk. Caller holds mu.
func (t *Tracker) nextIdentLocked(floor int) (string, error) {
	if err := t.refreshLocked(); err != nil {
		return "", err
	}
	next := floor + 1
	take := func(id string) {
		if p, n := splitIdent(id); strings.EqualFold(p, t.prefix) && n >= next {
			next = n + 1
		}
	}
	for id := range t.entries {
		take(id)
	}
	for id := range t.commentDirs {
		take(id)
	}
	if next > maxIssueNumber {
		return "", fmt.Errorf("local tracker: no issue number left for %s (the highest is %d)", t.prefix, maxIssueNumber)
	}
	ident := fmt.Sprintf("%s-%d", t.prefix, next)
	for _, p := range []string{filepath.Join(t.dir, ident+".md"), commentsDirFor(t.dir, ident)} {
		if _, err := os.Lstat(p); err == nil {
			return "", fmt.Errorf("local tracker: %s already exists", p)
		}
	}
	return ident, nil
}

// writeNewLocked writes f as the file of the new issue ident and makes e
// (its entry, with e.path set) the issue's. Caller holds mu.
func (t *Tracker) writeNewLocked(ident string, e *entry, f issueFile) error {
	now := t.now().UTC().Truncate(time.Second)
	f.Created, f.Updated = &now, nil
	if f.Extra == nil {
		f.Extra = map[string]any{}
	}
	if err := t.writeLocked(e, f); err != nil {
		return err
	}
	t.entries[ident] = e
	return nil
}

// WriteIssue writes a new issue file for identifier (used to seed examples
// and the demo). It refuses to overwrite.
func WriteIssue(dir, identifier string, f IssueSpec) error {
	if !identifierRe.MatchString(identifier) {
		return fmt.Errorf("local tracker: %q is not an issue identifier (like ITX-1)", identifier)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, identifier+".md")
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("local tracker: %s already exists", path)
	}
	// A comment folder left by an earlier issue of this number: the new
	// issue would inherit its comments.
	if cdir := commentsDirFor(dir, identifier); exists(cdir) {
		return fmt.Errorf("local tracker: %s already exists (comments of an earlier %s)", cdir, identifier)
	}
	file := issueFile{Title: f.Title, State: f.State, Priority: f.Priority, Labels: f.Labels,
		BlockedBy: f.BlockedBy, Body: strings.TrimSpace(f.Body), Created: f.Created, Extra: map[string]any{}}
	return atomicfs.WriteFile(path, file.render(), 0o644)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// IssueSpec describes an issue for WriteIssue.
type IssueSpec struct {
	Title     string
	State     string
	Priority  *int
	Labels    []string
	BlockedBy []string
	Body      string
	Created   *time.Time
}

var _ tracker.BlockerReader = (*Tracker)(nil)

// FetchIssueBlockers implements tracker.BlockerReader: the issue file's
// blocked_by, each with the state of its file now (none when that file is
// missing or does not parse). A local issue's list is never cut short.
func (t *Tracker) FetchIssueBlockers(ctx context.Context, identifier string) ([]domain.BlockerRef, error) {
	issue, err := t.FetchIssueByIdentifier(ctx, identifier)
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, &tracker.NotFoundError{Adapter: "local", Identifier: identifier}
	}
	return issue.BlockedBy, nil
}
