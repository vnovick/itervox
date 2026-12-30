//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/server"
)

// runTaskCLI runs `itervox task` against d.
func runTaskCLI(t *testing.T, d *fakeDaemon, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := taskCommand(t.Context(), append([]string{"--url", d.srv.URL}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestTaskCLIFlags (#251): `itervox task "<title>"` posts the task to the
// daemon with every flag mapped onto the request (instructions inline or
// from @file, profile, backend, playbook, base, --tracker as where, --start,
// --template with repeated --var), prints the created identifier, refuses
// bad usage with exit 2 before any request, reports a daemon refusal with
// exit 1, and lists templates with --templates.
func TestTaskCLIFlags(t *testing.T) {
	var d *fakeDaemon
	d = newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/task-templates":
			writeJSONBody(w, server.TaskTemplatesResponse{LocalTasks: true, Templates: []server.TaskTemplateRow{
				{Name: "upgrade", Title: "Upgrade {{package}}", Vars: []string{"package"}}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req server.TaskCreateRequest // the recorder already read the body
			calls := d.recorded()
			_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &req)
			if req.Title == "refuse me" {
				w.WriteHeader(http.StatusConflict)
				writeJSONBody(w, map[string]any{"error": map[string]string{"code": "local_tasks_unavailable", "message": "this project's tracker cannot hold local tasks"}})
				return
			}
			w.WriteHeader(http.StatusCreated)
			writeJSONBody(w, server.TaskCreateResult{Identifier: "TASK-7", Title: req.Title, State: "Todo",
				Local: req.Where != server.TaskWhereTracker, Started: req.Start})
		default:
			http.NotFound(w, r)
		}
	})
	instrFile := filepath.Join(t.TempDir(), "instructions.md")
	require.NoError(t, os.WriteFile(instrFile, []byte("Run `make test`.\n"), 0o644))

	code, out, errOut := runTaskCLI(t, d, "Upgrade lodash", "--instructions", "@"+instrFile, "--profile", "implementer",
		"--backend", "codex", "--playbook", "dependency-upgrade", "--base", "release/2.x", "--start")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Created TASK-7 (a local task) in Todo: Upgrade lodash")
	assert.Contains(t, out, "Dispatch requested")
	calls := d.recorded()
	require.Len(t, calls, 1)
	assert.Equal(t, "Bearer "+clientTestToken, calls[0].auth)
	var got server.TaskCreateRequest
	require.NoError(t, json.Unmarshal([]byte(calls[0].body), &got))
	assert.Equal(t, server.TaskCreateRequest{Title: "Upgrade lodash", Instructions: "Run `make test`.\n", Profile: "implementer",
		Backend: "codex", Playbook: "dependency-upgrade", BaseBranch: "release/2.x", Where: server.TaskWhereLocal, Start: true}, got)

	// --tracker, inline instructions, flags after the title.
	code, out, _ = runTaskCLI(t, d, "--tracker", "Add parser tests", "--instructions", "Cover the error paths.")
	require.Equal(t, 0, code)
	assert.Contains(t, out, "(a tracker issue)")
	assert.Contains(t, out, "next poll")
	calls = d.recorded()
	got = server.TaskCreateRequest{}
	require.NoError(t, json.Unmarshal([]byte(calls[len(calls)-1].body), &got))
	assert.Equal(t, server.TaskCreateRequest{Title: "Add parser tests", Instructions: "Cover the error paths.", Where: server.TaskWhereTracker}, got)

	// --template with vars, no title.
	code, _, _ = runTaskCLI(t, d, "--template", "upgrade", "--var", "package=lodash", "--var", "version=4.17.21")
	require.Equal(t, 0, code)
	calls = d.recorded()
	got = server.TaskCreateRequest{}
	require.NoError(t, json.Unmarshal([]byte(calls[len(calls)-1].body), &got))
	assert.Equal(t, "upgrade", got.Template)
	assert.Equal(t, map[string]string{"package": "lodash", "version": "4.17.21"}, got.Vars)
	assert.Empty(t, got.Title)

	// Usage errors: exit 2 and no request.
	n := len(d.recorded())
	for _, args := range [][]string{
		{},                                 // no title, no template
		{"a", "b"},                         // unquoted title
		{"x", "--var", "k=v"},              // --var without --template
		{"--template", "t", "--var", "kv"}, // not key=value
		{"x", "--instructions", "@" + filepath.Join(t.TempDir(), "missing.md")},
		{"x", "--no-such-flag"},
	} {
		code, _, errOut := runTaskCLI(t, d, args...)
		assert.Equal(t, 2, code, "%v: %s", args, errOut)
	}
	assert.Len(t, d.recorded(), n, "bad usage sends nothing")

	// A refusal is exit 1 with the daemon's message.
	code, _, errOut = runTaskCLI(t, d, "refuse me")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "cannot hold local tasks")

	// --templates lists them.
	code, out, _ = runTaskCLI(t, d, "--templates")
	require.Equal(t, 0, code)
	assert.Contains(t, out, "upgrade — Upgrade {{package}} (vars: package)")
}

// TestTaskCLIPlansFirstAndAttachesFiles: --plan asks for "Create and plan"
// and prints where to answer the planner; --attach uploads each file before
// the task and sends their ids; with no --start, --plan or --no-plan the
// daemon's setting and the template decide; --no-plan wins without asking.
func TestTaskCLIPlansFirstAndAttachesFiles(t *testing.T) {
	planFirst := false
	var d *fakeDaemon
	d = newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/task-templates":
			writeJSONBody(w, server.TaskTemplatesResponse{LocalTasks: true, Planner: true, PlanFirst: planFirst,
				Templates: []server.TaskTemplateRow{{Name: "fix", Title: "Fix {{what}}", Plan: true, Vars: []string{"what"}}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/attachments":
			w.WriteHeader(http.StatusCreated)
			writeJSONBody(w, map[string]any{"id": "0123456789abcdef", "name": r.URL.Query().Get("name"), "type": "image/png", "size": 3})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req server.TaskCreateRequest
			calls := d.recorded()
			_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &req)
			w.WriteHeader(http.StatusCreated)
			res := server.TaskCreateResult{Identifier: "TASK-8", Title: req.Title, State: "Todo", Local: true,
				Attachments: len(req.Attachments), Planning: req.Plan && req.Title != "no draft"}
			if req.Plan && req.Title == "no draft" {
				res.PlanError = "the daemon is shutting down"
			}
			writeJSONBody(w, res)
		default:
			http.NotFound(w, r)
		}
	})
	lastTask := func() server.TaskCreateRequest {
		var got server.TaskCreateRequest
		calls := d.recorded()
		require.NoError(t, json.Unmarshal([]byte(calls[len(calls)-1].body), &got))
		return got
	}
	shot := filepath.Join(t.TempDir(), "shot.png")
	require.NoError(t, os.WriteFile(shot, []byte("PNG"), 0o644))

	code, out, errOut := runTaskCLI(t, d, "Fix totals", "--plan", "--attach", shot)
	require.Equal(t, 0, code, errOut)
	calls := d.recorded()
	require.Len(t, calls, 2, "the upload, then the task; --plan asks nothing first")
	assert.Equal(t, "/api/v1/attachments", calls[0].path)
	assert.Equal(t, "PNG", calls[0].body)
	got := lastTask()
	assert.True(t, got.Plan)
	assert.Equal(t, []string{"0123456789abcdef"}, got.Attachments)
	assert.Contains(t, out, "Attached 1 file(s).")
	assert.Contains(t, out, "Planning: it waits for its plan.")

	code, out, _ = runTaskCLI(t, d, "no draft", "--plan")
	require.Equal(t, 0, code)
	assert.Contains(t, out, "drafting did not start: the daemon is shutting down")

	code, _, _ = runTaskCLI(t, d, "--template", "fix", "--var", "what=totals")
	require.Equal(t, 0, code)
	assert.True(t, lastTask().Plan, "the template plans first")
	code, _, _ = runTaskCLI(t, d, "Plain task")
	require.Equal(t, 0, code)
	assert.False(t, lastTask().Plan)
	planFirst = true
	code, _, _ = runTaskCLI(t, d, "Plain task")
	require.Equal(t, 0, code)
	assert.True(t, lastTask().Plan, "agent.new_task_plan_first")
	n := len(d.recorded())
	code, _, _ = runTaskCLI(t, d, "Plain task", "--no-plan")
	require.Equal(t, 0, code)
	assert.False(t, lastTask().Plan)
	assert.Len(t, d.recorded(), n+1, "--no-plan asks the daemon nothing first")

	for _, args := range [][]string{{"x", "--start", "--plan"}, {"x", "--plan", "--no-plan"}} {
		code, _, errOut := runTaskCLI(t, d, args...)
		assert.Equal(t, 2, code, "%v: %s", args, errOut)
	}
	code, _, errOut = runTaskCLI(t, d, "x", "--plan", "--attach", filepath.Join(t.TempDir(), "missing.png"))
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "attach")
}

// TestTaskCLISaysWhenAStepAfterCreatingFailed: a task created whose
// follow-up write failed (a project board's status) is reported with the
// warning, not as picked up by the next poll.
func TestTaskCLISaysWhenAStepAfterCreatingFailed(t *testing.T) {
	var d *fakeDaemon
	d = newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/task-templates":
			writeJSONBody(w, server.TaskTemplatesResponse{})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req server.TaskCreateRequest // the recorder already read the body
			calls := d.recorded()
			_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &req)
			w.WriteHeader(http.StatusCreated)
			writeJSONBody(w, server.TaskCreateResult{Identifier: "#21", Title: "Add parser tests", Started: req.Start,
				Warning: "#21 exists but its status write failed: board write refused"})
		default:
			http.NotFound(w, r)
		}
	})
	code, out, errOut := runTaskCLI(t, d, "--tracker", "Add parser tests")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Created #21 (a tracker issue): Add parser tests")
	assert.Contains(t, out, "A step after creating it failed: #21 exists but its status write failed: board write refused")
	assert.NotContains(t, out, "picked up by the next poll")

	// With --start, the dispatch line and the warning both show.
	code, out, errOut = runTaskCLI(t, d, "--tracker", "--start", "Add parser tests")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Dispatch requested")
	assert.Contains(t, out, "A step after creating it failed:")
}
