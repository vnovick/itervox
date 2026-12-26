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
}

// Problem is a file that could not be read.
type Problem struct {
	Path string
	Err  string
}

// Tracker is the local file tracker.
type Tracker struct {
	dir    string
	prefix string
	now    func() time.Time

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
}

// racyWindow is how close to its read a file's modification time may be
// before the read is distrusted: a second edit in the same timestamp tick
// (filesystems with coarse mtimes) would otherwise keep the same stamp and
// never be read. Such a file is read again on the next call.
const racyWindow = 2 * time.Second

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
	return &Tracker{dir: cfg.Dir, prefix: prefix, now: time.Now,
		active: append([]string{}, cfg.ActiveStates...), terminal: append([]string{}, cfg.TerminalStates...),
		entries: map[string]*entry{}}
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
	for _, e := range t.entries {
		if e.problem != "" {
			out = append(out, Problem{Path: e.path, Err: e.problem})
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
	changed := false
	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
			continue // includes atomicfs temp files (.name.tmp-*)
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
		if e != nil && e.stamp == st && st.mod.Before(e.readAt.Add(-racyWindow)) {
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
	if changed {
		t.changes++
	}
	return nil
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
	if err == nil {
		var f issueFile
		if f, err = parseIssueFile(data); err == nil {
			e.file, e.good, e.problem = f, true, ""
			return
		}
	}
	msg := err.Error()
	if msg != e.problem {
		slog.Warn("local tracker: cannot read an issue file; serving its last good version, if any",
			"path", e.path, "error", msg)
	}
	e.problem = msg
}

// issueLocked builds the domain issue for ident, resolving blocker states
// and branches from the other files. A blocker with no file has no state,
// which keeps the dependent blocked (fail-safe).
func (t *Tracker) issueLocked(ident string) (domain.Issue, bool) {
	e := t.entries[ident]
	if e == nil || !e.good {
		return domain.Issue{}, false
	}
	is := e.file.toIssue(ident)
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
		id := b
		ref := domain.BlockerRef{ID: &id, Identifier: &id}
		if be := t.entries[b]; be != nil && be.good {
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

func splitIdent(id string) (string, int) {
	i := strings.LastIndex(id, "-")
	n, _ := strconv.Atoi(id[i+1:])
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

// FetchCandidateIssues returns the issues in an active state.
func (t *Tracker) FetchCandidateIssues(_ context.Context) ([]domain.Issue, error) {
	t.mu.Lock()
	active := append([]string{}, t.active...)
	t.mu.Unlock()
	return t.issuesWhere(func(_, state string) bool { return matchesState(state, active) })
}

// FetchIssuesByStates returns the issues in any of stateNames.
func (t *Tracker) FetchIssuesByStates(_ context.Context, stateNames []string) ([]domain.Issue, error) {
	if len(stateNames) == 0 {
		return []domain.Issue{}, nil
	}
	return t.issuesWhere(func(_, state string) bool { return matchesState(state, stateNames) })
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
	now := t.now().UTC().Truncate(time.Second)
	f.Updated = &now
	if err := t.writeLocked(e, f); err != nil {
		return issueFile{}, err
	}
	return f, nil
}

func (t *Tracker) writeLocked(e *entry, f issueFile) error {
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return fmt.Errorf("local tracker: %w", err)
	}
	data := f.render()
	if err := atomicfs.WriteFile(e.path, data, 0o644); err != nil {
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
// file (and its updated stamp) alone.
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

// CreateComment appends a comment by Itervox.
func (t *Tracker) CreateComment(_ context.Context, issueID, body string) (*domain.Comment, error) {
	at := t.now().UTC().Truncate(time.Second)
	f, err := t.update(issueID, func(f *issueFile) {
		f.Comments = append(f.Comments, fileComment{At: at, Author: ItervoxAuthor, Body: strings.TrimSpace(body)})
	})
	if err != nil {
		return nil, err
	}
	return &domain.Comment{ID: fmt.Sprintf("%s-c%d", issueID, len(f.Comments)), Body: strings.TrimSpace(body),
		CreatedAt: &at, AuthorID: ItervoxAuthor, AuthorName: ItervoxAuthor}, nil
}

// CreateCommentWithKey appends a comment carrying an idempotency key.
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

// CreateIssue writes a new issue file with the next free number. in.Labels
// go to its labels front matter and, with in.BlockedBySource, the source
// issue to its blocked_by front matter. in.BlocksID adds the new issue to
// that issue's blocked_by. A local issue has no assignee and no parent:
// in.Assignees and in.ParentID are not written.
func (t *Tracker) CreateIssue(_ context.Context, sourceIssueID string, in tracker.NewIssue) (*domain.Issue, error) {
	if strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("local tracker: an issue needs a title")
	}
	f := issueFile{Title: strings.TrimSpace(in.Title), State: in.State, Body: strings.TrimSpace(in.Body)}
	for _, l := range in.Labels {
		if l = strings.TrimSpace(l); l != "" && !slices.ContainsFunc(f.Labels, func(have string) bool { return strings.EqualFold(have, l) }) {
			f.Labels = append(f.Labels, l)
		}
	}
	if in.BlockedBySource {
		source := strings.TrimSpace(sourceIssueID)
		if source == "" {
			return nil, fmt.Errorf("local tracker: blocked_by_source needs a source issue")
		}
		f.BlockedBy = []string{source}
	}
	t.mu.Lock()
	ident, err := t.createLocked(f)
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
// entry already there alone; a local issue has no parent.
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
// prefix, stamping created and updated. Caller holds mu.
func (t *Tracker) createLocked(f issueFile) (string, error) {
	if err := t.refreshLocked(); err != nil {
		return "", err
	}
	next := 1
	for id := range t.entries {
		if p, n := splitIdent(id); strings.EqualFold(p, t.prefix) && n >= next {
			next = n + 1
		}
	}
	ident := fmt.Sprintf("%s-%d", t.prefix, next)
	now := t.now().UTC().Truncate(time.Second)
	f.Created, f.Updated = &now, &now
	if f.Extra == nil {
		f.Extra = map[string]any{}
	}
	e := &entry{path: filepath.Join(t.dir, ident+".md")}
	if _, err := os.Stat(e.path); err == nil {
		return "", fmt.Errorf("local tracker: %s already exists", e.path)
	}
	if err := t.writeLocked(e, f); err != nil {
		return "", err
	}
	t.entries[ident] = e
	return ident, nil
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
	file := issueFile{Title: f.Title, State: f.State, Priority: f.Priority, Labels: f.Labels,
		BlockedBy: f.BlockedBy, Body: strings.TrimSpace(f.Body), Created: f.Created, Updated: f.Created, Extra: map[string]any{}}
	return atomicfs.WriteFile(path, file.render(), 0o644)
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
