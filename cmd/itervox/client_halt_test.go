//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/orchestrator"
)

// TestClientHaltStopsEveryAgent (#375): `itervox halt` posts the reason to
// POST /api/v1/halt and names the agents the daemon stopped; with none
// running it says so. It takes no issue and no --for.
func TestClientHaltStopsEveryAgent(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONBody(w, map[string]any{"dispatchPaused": map[string]any{
			"active": true, "halt": true, "reason": "loop", "stopped": []string{"ENG-1", "ENG-2"},
		}})
	})
	code, out, errOut := runClient(t, t.Context(), d, "halt", "--reason", "loop")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "Halted: stopped ENG-1, ENG-2; nothing starts until itervox resume. Workspaces and branches are kept.\n", out)
	calls := d.recorded()
	require.Len(t, calls, 1)
	assert.Equal(t, "POST", calls[0].method)
	assert.Equal(t, "/api/v1/halt", calls[0].path)
	assert.Equal(t, "Bearer "+clientTestToken, calls[0].auth)
	assert.JSONEq(t, `{"reason":"loop"}`, calls[0].body)

	idle := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONBody(w, map[string]any{"dispatchPaused": map[string]any{"active": true, "halt": true}})
	})
	code, out, errOut = runClient(t, t.Context(), idle, "halt")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "Halted: no agent was running; nothing starts until itervox resume. Workspaces and branches are kept.\n", out)
	require.Len(t, idle.recorded(), 1)
	assert.JSONEq(t, `{}`, idle.recorded()[0].body)

	for _, args := range [][]string{{"halt", "ENG-1"}, {"halt", "--for", "2h"}} {
		refused := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, map[string]any{}) })
		code, _, errOut = runClient(t, t.Context(), refused, args[0], args[1:]...)
		assert.Equal(t, 2, code, "%v is a usage error", args)
		assert.Contains(t, errOut, "usage: itervox halt [--reason r]")
		assert.Empty(t, refused.recorded(), "%v reaches no daemon", args)
	}
}

// TestClientPauseIssueRecordsAReason (#375): `itervox pause <issue>
// --reason r` stops that issue's agent with the reason in the cancel body;
// without --reason the body stays empty, and resume <issue> takes none.
func TestClientPauseIssueRecordsAReason(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, map[string]any{"ok": true}) })
	code, out, errOut := runClient(t, t.Context(), d, "pause", "ENG-1", "--reason", "wrong approach")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "Paused ENG-1; its agent was stopped.\n", out)
	code, _, errOut = runClient(t, t.Context(), d, "pause", "ENG-2")
	require.Equal(t, 0, code, errOut)
	calls := d.recorded()
	require.Len(t, calls, 2)
	assert.Equal(t, "POST", calls[0].method)
	assert.Equal(t, "/api/v1/issues/ENG-1/cancel", calls[0].path)
	assert.JSONEq(t, `{"reason":"wrong approach"}`, calls[0].body)
	assert.Equal(t, "/api/v1/issues/ENG-2/cancel", calls[1].path)
	assert.Empty(t, calls[1].body, "no reason, no body (unchanged)")

	refused := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, map[string]any{}) })
	code, _, errOut = runClient(t, t.Context(), refused, "resume", "ENG-1", "--reason", "x")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "usage: itervox resume <issue>")
	assert.Empty(t, refused.recorded())
}

// TestClientResumeAfterHaltNamesTheStoppedIssues (#375): ending a halt
// does not resume the issues it stopped; resume names the ones the daemon
// says are still paused, and says nothing extra after a plain pause.
func TestClientResumeAfterHaltNamesTheStoppedIssues(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONBody(w, map[string]any{"dispatchPaused": nil, "haltedIssues": []string{"ENG-1", "ENG-2"}})
	})
	code, out, errOut := runClient(t, t.Context(), d, "resume")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "Resumed dispatch; waiting issues start as slots allow.\n"+
		"The issues the halt stopped stay paused: ENG-1, ENG-2. Resume each with itervox resume <issue>.\n", out)
	calls := d.recorded()
	require.Len(t, calls, 1, "one call: the hint comes with the resume answer")
	assert.Equal(t, "/api/v1/dispatch/resume", calls[0].path)

	plain := newFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONBody(w, map[string]any{"dispatchPaused": nil})
	})
	code, out, errOut = runClient(t, t.Context(), plain, "resume")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "Resumed dispatch; waiting issues start as slots allow.\n", out)
}

// TestStatusReadsTheHaltFromTheLogsDir (#375): `itervox status --json`
// shows a daemon's halt from the file the daemon persists, in the shape
// the orchestrator writes it; a plain pause keeps its until, a halt has
// none, and no file or an ended pause shows nothing.
func TestStatusReadsTheHaltFromTheLogsDir(t *testing.T) {
	at := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	write := func(t *testing.T, p orchestrator.DispatchPause) string {
		t.Helper()
		dir := t.TempDir()
		data, err := json.Marshal(struct {
			Version int `json:"version"`
			orchestrator.DispatchPause
		}{1, p})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "dispatch_paused.json"), data, 0o644))
		return dir
	}

	halted := readStatusPause(write(t, orchestrator.DispatchPause{
		Active: true, Halt: true, Reason: "loop", By: "dashboard:tok_1",
		PausedAt: at, Until: at.Add(time.Hour), Stopped: []string{"ENG-1"},
	}))
	require.NotNil(t, halted)
	assert.Equal(t, statusPause{Halt: true, Reason: "loop", By: "dashboard:tok_1", PausedAt: &at, Stopped: []string{"ENG-1"}},
		*halted, "a halt never ends by itself: no until")

	until := at.Add(2 * time.Hour)
	paused := readStatusPause(write(t, orchestrator.DispatchPause{Active: true, Reason: "deploy", PausedAt: at, Until: until}))
	require.NotNil(t, paused)
	assert.Equal(t, statusPause{Reason: "deploy", PausedAt: &at, Until: &until}, *paused)

	assert.Nil(t, readStatusPause(write(t, orchestrator.DispatchPause{})), "an ended pause")
	assert.Nil(t, readStatusPause(t.TempDir()), "no file")
	assert.Nil(t, readStatusPause(""), "no logs dir")

	running, err := json.Marshal(daemonRecord{})
	require.NoError(t, err)
	assert.Contains(t, string(running), `"dispatch_paused":null`, "every object carries every key")
	rec, err := json.Marshal(daemonRecord{DispatchPaused: halted})
	require.NoError(t, err)
	var shown struct {
		DispatchPaused map[string]any `json:"dispatch_paused"`
	}
	require.NoError(t, json.Unmarshal(rec, &shown))
	assert.Equal(t, true, shown.DispatchPaused["halt"])
	assert.Equal(t, "loop", shown.DispatchPaused["reason"])
	assert.Equal(t, []any{"ENG-1"}, shown.DispatchPaused["stopped"])
	_, hasUntil := shown.DispatchPaused["until"]
	assert.False(t, hasUntil)
}
