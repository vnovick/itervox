package prwatch

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openPRWithBase(sha, base string) string {
	return `{"state":"open","number":7,"html_url":"` + prURL + `","mergeable_state":"clean","head":{"sha":"` + sha + `","ref":"feat"},"base":{"ref":"` + base + `","sha":"stale"}}`
}

// TestFailingCheckIsComparedWithTheBaseHead (#390): a failing check is read
// again on the head of the PR's base branch; BaseAlsoFailing only when the
// same check completed there and failed. Every other outcome (passing,
// absent, still running, unreadable) leaves the event as before.
func TestFailingCheckIsComparedWithTheBaseHead(t *testing.T) {
	recent := time.Now().UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name       string
		headConcl  string
		baseRuns   string // "" = the base's check-runs route 404s
		baseBranch bool
		want       bool
		wantSHA    string
	}{
		{"fails on the base too", "failure", `{"check_runs":[{"name":"CI","status":"completed","conclusion":"failure"}]}`, true, true, "bbb"},
		{"timed out on the base too", "failure", `{"check_runs":[{"name":"ci","status":"completed","conclusion":"timed_out"}]}`, true, true, "bbb"},
		{"passes on the base", "failure", `{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`, true, false, "bbb"},
		{"not run on the base", "failure", `{"check_runs":[{"name":"lint","status":"completed","conclusion":"failure"}]}`, true, false, "bbb"},
		{"still running on the base", "failure", `{"check_runs":[{"name":"ci","status":"in_progress"}]}`, true, false, "bbb"},
		{"rerunning on the base after a failure", "failure", `{"check_runs":[{"name":"ci","status":"in_progress","conclusion":"failure"}]}`, true, false, "bbb"},
		{"base checks unreadable", "failure", "", true, false, "bbb"},
		{"base branch unreadable", "failure", `{"check_runs":[]}`, false, false, ""},
		{"a passing check reads no base", "success", `{"check_runs":[{"name":"ci","status":"completed","conclusion":"failure"}]}`, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, api, rec := newTestWatcher(t, map[string]bool{CheckCompleted: true}, false, time.Now().Add(-time.Hour))
			api.set("/repos/acme/app/pulls/7", openPRWithBase("aaa", "main"))
			api.set("/repos/acme/app/commits/aaa/check-runs", `{"check_runs":[
				{"name":"ci","status":"completed","conclusion":"`+tc.headConcl+`","completed_at":"`+recent+`"}]}`)
			api.set("/repos/acme/app/commits/aaa/statuses", `[]`)
			if tc.baseBranch {
				api.set("/repos/acme/app/branches/main", `{"name":"main","commit":{"sha":"bbb"}}`)
			}
			if tc.baseRuns != "" {
				api.set("/repos/acme/app/commits/bbb/check-runs", tc.baseRuns)
				api.set("/repos/acme/app/commits/bbb/statuses", `[]`)
			}
			w.Poll(t.Context())
			got := rec.take()
			require.Len(t, got, 1)
			assert.Equal(t, tc.want, got[0].BaseAlsoFailing)
			assert.Equal(t, tc.wantSHA, got[0].BaseSHA)
		})
	}
}

// TestBaseStatusAndWebhookPath (#390): a commit status failing on the base
// head counts; a webhook event whose PR base is not known yet reads the PR
// once for it; one base head's checks are read once per TTL.
func TestBaseStatusAndWebhookPath(t *testing.T) {
	w, api, rec := newTestWatcher(t, map[string]bool{CheckCompleted: true}, true, time.Now().Add(-time.Hour))
	api.set("/repos/acme/app/pulls/7", openPRWithBase("aaa", "release/1.x"))
	api.set("/repos/acme/app/branches/release/1.x", `{"commit":{"sha":"ccc"}}`)
	api.set("/repos/acme/app/commits/ccc/check-runs", `{"check_runs":[]}`)
	api.set("/repos/acme/app/commits/ccc/statuses", `[
		{"context":"chromatic","state":"error","updated_at":"2026-01-02T00:00:00Z"},
		{"context":"chromatic","state":"success","updated_at":"2026-01-01T00:00:00Z"}]`)
	ev := Event{Kind: CheckCompleted, Identifier: "ENG-7", PRURL: prURL, HeadSHA: "aaa", CheckName: "chromatic",
		Conclusion: "failure", Source: SourceWebhook}
	w.emit(t.Context(), ev)
	got := rec.take()
	require.Len(t, got, 1)
	assert.True(t, got[0].BaseAlsoFailing, "the newest base status of the context is an error")
	assert.Equal(t, "ccc", got[0].BaseSHA)

	before := api.hitCount()
	ev.CheckName = "other"
	w.emit(t.Context(), ev)
	got = rec.take()
	require.Len(t, got, 1)
	assert.False(t, got[0].BaseAlsoFailing)
	assert.Equal(t, 1, api.hitCount()-before, "the base head is read again, its checks are reused")
}

// TestBaseReadFailureNamesItsReason (#390): a PR read that names no base
// branch logs that reason, not error=<nil>, and the event is judged as
// before.
func TestBaseReadFailureNamesItsReason(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	w, api, rec := newTestWatcher(t, map[string]bool{CheckCompleted: true}, true, time.Now().Add(-time.Hour))
	api.set("/repos/acme/app/pulls/7", openPR("aaa", "clean"))
	w.emit(t.Context(), Event{Kind: CheckCompleted, Identifier: "ENG-7", PRURL: prURL, HeadSHA: "aaa", CheckName: "ci",
		Conclusion: "failure", Source: SourceWebhook})
	got := rec.take()
	require.Len(t, got, 1)
	assert.False(t, got[0].BaseAlsoFailing)
	assert.Contains(t, buf.String(), "names no base branch")
	assert.NotContains(t, buf.String(), "error=<nil>")
}
