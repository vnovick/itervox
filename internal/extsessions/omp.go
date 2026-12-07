package extsessions

// Oh My Pi (`omp`, https://github.com/can1357/oh-my-pi) sessions. The
// layout is documented in omp's docs/session.md and written by
// packages/coding-agent/src/session/session-manager.ts:
//
//	<sessions>/<encoded-cwd>/<timestamp>_<session-id>.jsonl
//
// Each file starts with a fixed-width, 256-byte title slot
// ({"type":"title","v":1,"title",…,"pad"}, session-title-slot.ts; legacy
// files have none), then the session header ({"type":"session",
// "version":3,"id","timestamp","cwd","title"?}, session-entries.ts
// SessionHeader), then entries {"type","id","parentId","timestamp",…}.
// Entries form a tree through parentId; the active branch is the path from
// the leaf to the root, and the leaf is the last entry's own id, or the
// activeLeafId it carries when it was written off the active branch
// (session-entries.ts sessionEntryLeafId / resolveSessionLeafId).

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// ompProfileName is omp's profile-name rule (packages/utils/src/dirs.ts
// PROFILE_NAME_RE); an invalid name falls back to the default profile, as
// omp's own module-load resolution does.
var ompProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// DefaultOmpSessionsDir is omp's sessions directory as omp itself resolves
// it (packages/utils/src/dirs.ts DirResolver / getSessionsDir) from the
// daemon's environment: ~/.omp/agent/sessions, under
// ~/.omp/profiles/<name>/agent for OMP_PROFILE (else PI_PROFILE),
// PI_CODING_AGENT_DIR/sessions for a relocated agent directory,
// PI_CONFIG_DIR in place of .omp, and $XDG_DATA_HOME/omp/sessions on
// Linux and macOS once that directory exists. "" when no home directory is
// known.
func DefaultOmpSessionsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return ompSessionsDir(os.LookupEnv, home, runtime.GOOS)
}

func ompSessionsDir(lookup func(string) (string, bool), home, goos string) string {
	env := func(k string) string { v, _ := lookup(k); return v }
	profile, set := lookup("OMP_PROFILE")
	if !set {
		profile = env("PI_PROFILE")
	}
	profile = strings.TrimSpace(profile)
	if profile == "default" || profile == "." || profile == ".." || strings.HasSuffix(profile, ".") ||
		!ompProfileName.MatchString(profile) {
		profile = ""
	}
	root := filepath.Join(home, cmp.Or(env("PI_CONFIG_DIR"), ".omp"))
	if profile != "" {
		root = filepath.Join(root, "profiles", profile)
	}
	defaultAgent := filepath.Join(root, "agent")
	agent := defaultAgent
	if d := env("PI_CODING_AGENT_DIR"); d != "" && profile == "" {
		if abs, err := filepath.Abs(d); err == nil {
			agent = abs
		}
	}
	if xdg := env("XDG_DATA_HOME"); xdg != "" && agent == defaultAgent && (goos == "linux" || goos == "darwin") {
		app := filepath.Join(xdg, "omp")
		if profile != "" {
			app = filepath.Join(app, "profiles", profile)
		}
		if st, err := os.Stat(app); err == nil && st.IsDir() {
			return filepath.Join(app, "sessions")
		}
	}
	return filepath.Join(agent, "sessions")
}

// ompRecord is the subset of an omp session line discovery and the
// transcript reader use. Every field is optional.
type ompRecord struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ParentID  string `json:"parentId"`
	Timestamp string `json:"timestamp"`
	// ActiveLeafID: absent (nil), null (the literal), or the leaf id.
	ActiveLeafID json.RawMessage `json:"activeLeafId"`
	// Title slot and header.
	Title   string `json:"title"`
	Cwd     string `json:"cwd"`
	Runtime struct {
		Version string `json:"version"`
	} `json:"runtime"`
	Message json.RawMessage `json:"message"`
}

// leaf is the active leaf after replaying r as the last entry, "" when it
// clears the leaf (session-entries.ts sessionEntryLeafId).
func (r ompRecord) leaf() string {
	if len(r.ActiveLeafID) == 0 {
		return r.ID
	}
	var id string
	if json.Unmarshal(r.ActiveLeafID, &id) != nil {
		return "" // null
	}
	return id
}

// discoverOmp reads <dir>/<bucket>/<timestamp>_<id>.jsonl. The bucket name
// encodes the cwd lossily (session-paths.ts getDefaultSessionDirName), so
// every bucket is read and the header's cwd decides. Sub-directories of a
// bucket are a session's artifacts (sub-agent transcripts among them), not
// sessions of their own.
func discoverOmp(dir string, since time.Time) ([]Session, error) {
	buckets, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, b := range buckets {
		if !b.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, b.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			name := f.Name()
			// Rewrite temps are .<name>.jsonl.<snowflake>.tmp; archives .jsonl.gz.
			if f.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".jsonl") || !strings.Contains(name, "_") {
				continue
			}
			info, err := f.Info()
			if err != nil || info.ModTime().Before(since) {
				continue
			}
			if s, ok := readOmpSession(filepath.Join(dir, b.Name(), name), info.ModTime()); ok {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// ompHeadLines bounds the lines read for a session's metadata: the title
// slot, the header and the first entries (for the omp version).
const ompHeadLines = 32

// readOmpSession reads a session file's title slot, header and the omp
// version of its first entry that records one.
func readOmpSession(path string, mod time.Time) (Session, bool) {
	s := Session{Backend: BackendOmp, Path: path, Format: FormatOmpJSONL, UpdatedAt: mod}
	slotTitle, headerTitle := "", ""
	header := false
	lines := 0
	_ = headLines(path, headScanBytes, func(line []byte) bool {
		lines++
		var r ompRecord
		if json.Unmarshal(line, &r) != nil {
			return lines < ompHeadLines
		}
		switch {
		case lines == 1 && r.Type == "title":
			slotTitle = strings.TrimSpace(r.Title)
			return true
		case !header:
			// The first logical line must be the header (session-loader.ts).
			if r.Type != "session" || r.ID == "" {
				return false
			}
			header = true
			s.ID, s.Cwd = r.ID, r.Cwd
			s.StartedAt = parseTime(r.Timestamp)
			headerTitle = strings.TrimSpace(r.Title)
		case r.Runtime.Version != "":
			s.CLIVersion = r.Runtime.Version
			return false
		}
		return lines < ompHeadLines
	})
	if !header || !plausibleSessionID(s.ID) {
		return Session{}, false
	}
	s.Title = cmp.Or(slotTitle, headerTitle)
	return s, true
}

// isOmpLease reports whether file is omp's ownership lease of session id:
// <session-owners>/<id>.lock, held open by the process writing the session
// (session-storage.ts sessionLeasePath, pi-utils file-lock.ts getLockPath).
func isOmpLease(file, id string) bool {
	return filepath.Base(file) == id+".lock" && filepath.Base(filepath.Dir(file)) == "session-owners"
}

// ompPageBytes and ompMaxScanBytes bound one page of an omp transcript:
// a page takes the branch entries within ompPageBytes of where it starts,
// and reads backwards at most ompMaxScanBytes looking for the next entry
// of the active branch. Entries of other branches (abandoned siblings,
// late usage records) between two branch entries are skipped in rounds of
// ompPageBytes; when more than ompMaxScanBytes of them separate two branch
// entries, the page ends there and says so (Page.Truncated), since a
// byte-offset cursor cannot resume a branch from a line that is not on it.
// Variables only so tests can shrink them; never changed at run time.
var (
	ompPageBytes    int64 = pageScanBytes
	ompMaxScanBytes int64 = 16 * pageScanBytes
)

// readOmpTranscript reads a page of an omp session's active branch, newest
// last, through ompPages (see readOmpPage).
func readOmpTranscript(s Session, before int64, limit int) (Page, error) {
	st, err := os.Stat(s.Path)
	if err != nil {
		return Page{}, err
	}
	size := st.Size()
	end := before
	if end < 0 || end > size {
		end = size
	}
	key := ompPageKey{end: end, first: before < 0 || before >= size, limit: limit}
	if p, ok := ompPages.get(s.Path, size, st.ModTime(), key); ok {
		return p, nil
	}
	p, err := readOmpPage(s.Path, size, key)
	if err != nil {
		return Page{}, err
	}
	ompPages.put(s.Path, size, st.ModTime(), key, p)
	return p, nil
}

// readOmpPage reads one page of the file at path, size bytes long.
// Reading backwards from key.end, the last entry gives the leaf and each
// branch entry its parent; entries of other branches are skipped. A page
// takes the branch entries within ompPageBytes of where it starts (and its
// first ones however far back they are), then
// stops at the next branch entry however far back it is (up to
// ompMaxScanBytes), so the cursor it returns starts at a branch entry and
// the next page continues from that entry's id.
//
// A leaf the last entry captured (activeLeafId) that no longer exists —
// rolled back or rewritten away — falls back to the newest entry that
// selects itself on replay, as omp does when it loads the session
// (session-entries.ts resolveSessionLeafId and lastSelfSelectedLeafId,
// session-manager.ts SessionIndex.rebuild). That is known for sure only
// once the whole file was read without finding the leaf; when the scan
// stopped at ompMaxScanBytes first, the fallback is taken over the entries
// it read and the page is marked Truncated.
func readOmpPage(path string, size int64, key ompPageKey) (Page, error) {
	sc := &ompScan{end: key.end, limit: key.limit, first: key.first}
	stop, err := sc.run(path)
	if err != nil {
		return Page{}, err
	}
	truncated := sc.capped(stop)
	if key.first && !sc.matched && sc.want != "" && sc.fallback != "" && (stop == 0 || truncated) {
		sc = &ompScan{end: key.end, limit: key.limit, want: sc.fallback, known: true}
		if stop, err = sc.run(path); err != nil {
			return Page{}, err
		}
	}
	truncated = truncated || sc.capped(stop) || sc.broken(stop)
	page := Page{Before: stop, HasMore: sc.refused && stop > 0, Truncated: truncated, Size: size}
	for i := len(sc.rev) - 1; i >= 0; i-- {
		for _, e := range sc.rev[i] {
			page.Entries = append(page.Entries, abbreviate(e))
		}
	}
	return page, nil
}

// ompPageKey identifies one page of a file: where it starts, whether it is
// the page that resolves the leaf, and its entry limit.
type ompPageKey struct {
	end   int64
	first bool
	limit int
}

// ompPageCache keeps the pages computed for the most recently read omp
// transcripts, so the Sessions panel re-reading every loaded page every
// few seconds does not rescan a large file that has not changed. A file's
// pages are valid while its size and modification time are those they
// were computed at; any change drops them all.
type ompPageCache struct {
	mu    sync.Mutex
	files map[string]*ompCachedFile
	clock uint64
}

type ompCachedFile struct {
	size  int64
	mod   time.Time
	used  uint64
	pages map[ompPageKey]Page
}

// The cache's bounds: files kept, and pages kept per file.
const (
	ompCacheFiles = 8
	ompCachePages = 32
)

var ompPages = &ompPageCache{files: map[string]*ompCachedFile{}}

func (c *ompPageCache) get(path string, size int64, mod time.Time, key ompPageKey) (Page, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.files[path]
	if f == nil || f.size != size || !f.mod.Equal(mod) {
		return Page{}, false
	}
	p, ok := f.pages[key]
	if !ok {
		return Page{}, false
	}
	c.clock++
	f.used = c.clock
	p.Entries = slices.Clone(p.Entries)
	return p, true
}

func (c *ompPageCache) put(path string, size int64, mod time.Time, key ompPageKey, p Page) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.files[path]
	if f == nil || f.size != size || !f.mod.Equal(mod) {
		if f == nil && len(c.files) >= ompCacheFiles {
			oldest := ""
			for k, v := range c.files {
				if oldest == "" || v.used < c.files[oldest].used {
					oldest = k
				}
			}
			delete(c.files, oldest)
		}
		f = &ompCachedFile{size: size, mod: mod, pages: map[ompPageKey]Page{}}
		c.files[path] = f
	}
	if _, ok := f.pages[key]; !ok && len(f.pages) >= ompCachePages {
		clear(f.pages)
	}
	c.clock++
	f.used = c.clock
	p.Entries = slices.Clone(p.Entries)
	f.pages[key] = p
}

// ompScan is one backwards pass of readOmpTranscript over a page.
type ompScan struct {
	end   int64 // where the page starts (exclusive)
	limit int
	first bool // the page resolves the leaf from the last entry

	want     string // the next branch entry's id, newest first
	known    bool   // want has been set
	matched  bool   // an entry with the wanted id was found
	done     bool   // the root was reached, or the leaf is cleared
	refused  bool   // stopped at a branch entry
	fallback string // the newest self-selecting entry seen (first page)
	rev      [][]Entry
	n        int
}

// run scans backwards from sc.end in rounds of ompPageBytes until the
// branch is done, the page stops at a branch entry, or it reaches the start
// of the file or ompMaxScanBytes, and returns the offset it stopped at.
func (sc *ompScan) run(path string) (int64, error) {
	pos := sc.end
	for {
		stop, err := tailLines(path, pos, ompPageBytes, sc.line)
		if err != nil {
			return 0, err
		}
		if sc.done || sc.refused || stop == 0 || stop >= pos || sc.end-stop >= ompMaxScanBytes {
			return stop, nil
		}
		pos = stop
	}
}

// capped reports whether a run that stopped at stop ended at its byte
// bound (ompMaxScanBytes, or a line it could not read past) with older
// lines left unread, rather than at the root, a cleared leaf, a branch
// entry or the start of the file.
func (sc *ompScan) capped(stop int64) bool {
	return !sc.done && !sc.refused && stop > 0
}

// broken reports whether a run that followed the branch reached the start
// of the file still looking for a parent: the parent's line could not be
// read (over maxRecordBytes, which tailLines skips, or not decodable), so
// the history older than it is not shown.
func (sc *ompScan) broken(stop int64) bool {
	return sc.matched && !sc.done && !sc.refused && stop == 0
}

// line takes one line of the backwards scan (tailLines' callback).
func (sc *ompScan) line(line []byte, start int64) bool {
	if !bytes.Contains(line, []byte(`"id"`)) {
		return true
	}
	var r ompRecord
	if json.Unmarshal(line, &r) != nil || r.ID == "" || r.Type == "title" || r.Type == "session" {
		return true
	}
	if sc.first && sc.fallback == "" && r.leaf() == r.ID {
		sc.fallback = r.ID
	}
	if !sc.known {
		sc.known = true
		sc.want = r.ID // a page cursor starts at a branch entry
		if sc.first {
			sc.want = r.leaf()
		}
		if sc.want == "" {
			sc.done = true
			return false
		}
	}
	if r.ID != sc.want {
		return true
	}
	sc.matched = true
	// The page-size bound ends a page that has taken something; a page's
	// first entries are taken however far back the scan found them.
	if sc.n >= sc.limit || (sc.n > 0 && sc.end-start > ompPageBytes) {
		sc.refused = true
		return false
	}
	if es := ompEntries(r); len(es) > 0 {
		sc.rev = append(sc.rev, es)
		sc.n += len(es)
	}
	sc.want = r.ParentID
	sc.done = sc.want == ""
	return !sc.done
}

// ompEntries turns one branch entry into transcript entries: user text
// (not the messages omp injects itself), assistant text and tool calls by
// name, tool results, and the user's own `!` shell runs. Thinking, images,
// developer and extension messages, summaries and state entries are not
// shown (packages/ai/src/types.ts UserMessage, AssistantMessage,
// ToolResultMessage; session/transcript/messages.ts BashExecutionMessage).
func ompEntries(r ompRecord) []Entry {
	if r.Type != "message" {
		return nil
	}
	var msg struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		Synthetic bool            `json:"synthetic"`
		ToolName  string          `json:"toolName"`
		Command   string          `json:"command"`
		Output    string          `json:"output"`
		ExitCode  *int            `json:"exitCode"`
	}
	if json.Unmarshal(r.Message, &msg) != nil {
		return nil
	}
	at := parseTime(r.Timestamp)
	switch msg.Role {
	case "user":
		if msg.Synthetic {
			return nil
		}
		var text string
		if json.Unmarshal(msg.Content, &text) == nil {
			if strings.TrimSpace(text) == "" {
				return nil
			}
			return []Entry{{Role: "user", Kind: KindText, Text: text, At: at}}
		}
		var out []Entry
		for _, b := range ompBlocks(msg.Content) {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				out = append(out, Entry{Role: "user", Kind: KindText, Text: b.Text, At: at})
			}
		}
		return out
	case "assistant":
		var out []Entry
		for _, b := range ompBlocks(msg.Content) {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					out = append(out, Entry{Role: "assistant", Kind: KindText, Text: b.Text, At: at})
				}
			case "toolCall":
				out = append(out, Entry{Role: "assistant", Kind: KindTool, Text: b.Name, At: at})
			}
		}
		return out
	case "toolResult":
		var parts []string
		for _, b := range ompBlocks(msg.Content) {
			if b.Type == "text" && b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return []Entry{{Role: "user", Kind: KindToolResult, Text: strings.Join(parts, "\n"), At: at}}
	case "bashExecution":
		out := []Entry{{Role: "user", Kind: KindTool, Text: "bash", At: at}}
		result := msg.Output
		if msg.ExitCode != nil && *msg.ExitCode != 0 {
			result = strings.TrimRight(result, "\n") + fmt.Sprintf("\n(exit %d)", *msg.ExitCode)
		}
		return append(out, Entry{Role: "user", Kind: KindToolResult, Text: result, At: at})
	}
	return nil
}

type ompBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

func ompBlocks(raw json.RawMessage) []ompBlock {
	var blocks []ompBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}
