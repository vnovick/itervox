package extsessions

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The omp fixtures under testdata/omp follow the shapes in omp's source
// (github.com/can1357/oh-my-pi, packages/coding-agent/src/session/):
// session-title-slot.ts (the 256-byte title slot), session-entries.ts
// (SessionHeader, SessionEntryBase with activeLeafId, the entry types),
// packages/ai/src/types.ts (user/assistant/toolResult messages, toolCall
// blocks) and session/transcript/messages.ts (bashExecution).
const (
	idOmpApp  = "019c625b-b900-7000-8000-000000000001"
	idOmpElse = "019c625b-b900-7000-8000-000000000002"
	idOmpBad  = "019c625b-b900-7000-8000-000000000003"
	idOmpSub  = "019c625b-b900-7000-8000-0000000000ff"
)

func ompFixtures(t *testing.T, now time.Time) string {
	t.Helper()
	claude, _ := fixtures(t, now)
	return filepath.Join(filepath.Dir(filepath.Dir(claude)), "omp", "agent", "sessions")
}

// Hand-started omp sessions are discovered with their metadata: the id,
// cwd and start time from the header, the current title from the title
// slot (not the header's stale one), the omp version from the first entry.
// Sub-agent transcripts, rewrite temps and a file without a header are not
// sessions, and project scope applies as for the other CLIs.
func TestDiscoverFindsOmpSessions(t *testing.T) {
	now := time.Now()
	omp := ompFixtures(t, now)
	got, err := Discover(Options{OmpSessionsDir: omp, Window: 24 * time.Hour, Roots: []string{"/work/app"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if g := ids(got); !slices.Equal(g, []string{idOmpApp}) {
		t.Fatalf("discovered %v, want [%s]", g, idOmpApp)
	}
	s := got[0]
	if s.Backend != BackendOmp || s.Format != FormatOmpJSONL || s.Cwd != "/work/app" ||
		s.Title != "Fix login redirect" || s.CLIVersion != "17.3.0" ||
		!s.StartedAt.Equal(time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("omp session metadata = %+v", s)
	}
	all, err := Discover(Options{OmpSessionsDir: omp, Window: 24 * time.Hour, Scope: ScopeAll}, now)
	if err != nil {
		t.Fatal(err)
	}
	if g := ids(all); !slices.Equal(g, []string{idOmpApp, idOmpElse}) {
		t.Fatalf("scope all discovered %v (the sub-agent %s, temp and headerless %s must not be)", g, idOmpSub, idOmpBad)
	}
	if legacy := find(t, all, idOmpElse); legacy.Title != "Other project" || legacy.Cwd != "/elsewhere" || legacy.CLIVersion != "" {
		t.Fatalf("legacy (no title slot) session = %+v", legacy)
	}
	if none, _ := Discover(Options{OmpSessionsDir: filepath.Join(omp, "missing"), Window: time.Hour, Scope: ScopeAll}, now); len(none) != 0 {
		t.Fatalf("a missing omp directory listed %v", ids(none))
	}
}

// The transcript is the active branch only: from the leaf the last entry
// names (activeLeafId on an entry written off the branch) back to the root,
// skipping the abandoned reply on the other branch, the synthetic
// auto-continue, thinking, images and state entries; text is redacted.
func TestReadTranscriptOmpFollowsTheActiveBranch(t *testing.T) {
	now := time.Now()
	all, err := Discover(Options{OmpSessionsDir: ompFixtures(t, now), Window: 24 * time.Hour, Scope: ScopeAll}, now)
	if err != nil {
		t.Fatal(err)
	}
	s := find(t, all, idOmpApp)
	page, err := ReadTranscript(s, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(summary(page.Entries), "\n")
	want := strings.Join([]string{
		"user/text:Fix the login redirect",
		"assistant/text:Looking at auth.go.",
		"assistant/tool:read",
		"user/tool_result:package auth; MY_API_KEY=***",
		"user/text:Try the middleware instead",
		"assistant/text:Done: redirect fixed.",
		"user/tool:bash",
		"user/tool_result:FAIL\n(exit 1)",
	}, "\n")
	if got != want {
		t.Fatalf("omp transcript:\n%s\nwant:\n%s", got, want)
	}
	if page.HasMore || page.Size == 0 {
		t.Fatalf("page = %+v", page)
	}
	for _, leak := range []string{"Abandoned", "private reasoning", "auto-continue", "abcdef123456"} {
		if strings.Contains(got, leak) {
			t.Fatalf("%q leaked into the transcript", leak)
		}
	}
	// Small pages chain through the branch and together give the same
	// transcript.
	var pages [][]Entry
	before := int64(-1)
	for range 20 {
		p, err := ReadTranscript(s, before, 1)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, p.Entries)
		if !p.HasMore {
			break
		}
		before = p.Before
	}
	var chained []Entry
	for i := len(pages) - 1; i >= 0; i-- {
		chained = append(chained, pages[i]...)
	}
	if g := strings.Join(summary(chained), "\n"); g != want {
		t.Fatalf("paged transcript (%d pages):\n%s\nwant:\n%s", len(pages), g, want)
	}
}

// A long linear branch pages backwards exactly once, and a cleared leaf
// (activeLeafId null on the last entry) shows nothing.
func TestReadTranscriptOmpPaginatesAndHonoursAClearedLeaf(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "2026_x.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"sess-omp-1","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n")
	parent := "null"
	for i := range 250 {
		id := fmt.Sprintf("e%07d", i)
		fmt.Fprintf(&b, `{"type":"message","id":%q,"parentId":%s,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"msg %03d"}}`+"\n", id, parent, i)
		// An abandoned sibling after every entry.
		fmt.Fprintf(&b, `{"type":"message","id":"x%07d","parentId":%s,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"off %03d"}}`+"\n", i, parent, i)
		parent = fmt.Sprintf("%q", id)
	}
	fmt.Fprintf(&b, `{"type":"label","id":"lab00001","parentId":"x0000249","timestamp":"2026-10-15T09:00:02Z","activeLeafId":"e0000249"}`+"\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Session{ID: "sess-omp-1", Backend: BackendOmp, Path: path}
	var seen []string
	var pages int
	before := int64(-1)
	for range 10 {
		p, err := ReadTranscript(s, before, 100)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for i := len(p.Entries) - 1; i >= 0; i-- {
			seen = append(seen, p.Entries[i].Text)
		}
		if !p.HasMore {
			break
		}
		before = p.Before
	}
	slices.Reverse(seen)
	if pages != 3 || len(seen) != 250 || seen[0] != "msg 000" || seen[249] != "msg 249" ||
		slices.ContainsFunc(seen, func(t string) bool { return strings.HasPrefix(t, "off") }) {
		t.Fatalf("%d pages, %d entries: first %q last %q", pages, len(seen), seen[0], seen[len(seen)-1])
	}

	cleared := filepath.Join(dir, "2026_y.jsonl")
	body := b.String() + `{"type":"custom","id":"cus00001","parentId":null,"timestamp":"2026-10-15T09:00:03Z","activeLeafId":null}` + "\n"
	if err := os.WriteFile(cleared, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadTranscript(Session{ID: "sess-omp-2", Backend: BackendOmp, Path: cleared}, -1, 0)
	if err != nil || len(p.Entries) != 0 || p.HasMore {
		t.Fatalf("cleared leaf: %d entries, more=%v, err %v", len(p.Entries), p.HasMore, err)
	}
}

// readOmpPages reads every page of s's transcript, oldest entry first.
func readOmpPages(t *testing.T, s Session, limit int) (texts []string, pages int) {
	t.Helper()
	before := int64(-1)
	for range 20 {
		p, err := ReadTranscript(s, before, limit)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for i := len(p.Entries) - 1; i >= 0; i-- {
			texts = append(texts, p.Entries[i].Text)
		}
		if !p.HasMore {
			break
		}
		before = p.Before
	}
	slices.Reverse(texts)
	return texts, pages
}

// A leaf the last entry captured that no longer exists (rolled back or
// rewritten away) falls back to the newest entry that selects itself on
// replay — not the newest entry — as omp does (session-entries.ts
// resolveSessionLeafId / lastSelfSelectedLeafId).
func TestReadTranscriptOmpDanglingLeafFallsBackToNewestSelfSelectedEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2026_d.jsonl")
	body := strings.Join([]string{
		`{"type":"session","version":3,"id":"sess-d","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}`,
		`{"type":"message","id":"e1","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"first"}}`,
		`{"type":"message","id":"e2","parentId":"e1","timestamp":"2026-10-15T09:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"second"}]}}`,
		`{"type":"message","id":"x1","parentId":"e1","timestamp":"2026-10-15T09:00:03Z","activeLeafId":"e2","message":{"role":"user","content":"routed off the branch"}}`,
		`{"type":"model_usage","id":"u1","parentId":"e2","timestamp":"2026-10-15T09:00:04Z","activeLeafId":"rolled-back"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, pages := readOmpPages(t, Session{ID: "sess-d", Backend: BackendOmp, Path: path}, 100)
	if !slices.Equal(got, []string{"first", "second"}) || pages != 1 {
		t.Fatalf("dangling leaf: %d pages %q, want [first second]", pages, got)
	}
}

// Pages continue past more than the old 16 MiB scan bound of other-branch
// lines between two entries of the active branch.
func TestReadTranscriptOmpPagesPastALongRunOfOtherBranchLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2026_g.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"sess-g","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n")
	b.WriteString(`{"type":"message","id":"a1","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"first"}}` + "\n")
	filler := strings.Repeat("z", 256*1024)
	for i := 0; i*len(filler) < 2*pageScanBytes+4*1024*1024; i++ {
		fmt.Fprintf(&b, `{"type":"message","id":"y%06d","parentId":"a1","timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"%s"}}`+"\n", i, filler)
	}
	b.WriteString(`{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-10-15T09:00:02Z","message":{"role":"user","content":"second"}}` + "\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got, pages := readOmpPages(t, Session{ID: "sess-g", Backend: BackendOmp, Path: path}, 100)
	if !slices.Equal(got, []string{"first", "second"}) || pages != 2 {
		t.Fatalf("long gap: %d pages %q, want 2 pages [first second]", pages, got)
	}
}

func TestOmpEntriesTolerateMalformedAndUnknownRecords(t *testing.T) {
	for _, r := range []ompRecord{
		{Type: "message"},
		{Type: "message", Message: []byte(`{"role":"user","content":42}`)},
		{Type: "message", Message: []byte(`{"role":"developer","content":"x"}`)},
		{Type: "message", Message: []byte(`{"role":"assistant","content":[{"type":"image"},{"type":"thinking","thinking":"t"}]}`)},
		{Type: "compaction"}, {Type: "future_entry", Message: []byte(`{"role":"user","content":"x"}`)},
	} {
		if es := ompEntries(r); len(es) != 0 {
			t.Fatalf("%+v yielded %v", r, es)
		}
	}
}

// The sessions directory resolves as omp resolves it (packages/utils/src/
// dirs.ts): default, profile, relocated agent dir, config dir name, XDG.
func TestOmpSessionsDirFollowsOmpsResolution(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(xdg, "omp", "profiles", "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	emptyXDG := t.TempDir()
	cases := []struct {
		name string
		env  map[string]string
		goos string
		want string
	}{
		{"default", nil, "linux", filepath.Join(home, ".omp", "agent", "sessions")},
		{"profile", map[string]string{"OMP_PROFILE": "work"}, "linux", filepath.Join(home, ".omp", "profiles", "work", "agent", "sessions")},
		{"legacy profile var", map[string]string{"PI_PROFILE": "work"}, "linux", filepath.Join(home, ".omp", "profiles", "work", "agent", "sessions")},
		{"empty OMP_PROFILE wins over PI_PROFILE", map[string]string{"OMP_PROFILE": "", "PI_PROFILE": "work"}, "linux", filepath.Join(home, ".omp", "agent", "sessions")},
		{"invalid profile", map[string]string{"OMP_PROFILE": "../x"}, "linux", filepath.Join(home, ".omp", "agent", "sessions")},
		{"agent dir", map[string]string{"PI_CODING_AGENT_DIR": filepath.Join(home, "custom")}, "linux", filepath.Join(home, "custom", "sessions")},
		{"agent dir ignored under a profile", map[string]string{"OMP_PROFILE": "work", "PI_CODING_AGENT_DIR": filepath.Join(home, "custom")}, "linux", filepath.Join(home, ".omp", "profiles", "work", "agent", "sessions")},
		{"config dir name", map[string]string{"PI_CONFIG_DIR": ".pi"}, "linux", filepath.Join(home, ".pi", "agent", "sessions")},
		{"xdg", map[string]string{"XDG_DATA_HOME": xdg}, "linux", filepath.Join(xdg, "omp", "sessions")},
		{"xdg profile", map[string]string{"XDG_DATA_HOME": xdg, "OMP_PROFILE": "work"}, "darwin", filepath.Join(xdg, "omp", "profiles", "work", "sessions")},
		{"xdg not migrated", map[string]string{"XDG_DATA_HOME": emptyXDG}, "linux", filepath.Join(home, ".omp", "agent", "sessions")},
		{"xdg not on windows", map[string]string{"XDG_DATA_HOME": xdg}, "windows", filepath.Join(home, ".omp", "agent", "sessions")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lookup := func(k string) (string, bool) { v, ok := c.env[k]; return v, ok }
			if got := ompSessionsDir(lookup, home, c.goos); got != c.want {
				t.Fatalf("sessions dir = %q, want %q", got, c.want)
			}
		})
	}
}

// An omp process is recognised however it runs, and holding the session's
// ownership lease ties it to the session for certain.
func TestOmpLiveness(t *testing.T) {
	for _, p := range []Process{
		{Name: "omp", Args: []string{"/home/u/.local/bin/omp"}},
		{Name: "bun", Args: []string{"bun", "/home/u/.bun/install/global/node_modules/@oh-my-pi/pi-coding-agent/src/cli.ts"}},
		{Name: "omp.exe", Args: []string{`C:\omp\omp.exe`}},
	} {
		if got := ProcessBackend(p); got != BackendOmp {
			t.Fatalf("ProcessBackend(%v) = %q, want omp", p.Args, got)
		}
	}
	now := time.Now()
	s := Session{ID: idOmpApp, Backend: BackendOmp, Cwd: "/work/app", Path: "/nonexistent/s.jsonl", UpdatedAt: now.Add(-time.Hour)}
	lease := Process{PID: 21, Name: "omp", Args: []string{"omp"}, Cwd: "/elsewhere",
		Files: []string{"/home/u/.omp/run/session-owners/" + idOmpApp + ".lock"}}
	if l := CheckLiveness(s, []Process{lease}, nil, now); !l.Running || !l.Certain || l.PID != 21 || !strings.Contains(l.Reason, "ownership lease") {
		t.Fatalf("lease liveness = %+v", l)
	}
	other := lease
	other.Files = []string{"/home/u/.omp/run/session-owners/another-session-id.lock"}
	claude := Process{PID: 22, Name: "claude", Args: []string{"claude"}, Cwd: "/work/app"}
	if l := CheckLiveness(s, []Process{other, claude}, nil, now); l.Running {
		t.Fatalf("an omp process of another session and a claude process kept it running: %+v", l)
	}
}

// Upstream pi (`@mariozechner/pi-coding-agent`, now
// `@earendil-works/pi-coding-agent`) is the CLI omp forked, with its own
// session layout: it is not omp. Only omp's process title or its own
// package (@oh-my-pi/pi-coding-agent, either path separator) is.
func TestUpstreamPiIsNotOmp(t *testing.T) {
	for _, args := range [][]string{
		{"node", "/usr/lib/node_modules/@mariozechner/pi-coding-agent/dist/cli.js"},
		{"node", "/usr/lib/node_modules/@earendil-works/pi-coding-agent/dist/cli.js"},
		{"bun", "/home/u/src/pi-coding-agent/src/cli.ts"},
		{"pi"},
	} {
		if got := ProcessBackend(Process{Name: filepath.Base(args[0]), Args: args}); got == BackendOmp {
			t.Errorf("ProcessBackend(%v) = %q, want not omp", args, got)
		}
	}
	win := Process{Name: "bun.exe", Args: []string{"bun", `C:\Users\u\.bun\install\global\node_modules\@oh-my-pi\pi-coding-agent\src\cli.ts`}}
	if got := ProcessBackend(win); got != BackendOmp {
		t.Errorf("ProcessBackend(%v) = %q, want omp", win.Args, got)
	}
}

// shrinkOmpScan lowers the omp page and scan bounds for one test, so the
// large-file cases run on a few hundred KiB instead of 150 MiB. Never call
// it from a parallel test.
func shrinkOmpScan(t *testing.T, page, max int64) {
	t.Helper()
	oldPage, oldMax := ompPageBytes, ompMaxScanBytes
	ompPageBytes, ompMaxScanBytes = page, max
	t.Cleanup(func() { ompPageBytes, ompMaxScanBytes = oldPage, oldMax })
}

// A session longer than the scan bound whose last entry carries a dangling
// activeLeafId (its target was rolled back): omp resumes on the newest
// self-selecting entry (session-entries.ts resolveSessionLeafId), the
// entry right before it. The scan stops at ompMaxScanBytes before reaching
// the file's start, yet the page still shows that branch, and says older
// history is not shown.
func TestOmpDanglingLeafInLargeFile(t *testing.T) {
	shrinkOmpScan(t, 64*1024, 4*64*1024)
	path := filepath.Join(t.TempDir(), "2026-01-01T00-00-00-000Z_019c625b-b900-7000-8000-000000000009.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"019c625b-b900-7000-8000-000000000009","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/p"}` + "\n")
	pad := strings.Repeat("x", 4*1024)
	parent := "null"
	for i := 0; int64(i*len(pad)) < 4*ompMaxScanBytes; i++ {
		fmt.Fprintf(&b, `{"type":"message","id":"b%d","parentId":%s,"timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"toolResult","content":[{"type":"text","text":"%s"}]}}`+"\n", i, parent, pad)
		parent = fmt.Sprintf(`"b%d"`, i)
	}
	fmt.Fprintf(&b, `{"type":"message","id":"last","parentId":%s,"timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"final answer"}]}}`+"\n", parent)
	b.WriteString(`{"type":"usage","id":"u1","parentId":"gone","timestamp":"2026-01-01T00:00:03.000Z","activeLeafId":"gone"}` + "\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) == 0 || p.Entries[len(p.Entries)-1].Text != "final answer" {
		t.Fatalf("page = %d entries, HasMore=%v, Before=%d; want the branch ending in \"final answer\"", len(p.Entries), p.HasMore, p.Before)
	}
	if !p.Truncated {
		t.Fatalf("a page whose leaf was resolved from a cut scan is not marked truncated: %+v", p)
	}

	// The same file read in full (the real bounds) is not truncated. The
	// cache does not key on the bounds, so touch the file first.
	ompPageBytes, ompMaxScanBytes = pageScanBytes, 16*pageScanBytes
	touched := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, touched, touched); err != nil {
		t.Fatal(err)
	}
	if p, err = ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 10); err != nil || p.Truncated ||
		len(p.Entries) == 0 || p.Entries[len(p.Entries)-1].Text != "final answer" {
		t.Fatalf("full read: %+v, %v", p, err)
	}
}

// A gap of other-branch lines longer than the scan bound ends the page
// (no more pages), and the page says older history is not shown.
func TestOmpScanCapMarksThePageTruncated(t *testing.T) {
	shrinkOmpScan(t, 64*1024, 2*64*1024)
	path := filepath.Join(t.TempDir(), "2026_cap.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"sess-c","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n")
	b.WriteString(`{"type":"message","id":"a1","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"first"}}` + "\n")
	filler := strings.Repeat("z", 4*1024)
	for i := 0; int64(i*len(filler)) < 2*ompMaxScanBytes; i++ {
		fmt.Fprintf(&b, `{"type":"message","id":"y%06d","parentId":"a1","timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"%s"}}`+"\n", i, filler)
	}
	b.WriteString(`{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-10-15T09:00:02Z","message":{"role":"user","content":"second"}}` + "\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 1 || p.Entries[0].Text != "second" || p.HasMore || !p.Truncated {
		t.Fatalf("page = %+v; want [second], no more pages, truncated", p)
	}
}

// Re-reading an unchanged omp transcript serves the computed page from the
// cache (keyed by path, size and modification time); a change to the file
// invalidates it, and the cache keeps a bounded number of files.
func TestOmpTranscriptPagesAreCachedUntilTheFileChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "2026_cache.jsonl")
	write := func(text string, mod time.Time) {
		t.Helper()
		body := `{"type":"session","version":3,"id":"sess-k","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n" +
			`{"type":"message","id":"a1","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"` + text + `"}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	const mark = " (changed by the caller)"
	read := func() string {
		t.Helper()
		p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 10)
		if err != nil || len(p.Entries) != 1 {
			t.Fatalf("page = %+v, %v", p, err)
		}
		got := p.Entries[0].Text
		p.Entries[0].Text += mark // must not reach the cache
		return got
	}
	mod := time.Now().Add(-time.Hour).Truncate(time.Second)
	write("one", mod)
	if got := read(); got != "one" {
		t.Fatalf("first read = %q", got)
	}
	// Same size, same mtime: the cached page is served (the file is not
	// read again, so the new text is not seen).
	write("two", mod)
	if got := read(); got != "one" {
		t.Fatalf("unchanged size and mtime: read = %q, want the cached \"one\"", got)
	}
	// A new mtime invalidates the file's pages.
	write("two", mod.Add(time.Second))
	if got := read(); got != "two" {
		t.Fatalf("after a change: read = %q, want \"two\"", got)
	}
	// A new size alone invalidates them too: a file omp rewrote within one
	// mtime tick (coarse timestamps). An older page, whose key does not
	// move with the size the way the newest page's does, is read again.
	header := `{"type":"session","version":3,"id":"sess-k","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n"
	first := func(text string) string {
		return `{"type":"message","id":"a1","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"` + text + `"}}` + "\n"
	}
	rewrite := func(text, tail string) {
		t.Helper()
		body := header + first(text) +
			`{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-10-15T09:00:02Z","message":{"role":"user","content":"` + tail + `"}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	before := int64(len(header) + len(first("one")))
	older := func() string {
		t.Helper()
		p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, before, 10)
		if err != nil || len(p.Entries) != 1 {
			t.Fatalf("older page = %+v, %v", p, err)
		}
		return p.Entries[0].Text
	}
	rewrite("one", "x")
	if got := older(); got != "one" {
		t.Fatalf("older page = %q, want \"one\"", got)
	}
	rewrite("uno", "a longer tail")
	if got := older(); got != "uno" {
		t.Fatalf("same mtime, new size: older page = %q, want \"uno\"", got)
	}

	for i := range ompCacheFiles + 3 {
		other := filepath.Join(dir, fmt.Sprintf("2026_%d.jsonl", i))
		if err := os.WriteFile(other, []byte(`{"type":"session","version":3,"id":"s","timestamp":"2026-10-15T09:00:00Z"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTranscript(Session{Backend: BackendOmp, Path: other}, -1, 10); err != nil {
			t.Fatal(err)
		}
	}
	ompPages.mu.Lock()
	n := len(ompPages.files)
	ompPages.mu.Unlock()
	if n > ompCacheFiles {
		t.Fatalf("cache holds %d files, want at most %d", n, ompCacheFiles)
	}
}

// The newest page takes the branch's leaf however far back the scan found
// it: trailing off-branch records (usage entries carrying activeLeafId)
// longer than one page do not leave the first page empty.
func TestOmpNewestPageTakesALeafPastThePageBound(t *testing.T) {
	shrinkOmpScan(t, 64*1024, 16*64*1024)
	path := filepath.Join(t.TempDir(), "2026_far_leaf.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"sess-f","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n")
	b.WriteString(`{"type":"message","id":"a","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"question"}}` + "\n")
	b.WriteString(`{"type":"message","id":"last","parentId":"a","timestamp":"2026-10-15T09:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"final answer"}]}}` + "\n")
	filler := strings.Repeat("u", 4*1024)
	for i := range 30 {
		fmt.Fprintf(&b, `{"type":"usage","id":"u%03d","activeLeafId":"last","note":"%s"}`+"\n", i, filler)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) == 0 || p.Entries[len(p.Entries)-1].Text != "final answer" {
		t.Fatalf("newest page = %d entries, HasMore=%v, Before=%d; want the branch ending in \"final answer\"", len(p.Entries), p.HasMore, p.Before)
	}
}

// A branch entry whose line cannot be read (over maxRecordBytes, which the
// backwards reader skips, or not decodable) hides everything older than it;
// the page says so instead of presenting itself as the whole session.
func TestOmpUnreadableBranchEntryMarksThePageTruncated(t *testing.T) {
	for name, middle := range map[string]string{
		"oversized": `{"type":"message","id":"b","parentId":"a","timestamp":"2026-10-15T09:00:02Z","message":{"role":"user","content":"` +
			strings.Repeat("i", 2*maxRecordBytes) + `"}}`,
		"undecodable": `{"type":"message","id":"b","parentId":"a","timestamp":20261015,"message":{"role":"user","content":"x"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "2026_"+name+".jsonl")
			body := `{"type":"session","version":3,"id":"sess-o","timestamp":"2026-10-15T09:00:00Z","cwd":"/w"}` + "\n" +
				`{"type":"message","id":"a","parentId":null,"timestamp":"2026-10-15T09:00:01Z","message":{"role":"user","content":"first"}}` + "\n" +
				middle + "\n" +
				`{"type":"message","id":"c","parentId":"b","timestamp":"2026-10-15T09:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"last"}]}}` + "\n"
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			p, err := ReadTranscript(Session{Backend: BackendOmp, Path: path}, -1, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Entries) != 1 || p.Entries[0].Text != "last" || p.HasMore || !p.Truncated {
				t.Fatalf("page = %+v; want [last], no more pages, truncated", p)
			}
		})
	}
}
