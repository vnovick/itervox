package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/extsessions"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tmuxctl"
)

// A hand-started omp (Oh My Pi) session in a tmux pane, end to end on real
// tmux with a shell stand-in for omp: it is matched to its pane like a
// Claude/Codex session, takes messages through the tmux paste path, and
// Stop presses Esc only (omp's interrupt) and never kills it.

const ompHandSessionID = "22222222-3333-4444-8555-777777777777"

// ompHandStarted writes an omp transcript for a session started by hand in
// the project and runs an `omp` stand-in for it in tmux session "ompw". The
// stand-in puts its terminal in raw mode and records every byte it reads in
// the returned file.
func (r *tmuxRig) ompHandStarted() string {
	r.t.Helper()
	dir := filepath.Join(r.home, "omp-sessions", "--app--")
	require.NoError(r.t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "2026-10-15T09-00-00-000Z_"+ompHandSessionID+".jsonl")
	body := `{"type":"session","version":3,"id":"` + ompHandSessionID + `","timestamp":"2026-10-15T09:00:00.000Z","cwd":"` + r.project + `"}` + "\n" +
		`{"type":"message","id":"e1","parentId":null,"timestamp":"2026-10-15T09:00:01.000Z","message":{"role":"user","content":"hi"}}` + "\n"
	require.NoError(r.t, os.WriteFile(path, []byte(body), 0o644))
	old := time.Now().Add(-time.Hour)
	require.NoError(r.t, os.Chtimes(path, old, old))

	in := filepath.Join(filepath.Dir(r.bin), "out", "omp.in")
	omp := filepath.Join(r.bin, "omp")
	script := "#!/bin/sh\necho ready\nstty raw -echo\ncat > " + shellQuote(in) + "\n"
	require.NoError(r.t, os.WriteFile(omp, []byte(script), 0o755))
	require.NoError(r.t, r.tmux.NewSession(context.Background(), "ompw", r.project, omp))
	return in
}

func waitFileContains(t *testing.T, path, want string) {
	t.Helper()
	var got []byte
	require.Eventually(t, func() bool {
		got, _ = os.ReadFile(path)
		return strings.Contains(string(got), want)
	}, 5*time.Second, 20*time.Millisecond, "%s never contained %q; got %q", path, want, got)
}

func TestOmpSessionInTmuxPaneIsControllable(t *testing.T) {
	r := newTmuxRig(t, "sessions:\n  tmux_control: true\n", true)
	in := r.ompHandStarted()
	row := r.waitRow(ompHandSessionID, func(s server.SessionRow) bool { return s.Controllable })
	assert.Equal(t, extsessions.BackendOmp, row.Backend)
	require.NotNil(t, row.TmuxPane)
	assert.Contains(t, row.TmuxPane.Label, "ompw:")
	r.screenShows(ompHandSessionID, "ready")

	// A message is a paste followed by Enter (omp's tui.input.submit).
	w := r.do(http.MethodPost, "/api/v1/sessions/"+ompHandSessionID+"/message", `{"text":"run the tests"}`)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"delivery":"tmux"`)
	waitFileContains(t, in, "run the tests\r")

	// Force is refused: itervox did not start it.
	code, _, body := r.stopSession(ompHandSessionID, `{"force":true}`)
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "not_owned")

	// Stop presses Esc once and does not wait for omp to exit: Esc may
	// only stop the running turn (omp can spend it on a popup, a draft, a
	// focused sub-agent first), so the outcome is interrupt_sent and the
	// feed says so, never session_stopped.
	start := time.Now()
	code, res, body := r.stopSession(ompHandSessionID, "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "interrupt_sent", res.Outcome)
	require.Eventually(t, func() bool {
		for _, ev := range r.orch.Snapshot().Feed {
			if ev.Identifier == ompHandSessionID && ev.Kind == orchestrator.FeedSessionInterruptSent {
				return ev.Payload.Outcome == "interrupt_sent" && ev.Payload.Backend == extsessions.BackendOmp
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the feed records interrupt_sent")
	for _, ev := range r.orch.Snapshot().Feed {
		assert.False(t, ev.Identifier == ompHandSessionID && ev.Kind == orchestrator.FeedSessionStopped,
			"an Esc to omp is never fed as session_stopped")
	}
	assert.Less(t, time.Since(start), defaultStopWait, "Stop does not wait for omp to quit")
	waitFileContains(t, in, "run the tests\r\x1b")
	// Once: a second Esc changes what omp does (Vim mode, confirmInterrupt),
	// so no further key may follow within the gap a second press would use.
	require.Never(t, func() bool {
		got, _ := os.ReadFile(in)
		return strings.Count(string(got), "\x1b") > 1
	}, claudeInterruptGap+300*time.Millisecond, 20*time.Millisecond, "Stop presses Esc exactly once")
	got, err := os.ReadFile(in)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(got), "\x1b"), "Stop presses Esc exactly once; got %q", got)
	assert.NotContains(t, string(got), "\x03", "Stop never sends Ctrl-C to omp")
	assert.True(t, r.tmuxHas("ompw"), "itervox never kills a tmux session it did not start")
	row = r.waitRow(ompHandSessionID, func(s server.SessionRow) bool { return s.Controllable })
	assert.Equal(t, "running", row.Status)
}

// Without sessions.tmux_control an omp session in a pane is badged with the
// pane but stays read-only.
func TestOmpSessionInTmuxPaneIsReadOnlyWithoutTmuxControl(t *testing.T) {
	r := newTmuxRig(t, "", true)
	r.ompHandStarted()
	row := r.waitRow(ompHandSessionID, func(s server.SessionRow) bool { return s.TmuxPane != nil })
	assert.False(t, row.Controllable)
	w := r.do(http.MethodPost, "/api/v1/sessions/"+ompHandSessionID+"/message", `{"text":"x"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, "not_owned", errorCode(t, w))
	code, _, body := r.stopSession(ompHandSessionID, "")
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "not_controllable")
}

// Two omp sessions of one directory, one pane: A is live (omp holds its
// ownership lease, so liveness is certain), B exited later than A was last
// written and liveness can only guess that the omp in the directory might
// be B's. The pane stays A's — otherwise B's messages and Stop would go to
// A's omp — and B is not matched through A's process at all. Among
// guesses the newest still wins (TestPaneMatchedToSessionByProcessAncestry),
// and a certain session listed later takes a pane over from a guess.
func TestOmpLeaseHolderKeepsItsPane(t *testing.T) {
	cwd := t.TempDir()
	now := time.Now()
	const a, b = "019c625b-b900-7000-8000-00000000000a", "019c625b-b900-7000-8000-00000000000b"
	procs := []extsessions.Process{
		{PID: 50, PPID: 1, Name: "bash", Args: []string{"bash"}, Cwd: cwd},
		{PID: 100, PPID: 50, Name: "omp", Args: []string{"omp"}, Cwd: cwd,
			Files: []string{"/home/u/.omp/run/session-owners/" + a + ".lock"}},
	}
	scanned := func(order ...string) []extsessions.Session {
		updated := map[string]time.Time{a: now.Add(-10 * time.Minute), b: now.Add(-9 * time.Minute)}
		var out []extsessions.Session
		for _, id := range order {
			s := extsessions.Session{ID: id, Backend: extsessions.BackendOmp, Cwd: cwd, Path: "/x/" + id + ".jsonl", UpdatedAt: updated[id]}
			l := extsessions.CheckLiveness(s, procs, nil, now)
			s.Running, s.PID, s.PIDCertain = l.Running, l.PID, l.Certain && l.PID > 0
			out = append(out, s)
		}
		return out
	}
	panes := []tmuxctl.Pane{{ID: "%1", PID: 50, Cwd: cwd, Command: "omp", Session: "w"}}
	for _, order := range [][]string{{a, b}, {b, a}} {
		sessions := scanned(order...)
		require.Equal(t, a, sessions[slices.IndexFunc(sessions, func(s extsessions.Session) bool { return s.PIDCertain })].ID,
			"only A's liveness is certain")
		matchSessionPanes(sessions, procs, panes)
		for _, s := range sessions {
			if s.ID == a {
				assert.Equal(t, "%1", s.TmuxPane.ID, "the lease holder keeps its pane (order %v)", order)
			} else {
				assert.Empty(t, s.TmuxPane.ID, "a guessed session never takes the lease holder's pane (order %v)", order)
			}
		}
	}

	// The lease holder reaches no pane itself (its recorded directory is not
	// the pane's: the lease ties it to the process whatever the cwd), while
	// B's guess comes from the process's directory. B still is not matched
	// through A's process: it would send B's messages and Stop to A's omp.
	elsewhere := t.TempDir()
	sessions := []extsessions.Session{
		{ID: a, Backend: extsessions.BackendOmp, Cwd: elsewhere, PID: 100, PIDCertain: true, UpdatedAt: now.Add(-10 * time.Minute)},
		{ID: b, Backend: extsessions.BackendOmp, Cwd: cwd, PID: 100, UpdatedAt: now.Add(-9 * time.Minute)},
	}
	matchSessionPanes(sessions, procs, panes)
	assert.Empty(t, sessions[0].TmuxPane.ID, "A's directory is not the pane's")
	assert.Empty(t, sessions[1].TmuxPane.ID, "a guess never matches through a process another session certainly owns")

	// A guess through a process no session certainly owns (a second omp in
	// the same pane) is matched, but a certain session listed later takes
	// the pane over.
	procs = append(procs, extsessions.Process{PID: 101, PPID: 50, Name: "omp", Args: []string{"omp"}, Cwd: cwd})
	sessions = []extsessions.Session{
		{ID: b, Backend: extsessions.BackendOmp, Cwd: cwd, PID: 101, UpdatedAt: now},
		{ID: a, Backend: extsessions.BackendOmp, Cwd: cwd, PID: 100, PIDCertain: true, UpdatedAt: now.Add(-time.Hour)},
	}
	matchSessionPanes(sessions, procs, panes)
	assert.Empty(t, sessions[0].TmuxPane.ID, "the newer guess loses the pane to the certain session")
	assert.Equal(t, "%1", sessions[1].TmuxPane.ID)
}
