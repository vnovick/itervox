package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/extsessions"
	"github.com/vnovick/itervox/internal/server"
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

	// Stop presses Esc once and does not wait for omp to exit: Esc only
	// interrupts the running turn.
	start := time.Now()
	code, res, body := r.stopSession(ompHandSessionID, "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "interrupted", res.Outcome)
	assert.Less(t, time.Since(start), defaultStopWait, "Stop does not wait for omp to quit")
	waitFileContains(t, in, "run the tests\r\x1b")
	got, err := os.ReadFile(in)
	require.NoError(t, err)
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
