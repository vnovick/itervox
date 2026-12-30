//go:build unix

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planFixtureJSON is a draft plan as GET .../plan answers it: three open
// questions (one with a recommended option, one answered before, one with
// no options).
const planFixtureJSON = `{"version":1,"identifier":"ENG-1","status":"draft","revision":2,"grounded":true,
"summary":"Retry failed jobs.",
"steps":[{"id":"s1","title":"Add a retry loop","size":"S","files":["jobs/retry.go"]}],
"questions":[{"id":"q1","text":"Fail after?","options":["three tries","five tries"],"recommended":0},
{"id":"q2","text":"Which queue?","options":["main","slow"]},
{"id":"q3","text":"Anything else?"}],
"answers":{"q2":"slow"},
"checks":["go test ./jobs/..."]}`

// planDaemon answers the plan routes: the fixture for GET, and the given
// status and body for every POST.
func planDaemon(t *testing.T, postStatus int, postBody string) *fakeDaemon {
	t.Helper()
	return newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(planFixtureJSON))
			return
		}
		w.WriteHeader(postStatus)
		_, _ = w.Write([]byte(postBody))
	})
}

func runPlanCmd(t *testing.T, d *fakeDaemon, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	full := append([]string{args[0], "--url", d.srv.URL}, args[1:]...)
	code := planCommand(context.Background(), full, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// postedBody is the JSON body of the daemon's only POST.
func postedBody(t *testing.T, d *fakeDaemon) (string, map[string]any) {
	t.Helper()
	var posts []apiCall
	for _, c := range d.recorded() {
		if c.method == http.MethodPost {
			posts = append(posts, c)
		}
	}
	require.Len(t, posts, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(posts[0].body), &body))
	return posts[0].path, body
}

// `itervox plan show` lists the steps, the open questions with their
// options numbered as --answer takes them, and the checks; --json prints
// the API's answer as it returned it.
func TestPlanShowNumbersTheOptionsAndPrintsJSONAsIs(t *testing.T) {
	d := planDaemon(t, http.StatusOK, "{}")
	code, out, errOut := runPlanCmd(t, d, "", "show", "ENG-1")
	require.Equal(t, 0, code, errOut)
	for _, want := range []string{"ENG-1 plan v2: draft", "1. Add a retry loop (S)", "files: jobs/retry.go",
		"q1  Fail after?", "1. three tries (recommended)", "2. five tries", "answered: slow", "Done means:", "go test ./jobs/..."} {
		assert.Contains(t, out, want)
	}
	assert.Equal(t, "GET", d.recorded()[0].method)
	assert.Equal(t, "Bearer "+clientTestToken, d.recorded()[0].auth)

	code, out, _ = runPlanCmd(t, d, "", "show", "--json", "#12")
	require.Equal(t, 0, code)
	assert.Equal(t, strings.TrimSpace(planFixtureJSON), strings.TrimSpace(out), "the API's answer, byte for byte")
	assert.Equal(t, "/api/v1/issues/%2312/plan", d.recorded()[1].path, "a GitHub identifier is escaped")
}

// answer, approve and split send each question's answer as the dashboard
// does: the flags' (an option by number, or own words), else the saved
// answer, else the planner's pick; a question nothing answers is left out.
func TestPlanCommandsSendTheAnswersTheDashboardWould(t *testing.T) {
	d := planDaemon(t, http.StatusAccepted, `{"identifier":"ENG-1","status":"drafting","revision":3}`)
	code, out, errOut := runPlanCmd(t, d, "smaller, please", "answer", "ENG-1", "--answer", "Q1=2", "--other", "q3=keep it small", "--message-file", "-")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Drafting plan v3 for ENG-1")
	path, body := postedBody(t, d)
	assert.Equal(t, "/api/v1/issues/ENG-1/plan/continue", path)
	assert.Equal(t, map[string]any{"q1": "five tries", "q2": "slow", "q3": "keep it small"}, body["answers"])
	assert.Equal(t, "smaller, please", body["message"])

	a := planDaemon(t, http.StatusOK, `{"plan":{"identifier":"ENG-1","status":"approved","revision":2},"queuedAt":"now","movedTo":"In Progress"}`)
	code, out, errOut = runPlanCmd(t, a, "", "approve", "ENG-1")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Approved plan v2 for ENG-1")
	assert.Contains(t, out, "Moved to In Progress")
	path, body = postedBody(t, a)
	assert.Equal(t, "/api/v1/issues/ENG-1/plan/approve", path)
	assert.Equal(t, map[string]any{"q1": "three tries", "q2": "slow"}, body["answers"], "the planner's pick and the saved answer")
	assert.Equal(t, true, body["moveToActive"])

	s := planDaemon(t, http.StatusOK, `{"plan":{"identifier":"ENG-1","status":"split","revision":2,"children":[{"stepId":"s1","identifier":"ENG-9"}]}}`)
	code, out, errOut = runPlanCmd(t, s, "", "split", "ENG-1", "--dispatch=false")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Split ENG-1 into 1 sub-issues:")
	assert.Contains(t, out, "ENG-9  (step s1)")
	_, body = postedBody(t, s)
	assert.Equal(t, false, body["dispatch"])
}

// A refusal prints the daemon's own message and exits 1.
func TestPlanCommandsPrintTheDaemonsRefusal(t *testing.T) {
	d := planDaemon(t, http.StatusConflict, `{"error":{"code":"not_draft","message":"the plan is not a draft"}}`)
	code, _, errOut := runPlanCmd(t, d, "", "approve", "ENG-1")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "the plan is not a draft (409)")
}

// An answer the plan cannot take, a flag the subcommand does not take and a
// missing issue are usage errors (exit 2), and nothing is sent.
func TestPlanCommandsRefuseBadInput(t *testing.T) {
	for name, args := range map[string][]string{
		"option out of range":   {"answer", "ENG-1", "--answer", "Q1=3"},
		"unknown question":      {"approve", "ENG-1", "--answer", "Q9=1"},
		"no options":            {"answer", "ENG-1", "--answer", "q3=1"},
		"answered twice":        {"answer", "ENG-1", "--answer", "q1=1", "--other", "q1=both"},
		"empty own words":       {"answer", "ENG-1", "--other", "q3="},
		"show takes no answers": {"show", "ENG-1", "--answer", "q1=1"},
		"no issue":              {"show"},
		"unknown subcommand":    {"redo", "ENG-1"},
	} {
		t.Run(name, func(t *testing.T) {
			d := planDaemon(t, http.StatusOK, "{}")
			var code int
			var errOut string
			if args[0] == "redo" {
				var out, eo strings.Builder
				code = planCommand(context.Background(), args, strings.NewReader(""), &out, &eo)
				errOut = eo.String()
			} else {
				code, _, errOut = runPlanCmd(t, d, "", args...)
			}
			assert.Equal(t, 2, code, errOut)
			for _, c := range d.recorded() {
				assert.NotEqual(t, http.MethodPost, c.method, "nothing is sent")
			}
		})
	}
	d := planDaemon(t, http.StatusOK, "{}")
	_, _, errOut := runPlanCmd(t, d, "", "answer", "ENG-1", "--answer", "Q1=3")
	assert.Contains(t, errOut, "pick an option from 1 to 2")
	_, _, errOut = runPlanCmd(t, d, "", "approve", "ENG-1", "--answer", "Q9=1")
	assert.Contains(t, errOut, "its questions are q1, q2, q3")
}

// draft sends the guidance note from a file and the attached files' ids.
func TestPlanDraftSendsTheNoteFile(t *testing.T) {
	d := newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/attachments" {
			_, _ = w.Write([]byte(`{"id":"att-1"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"identifier":"ENG-1","status":"drafting","revision":1}`))
	})
	dir := t.TempDir()
	note := filepath.Join(dir, "note.md")
	require.NoError(t, os.WriteFile(note, []byte("Keep the public API."), 0o644))
	shot := filepath.Join(dir, "shot.png")
	require.NoError(t, os.WriteFile(shot, []byte("\x89PNG\r\n\x1a\n"), 0o644))
	code, out, errOut := runPlanCmd(t, d, "", "draft", "ENG-1", "--note-file", note, "--attach", shot)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Drafting plan v1 for ENG-1")
	var draft apiCall
	for _, c := range d.recorded() {
		if c.path == "/api/v1/issues/ENG-1/plan" {
			draft = c
		}
	}
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(draft.body), &body))
	assert.Equal(t, "Keep the public API.", body["note"])
	assert.Equal(t, []any{"att-1"}, body["attachments"])

	big := filepath.Join(dir, "big.md")
	require.NoError(t, os.WriteFile(big, []byte(strings.Repeat("x", 16<<10+1)), 0o644))
	calls := len(d.recorded())
	code, _, errOut = runPlanCmd(t, d, "", "draft", "ENG-1", "--note-file", big)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "over 16 KiB")
	assert.Len(t, d.recorded(), calls, "nothing is sent")
}
