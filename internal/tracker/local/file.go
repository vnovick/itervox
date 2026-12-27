package local

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/domain"
)

// The issue file format (#85):
//
//	---
//	title: Add a --json flag to `report`
//	state: Todo
//	priority: 2
//	labels: [cli]
//	blocked_by: [ITX-3]
//	parent: ITX-2
//	assignee: alex
//	branch: itervox/itx-4
//	created: 2026-10-09T12:00:00Z
//	updated: 2026-10-09T12:30:00Z
//	---
//
//	The description, in Markdown.
//
//	## Comments
//
//	### 2026-10-09T12:05:00Z — alex
//
//	A comment body.
//
// The file name (without .md) is the issue identifier. `## Comments` is the
// last level-2 heading of that name that is followed by at least one comment;
// each comment starts with a `### <RFC 3339 time> — <author>` line. Text
// between the heading and the first comment is kept. Markdown (code fences
// included) is never parsed to find this structure. A line of text that
// would read as that heading or as a comment header is written with a
// leading backslash (Markdown shows it unchanged) and read back without it,
// so neither a comment nor a description can change the file's structure.
// Front matter keys Itervox does not know are kept.

// commentsHeading starts the comment section.
const commentsHeading = "## Comments"

// commentHeaderRe matches a comment's first line.
var commentHeaderRe = regexp.MustCompile(`^### (\S+) —(?: (.*))?$`)

// issueFile is one parsed issue file.
type issueFile struct {
	Title     string
	State     string
	Priority  *int
	Labels    []string
	BlockedBy []string
	// Parent is the identifier of the issue this one is a sub-issue of
	// (`parent: ITX-2`): a link only, never a blocker of either issue.
	Parent string
	// Assignees are the people the issue is assigned to (`assignee: alex`,
	// or a list): free-form names, matched ignoring case by
	// tracker.assignee.
	Assignees []string
	Branch    string
	Created   *time.Time
	Updated   *time.Time
	// Remote is the linked remote issue's identifier (#118: `remote: ENG-42`
	// or `remote: "#42"`), set by the local issue sync.
	Remote string
	Extra  map[string]any // unknown front matter keys, kept on rewrite
	// front is the front matter as read from disk, without the --- lines;
	// render edits it in place (frontmatter.go). Empty for a new file.
	front string
	Body  string // the description
	// CommentsPreamble is text between `## Comments` and the first comment.
	CommentsPreamble string
	Comments         []fileComment
}

type fileComment struct {
	At     time.Time
	Author string
	Body   string
	// follows (a comment file Itervox wrote at the time, hasFollows set) is
	// how many comments the issue file had then: it is shown after those
	// and before any added to the file later, whatever time they are given
	// (commentOrder). Unset for a hand-written comment file, one the sync
	// pulled (shown by its remote time) and a comment in the issue file.
	follows    int
	hasFollows bool
	// untimed: a comment file with no `created:` and no time at the start of
	// its name, timed by its modification time.
	untimed bool
}

// knownKeys are the front matter keys issueFile reads.
var knownKeys = map[string]bool{"title": true, "state": true, "priority": true, "labels": true,
	"blocked_by": true, "parent": true, "assignee": true, "branch": true, "created": true, "updated": true, "remote": true}

// splitFrontMatter splits text (LF line endings) into its YAML front matter
// and the body after it. ok is false when text does not start with a ---
// line; an empty block (a --- line right after the first) is front matter
// with nothing in it. Issue files and comment files both use it.
func splitFrontMatter(text string) (front, body string, ok bool, err error) {
	if !strings.HasPrefix(text, "---\n") {
		return "", text, false, nil
	}
	rest := text[len("---\n"):]
	switch {
	case strings.HasPrefix(rest, "---\n"):
		return "", rest[len("---\n"):], true, nil
	case rest == "---":
		return "", "", true, nil
	}
	if end := strings.Index(rest, "\n---\n"); end >= 0 {
		return rest[:end], rest[end+len("\n---\n"):], true, nil
	}
	if strings.HasSuffix(rest, "\n---") {
		return strings.TrimSuffix(rest, "\n---"), "", true, nil
	}
	return "", "", true, errors.New("front matter is not closed (no --- line after it)")
}

// parseIssueFile parses an issue file. Any problem is an error naming it;
// the caller keeps the last good version.
func parseIssueFile(data []byte) (issueFile, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	front, body, ok, err := splitFrontMatter(text)
	if !ok {
		return issueFile{}, errors.New("missing front matter (the file must start with a --- line)")
	}
	if err != nil {
		return issueFile{}, err
	}
	raw := map[string]any{}
	if err := yaml.Unmarshal([]byte(front), &raw); err != nil {
		return issueFile{}, fmt.Errorf("front matter: %w", err)
	}
	f := issueFile{Extra: map[string]any{}, front: front}
	for k, v := range raw {
		if !knownKeys[k] {
			f.Extra[k] = v
		}
	}
	if f.Title, ok = stringKey(raw, "title"); !ok || strings.TrimSpace(f.Title) == "" {
		return issueFile{}, errors.New("front matter needs a title")
	}
	if f.State, ok = stringKey(raw, "state"); !ok || strings.TrimSpace(f.State) == "" {
		return issueFile{}, errors.New("front matter needs a state")
	}
	if v, has := raw["priority"]; has && v != nil {
		p, isInt := v.(int)
		if !isInt {
			return issueFile{}, fmt.Errorf("priority must be a number, got %v", v)
		}
		f.Priority = &p
	}
	if f.Labels, err = listKey(raw, "labels"); err != nil {
		return issueFile{}, err
	}
	if f.BlockedBy, err = listKey(raw, "blocked_by"); err != nil {
		return issueFile{}, err
	}
	if v, has := raw["parent"]; has && v != nil {
		if f.Parent, ok = stringKey(raw, "parent"); !ok {
			return issueFile{}, fmt.Errorf("parent must be one identifier, got %v", v)
		}
	}
	f.Parent = strings.TrimSpace(f.Parent)
	if f.Assignees, err = listKey(raw, "assignee"); err != nil {
		return issueFile{}, err
	}
	f.Branch, _ = stringKey(raw, "branch")
	f.Remote, _ = stringKey(raw, "remote")
	f.Remote = strings.TrimSpace(f.Remote)
	if f.Created, err = timeKey(raw, "created"); err != nil {
		return issueFile{}, err
	}
	if f.Updated, err = timeKey(raw, "updated"); err != nil {
		return issueFile{}, err
	}
	f.Body, f.CommentsPreamble, f.Comments = splitComments(strings.TrimLeft(body, "\n"))
	return f, nil
}

func stringKey(m map[string]any, key string) (string, bool) {
	v, has := m[key]
	if !has || v == nil {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	case int, float64, bool:
		return fmt.Sprint(t), true
	}
	return "", false
}

func listKey(m map[string]any, key string) ([]string, error) {
	v, has := m[key]
	if !has || v == nil {
		return nil, nil
	}
	items, isList := v.([]any)
	if !isList {
		if s, isStr := v.(string); isStr { // a single value is a one-item list
			return []string{s}, nil
		}
		return nil, fmt.Errorf("%s must be a list, got %v", key, v)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s := strings.TrimSpace(fmt.Sprint(it))
		if s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

func timeKey(m map[string]any, key string) (*time.Time, error) {
	v, has := m[key]
	if !has || v == nil {
		return nil, nil
	}
	switch t := v.(type) {
	case time.Time:
		return &t, nil
	case string:
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(t))
		if err != nil {
			return nil, fmt.Errorf("%s must be an RFC 3339 time, got %q", key, t)
		}
		return &parsed, nil
	}
	return nil, fmt.Errorf("%s must be an RFC 3339 time, got %v", key, v)
}

// isStructural reports whether line would read as the comments heading, a
// comment header, or the start of a git merge conflict (which would make
// the file read as conflicted; see hasConflictMarkers).
func isStructural(line string) bool {
	if strings.TrimRight(line, " ") == commentsHeading || isConflictStart(line) {
		return true
	}
	_, ok := commentHeaderAt(line)
	return ok
}

// escapeStructure adds a backslash to each line that is a structural line
// after any leading backslashes; unescapeStructure removes one, so any text
// round-trips. Code fences are not special: the file's structure never
// depends on parsing Markdown, so no fence (closed or not) can hide it.
func escapeStructure(text string) string {
	return mapLines(text, func(l string) string {
		if isStructural(strings.TrimLeft(l, `\`)) {
			return `\` + l
		}
		return l
	})
}

func unescapeStructure(text string) string {
	return mapLines(text, func(l string) string {
		if strings.HasPrefix(l, `\`) && isStructural(strings.TrimLeft(l, `\`)) {
			return l[1:]
		}
		return l
	})
}

func mapLines(text string, f func(string) string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = f(l)
	}
	return strings.Join(lines, "\n")
}

// commentHeaderAt parses line as a comment header.
func commentHeaderAt(line string) (fileComment, bool) {
	m := commentHeaderRe.FindStringSubmatch(strings.TrimRight(line, " "))
	if m == nil {
		return fileComment{}, false
	}
	at, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		return fileComment{}, false
	}
	return fileComment{At: at, Author: strings.TrimSpace(m[2])}, true
}

// commentSectionStart is the line index of the last `## Comments` heading
// with a comment header after it, or -1.
func commentSectionStart(lines []string) int {
	sawHeader := false
	for i := len(lines) - 1; i >= 0; i-- {
		if _, ok := commentHeaderAt(lines[i]); ok {
			sawHeader = true
		} else if sawHeader && strings.TrimRight(lines[i], " ") == commentsHeading {
			return i
		}
	}
	return -1
}

// splitComments separates the description, the text before the first
// comment, and the comments. A `## Comments` heading with no comment after
// it is part of the description.
func splitComments(body string) (desc, preamble string, comments []fileComment) {
	lines := strings.Split(body, "\n")
	idx := commentSectionStart(lines)
	if idx < 0 {
		return unescapeStructure(strings.TrimRight(body, "\n")), "", nil
	}
	desc = unescapeStructure(strings.TrimRight(strings.Join(lines[:idx], "\n"), "\n"))
	var cur *fileComment
	var buf []string
	flush := func() {
		text := unescapeStructure(strings.Trim(strings.Join(buf, "\n"), "\n"))
		if cur == nil {
			preamble = text
		} else {
			cur.Body = text
			comments = append(comments, *cur)
		}
		buf = nil
	}
	for _, l := range lines[idx+1:] {
		if c, ok := commentHeaderAt(l); ok {
			flush()
			cur = &c
			continue
		}
		buf = append(buf, l)
	}
	flush()
	return desc, preamble, comments
}

// descriptionText is the description as written to the file. It is escaped
// when it would otherwise read as a comment section or hold the start of a
// merge conflict, or when it has escaped lines of its own (so reading it
// back removes exactly one level).
func descriptionText(body string, hasComments bool) string {
	lines := strings.Split(body, "\n")
	needs := commentSectionStart(lines) >= 0 && !hasComments
	for _, l := range lines {
		if isConflictStart(l) || strings.HasPrefix(l, `\`) && isStructural(strings.TrimLeft(l, `\`)) {
			needs = true
		}
	}
	if needs {
		return escapeStructure(body)
	}
	return body
}

// render serialises f: its front matter edited in place when it was read
// from disk (frontmatter.go), otherwise in the canonical layout.
func (f issueFile) render() []byte {
	var b bytes.Buffer
	b.WriteString("---\n")
	if front, ok := f.patchFront(); ok {
		b.WriteString(front)
	} else {
		f.renderFront(&b)
	}
	b.WriteString("---\n")
	f.renderBody(&b)
	return b.Bytes()
}

// renderFront writes f's front matter in the canonical layout.
func (f issueFile) renderFront(b *bytes.Buffer) {
	writeKV := func(key string, v any) {
		node := map[string]any{key: v}
		out, _ := yaml.Marshal(node)
		b.Write(out)
	}
	writeKV("title", f.Title)
	writeKV("state", f.State)
	if f.Priority != nil {
		writeKV("priority", *f.Priority)
	}
	if len(f.Labels) > 0 {
		b.Write(flowList("labels", f.Labels))
	}
	if len(f.BlockedBy) > 0 {
		b.Write(flowList("blocked_by", f.BlockedBy))
	}
	if f.Parent != "" {
		writeKV("parent", f.Parent)
	}
	switch len(f.Assignees) {
	case 0:
	case 1:
		writeKV("assignee", f.Assignees[0])
	default:
		b.Write(flowList("assignee", f.Assignees))
	}
	if f.Branch != "" {
		writeKV("branch", f.Branch)
	}
	if f.Created != nil {
		b.WriteString("created: " + f.Created.UTC().Format(time.RFC3339) + "\n")
	}
	if f.Updated != nil {
		b.WriteString("updated: " + f.Updated.UTC().Format(time.RFC3339) + "\n")
	}
	if f.Remote != "" {
		writeKV("remote", f.Remote)
	}
	keys := make([]string, 0, len(f.Extra))
	for k := range f.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		writeKV(k, f.Extra[k])
	}
}

// renderBody writes the description and the comments, with LF line endings
// (as the reader turns CRLF into LF): what is escaped is then exactly what
// is read back (a `<<<<<<<` line before a CR is still a conflict's start).
func (f issueFile) renderBody(b *bytes.Buffer) {
	if body := lfLines(f.Body); body != "" {
		b.WriteString("\n" + descriptionText(body, len(f.Comments) > 0) + "\n")
	}
	if len(f.Comments) > 0 {
		b.WriteString("\n" + commentsHeading + "\n")
		if preamble := lfLines(f.CommentsPreamble); preamble != "" {
			b.WriteString("\n" + escapeStructure(preamble) + "\n")
		}
		for _, c := range f.Comments {
			author := strings.TrimSpace(strings.ReplaceAll(c.Author, "\n", " "))
			fmt.Fprintf(b, "\n### %s — %s\n\n%s\n", c.At.UTC().Format(time.RFC3339), author, escapeStructure(lfLines(c.Body)))
		}
	}
}

// lfLines is s with CRLF line endings turned into LF.
func lfLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// flowList renders `key: ["a", "b"]`. The sequence is marshalled whole,
// each item double-quoted, so commas, quotes and line breaks in an item
// survive a rewrite and parse back as the same single item.
func flowList(key string, items []string) []byte {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, it := range items {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: it, Style: yaml.DoubleQuotedStyle})
	}
	doc := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: key}, seq}}
	out, _ := yaml.Marshal(doc)
	return out
}

// toIssue converts a parsed file into a domain issue. Blocker states and
// branches are filled in by the tracker, which knows the other issues.
func (f issueFile) toIssue(identifier string) domain.Issue {
	is := domain.Issue{ID: identifier, Identifier: identifier, Title: f.Title, State: f.State,
		Priority: f.Priority, CreatedAt: f.Created, UpdatedAt: f.Updated}
	if f.Body != "" {
		d := f.Body
		is.Description = &d
	}
	if f.Branch != "" {
		b := f.Branch
		is.BranchName = &b
	}
	if len(f.Labels) > 0 {
		is.Labels = make([]string, len(f.Labels))
		for i, l := range f.Labels {
			is.Labels[i] = strings.ToLower(l)
		}
	}
	if len(f.Assignees) > 0 {
		is.Assignees = append([]string{}, f.Assignees...)
	}
	for i, c := range f.Comments {
		at := c.At
		is.Comments = append(is.Comments, domain.Comment{
			ID:         fmt.Sprintf("%s-c%d", identifier, i+1),
			Body:       c.Body,
			CreatedAt:  &at,
			AuthorID:   c.Author,
			AuthorName: c.Author,
		})
	}
	return is
}
