//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/server"
)

// needsYouState is a snapshot with three waiting requests queued at
// different times (listed newest first) and one whose time is unknown.
func needsYouState(now time.Time) map[string]any {
	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	return map[string]any{
		"maxConcurrentAgents": 2,
		"inputRequired": []any{
			map[string]any{"identifier": "ENG-9", "state": "input_required", "context": "No time?"},
			map[string]any{"identifier": "ENG-3", "state": "input_required", "context": "Ship it?", "queuedAt": at(5 * time.Minute)},
			map[string]any{"identifier": "ENG-12", "state": "input_required", "context": "Which database?", "queuedAt": at(2*time.Hour + 14*time.Minute + 10*time.Second)},
			map[string]any{"identifier": "ENG-7", "state": "input_required", "guardrailApproval": true,
				"guardrailLanePaths": []any{".github/workflows/ci.yml"},
				"context":            "Pipeline change: the agent wants to push changes to `.github/workflows/ci.yml`\n\nThese files…",
				"queuedAt":           at(40 * time.Minute)},
			map[string]any{"identifier": "ENG-5", "state": "pending_input_resume", "context": "Reply received", "queuedAt": at(5 * time.Hour)},
		},
	}
}

func needsYouDaemon(t *testing.T, state map[string]any) *fakeDaemon {
	t.Helper()
	feed := &fakeFeed{}
	return newFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/state":
			writeJSONBody(w, state)
		case "/api/v1/feed":
			feed.serve(t, w, r)
		default:
			writeJSONBody(w, map[string]any{"ok": true})
		}
	})
}

// TestWatchNeedsYouOldestFirstWithWait: NEEDS YOU lists the requests
// oldest first with how long each has waited ("2h14m"), a held pipeline
// push labelled as one, and a request without a time last; an answered,
// resuming question is not listed.
func TestWatchNeedsYouOldestFirstWithWait(t *testing.T) {
	d := needsYouDaemon(t, needsYouState(time.Now()))
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)

	block := out[strings.Index(out, "NEEDS YOU"):]
	order := []string{"? ENG-12     2h14m  question: Which database?", "! ENG-7      40m", "? ENG-3      5m", "? ENG-9      question: No time?"}
	last := -1
	for _, want := range order {
		i := strings.Index(block, want)
		require.GreaterOrEqual(t, i, 0, "missing %q in:\n%s", want, block)
		assert.Greater(t, i, last, "%q is out of order:\n%s", want, block)
		last = i
	}
	assert.Contains(t, block, "pipeline change: Pipeline change: the agent wants to push changes to `.github/workflows/ci.yml`")
	assert.NotContains(t, out, "ENG-5", "an answered question waits on nobody")
}

// TestWatchJSONNeedsYouCarriesWaitingSince: --json lists needsYou oldest
// first, each with its waitingSince (absent when the daemon gave none).
func TestWatchJSONNeedsYouCarriesWaitingSince(t *testing.T) {
	now := time.Now()
	d := needsYouDaemon(t, needsYouState(now))
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--json", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	var status struct {
		NeedsYou []struct {
			Identifier   string     `json:"identifier"`
			Kind         string     `json:"kind"`
			WaitingSince *time.Time `json:"waitingSince"`
		} `json:"needsYou"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &status), out)
	ids := make([]string, len(status.NeedsYou))
	for i, n := range status.NeedsYou {
		ids[i] = n.Identifier
	}
	assert.Equal(t, []string{"ENG-12", "ENG-7", "ENG-3", "ENG-9"}, ids)
	require.NotNil(t, status.NeedsYou[0].WaitingSince)
	assert.WithinDuration(t, now.Add(-(2*time.Hour + 14*time.Minute + 10*time.Second)), *status.NeedsYou[0].WaitingSince, time.Second)
	assert.Equal(t, "approval", status.NeedsYou[1].Kind, "a pipeline change is an approval")
	assert.Nil(t, status.NeedsYou[3].WaitingSince)
}

// TestWatchNeedsYouReadsTheDaemonLane: watch shows the daemon's own
// "Needs you" lane (its order, kind and summary), adding only the commands
// and a held push's reasons from the input-required row.
func TestWatchNeedsYouReadsTheDaemonLane(t *testing.T) {
	state := map[string]any{
		"maxConcurrentAgents": 2,
		"inputRequired": []any{
			map[string]any{"identifier": "ENG-1", "state": "input_required", "context": "raw row text", "queuedAt": "2026-10-22T09:00:00Z"},
			map[string]any{"identifier": "ENG-2", "state": "input_required", "guardrailApproval": true,
				"guardrailLanePaths":   []any{"deploy/prod.yml"},
				"guardrailLaneReasons": []any{map[string]any{"kind": "lane", "path": "deploy/prod.yml", "line": 4, "lane": "human", "message": "deploys to prod"}},
				"context":              "raw approval text", "queuedAt": "2026-10-22T10:00:00Z"},
		},
		"needsYou": []any{
			map[string]any{"kind": "pipeline-change", "identifier": "ENG-2", "summary": "Lane summary for ENG-2", "waitingSince": "2026-10-22T08:00:00Z"},
			map[string]any{"kind": "question", "identifier": "ENG-1", "summary": "Lane summary for ENG-1", "waitingSince": "2026-10-22T09:00:00Z"},
		},
	}
	d := needsYouDaemon(t, state)
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	block := out[strings.Index(out, "NEEDS YOU"):]
	two := strings.Index(block, "! ENG-2")
	one := strings.Index(block, "? ENG-1")
	require.GreaterOrEqual(t, two, 0, block)
	require.Greater(t, one, two, "the lane's order, not the rows':\n%s", block)
	assert.Contains(t, block, "pipeline change: Lane summary for ENG-2")
	assert.Contains(t, block, "question: Lane summary for ENG-1")
	assert.Contains(t, block, "why: deploy/prod.yml")
	assert.NotContains(t, block, "raw row text")
}

// TestWatchNeedsYouWordsItLikeTheDaemon: from a daemon that sends no lane,
// watch derives it with the daemon's own server.BuildNeedsYou, so a
// question reads the same as in the dashboard: its first line, with the
// below-admin secret redaction.
func TestWatchNeedsYouWordsItLikeTheDaemon(t *testing.T) {
	rows := []any{
		map[string]any{"identifier": "ENG-1", "state": "input_required", "queuedAt": "2026-10-22T09:00:00Z",
			"context": "<!-- itervox:needs-input -->\nShould I use DB_PASSWORD=hunter2hunter2 here?\nSecond line."},
	}
	d := needsYouDaemon(t, map[string]any{"maxConcurrentAgents": 2, "inputRequired": rows})
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--json", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	var status struct {
		NeedsYou []struct {
			Context string `json:"context"`
		} `json:"needsYou"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &status), out)
	require.Len(t, status.NeedsYou, 1)
	want := server.BuildNeedsYou([]server.InputRequiredRow{{Identifier: "ENG-1", State: "input_required",
		QueuedAt: "2026-10-22T09:00:00Z", Context: rows[0].(map[string]any)["context"].(string)}}, nil, "")
	assert.Equal(t, want[0].Summary, status.NeedsYou[0].Context)
	assert.NotContains(t, status.NeedsYou[0].Context, "hunter2")
	assert.NotContains(t, status.NeedsYou[0].Context, "Second line")
}

// TestWatchNeedsYouShowsTheDraftReadOnly (suggest_input): a question with a
// drafted answer shows it under the question (its first lines, who drafted
// it and the sources) with escape sequences stripped, in the text view and
// in --json. The reply command never carries the draft: watch reads only,
// and an agent's text pasted into a shell line could run.
func TestWatchNeedsYouShowsTheDraftReadOnly(t *testing.T) {
	draft := "Use Postgres, as on ENG-9.\n\x1b[31m$(rm -rf ~)\x1b[0m\nline three\nline four"
	state := map[string]any{
		"maxConcurrentAgents": 2,
		"inputRequired": []any{
			map[string]any{"identifier": "ENG-1", "state": "input_required", "context": "Which database?", "queuedAt": "2026-10-22T09:00:00Z"},
		},
		"needsYou": []any{
			map[string]any{"kind": "question", "identifier": "ENG-1", "summary": "Which database?", "waitingSince": "2026-10-22T09:00:00Z",
				"suggestion": map[string]any{"text": draft, "sources": []any{"issue:ENG-9", "https://example.com/adr/12"}, "draftedBy": "manager"}},
		},
	}
	d := needsYouDaemon(t, state)
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	block := out[strings.Index(out, "NEEDS YOU"):]
	assert.Contains(t, block, "draft by manager: Use Postgres, as on ENG-9.")
	assert.Contains(t, block, "line three")
	assert.NotContains(t, block, "line four", "three lines at most")
	assert.Contains(t, block, "the rest in the dashboard's Needs you lane")
	assert.Contains(t, block, "from: issue:ENG-9, https://example.com/adr/12")
	assert.NotContains(t, out, "\x1b[31m", "no escape sequence from the draft reaches the terminal")
	assert.Contains(t, block, `ENG-1 "<your answer>"`, "the plain reply command")
	for _, line := range strings.Split(block, "\n") {
		if strings.Contains(line, "itervox reply") {
			assert.NotContains(t, line, "Postgres", "the command never carries the draft")
		}
	}

	code, out, errOut = runClient(t, t.Context(), d, "watch", "--json", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	var status struct {
		NeedsYou []struct {
			Identifier string `json:"identifier"`
			Command    string `json:"command"`
			Draft      *struct {
				Text      string   `json:"text"`
				Sources   []string `json:"sources"`
				DraftedBy string   `json:"draftedBy"`
			} `json:"draft"`
		} `json:"needsYou"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &status), out)
	require.Len(t, status.NeedsYou, 1)
	require.NotNil(t, status.NeedsYou[0].Draft)
	assert.True(t, strings.HasPrefix(status.NeedsYou[0].Draft.Text, "Use Postgres, as on ENG-9.\n"))
	assert.NotContains(t, status.NeedsYou[0].Draft.Text, "\x1b")
	assert.Equal(t, []string{"issue:ENG-9", "https://example.com/adr/12"}, status.NeedsYou[0].Draft.Sources)
	assert.Equal(t, "manager", status.NeedsYou[0].Draft.DraftedBy)
	assert.NotContains(t, status.NeedsYou[0].Command, "Postgres")

	_ = server.NeedsYouQuestion // the lane kind the draft rides on
}

// TestWatchNeedsYouShowsANeedsPersonItem (#389): a needs-person row is
// listed as one, never as an approval, with no command that would answer
// another request of the same issue.
func TestWatchNeedsYouShowsANeedsPersonItem(t *testing.T) {
	state := map[string]any{
		"maxConcurrentAgents": 2,
		"inputRequired": []any{
			map[string]any{"identifier": "ENG-1", "state": "input_required", "context": "Which DB?", "queuedAt": "2026-10-22T10:00:00Z"},
		},
		"needsYou": []any{
			map[string]any{"kind": "needs-person", "identifier": "ENG-1", "key": "k1", "waitingSince": "2026-10-22T09:00:00Z",
				"summary": "PR https://github.com/acme/app/pull/42 reached its round cap for ci at h3: a person needs to look."},
			map[string]any{"kind": "question", "identifier": "ENG-1", "summary": "Which DB?", "waitingSince": "2026-10-22T10:00:00Z"},
		},
	}
	d := needsYouDaemon(t, state)
	code, out, errOut := runClient(t, t.Context(), d, "watch", "--once", "--since", "0")
	require.Equal(t, 0, code, errOut)
	block := out[strings.Index(out, "NEEDS YOU"):]
	assert.Regexp(t, `\* ENG-1 +\S+ +needs a person: PR https://github.com/acme/app/pull/42 reached its round cap for ci at h3`, block)
	assert.Contains(t, block, "the issue keeps running; dismiss it in the dashboard's Needs you")
	assert.Equal(t, 1, strings.Count(block, "itervox reply"), "only the question has an answer command")
	assert.NotContains(t, block, "itervox approve", "a needs-person item is never an approval")
}
