package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

const commentBodyFilterWorkflow = `---
itervox_schema_version: 2
tracker:
  kind: memory
agent:
  command: claude
automations:
  - id: merge-gate
    profile: merge-bot
    trigger: {type: tracker_comment_added}
    filter:
      body_contains: ["ready for merge", "LGTM"]
      body_regex: '^\s*/merge\b'
---

Prompt.
`

// TestDashboardSaveKeepsCommentBodyFilters: the Automations page saves the
// whole automation list (PUT /api/v1/settings/automations) from the
// definitions the snapshot served it (GET /api/v1/state), so a
// tracker_comment_added rule's filter.body_contains and filter.body_regex
// must survive that round trip: in the snapshot, in the saved settings file
// (read back by a reload) and in the running config.
func TestDashboardSaveKeepsCommentBodyFilters(t *testing.T) {
	workflowPath := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(workflowPath, []byte(commentBodyFilterWorkflow), 0o600))
	cfg, err := config.Load(workflowPath)
	require.NoError(t, err)
	require.Len(t, cfg.Automations, 1)
	wantContains, wantRegex := []string{"ready for merge", "LGTM"}, `^\s*/merge\b`
	require.Equal(t, wantContains, cfg.Automations[0].Filter.BodyContains)
	require.Equal(t, wantRegex, cfg.Automations[0].Filter.BodyRegex)
	cfg.Agent.Profiles = map[string]config.AgentProfile{"merge-bot": {Command: "claude"}}

	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, workflowPath: workflowPath, notify: func() {}}
	ob, err := outbox.New("")
	require.NoError(t, err)
	srv := server.New(server.Config{
		Snapshot:    buildSnapFunc(orch, mt, cfg, "sess-1", logbuffer.New(), workflowPath, nil, ob),
		RefreshChan: make(chan struct{}, 1),
		Client:      adapter,
		// httptest.NewRequest addresses example.com; no token => CORE-162 Host guard.
		AllowedHosts: []string{"example.com"},
	})
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodGet, "/api/v1/state", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var state struct {
		Automations json.RawMessage `json:"automations"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &state))
	var served []struct {
		Filter struct {
			BodyContains []string `json:"bodyContains"`
			BodyRegex    string   `json:"bodyRegex"`
		} `json:"filter"`
	}
	require.NoError(t, json.Unmarshal(state.Automations, &served))
	require.Len(t, served, 1)
	assert.Equal(t, wantContains, served[0].Filter.BodyContains, "the snapshot serves body_contains")
	assert.Equal(t, wantRegex, served[0].Filter.BodyRegex, "the snapshot serves body_regex")

	// The dashboard sends the list back as it got it.
	w = do(http.MethodPut, "/api/v1/settings/automations", `{"automations":`+string(state.Automations)+`}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	again, err := config.Load(workflowPath)
	require.NoError(t, err)
	require.Len(t, again.Automations, 1)
	assert.Equal(t, wantContains, again.Automations[0].Filter.BodyContains, "the saved file keeps body_contains")
	assert.Equal(t, wantRegex, again.Automations[0].Filter.BodyRegex, "the saved file keeps body_regex")
	running := orch.AutomationsCfg()
	require.Len(t, running, 1)
	assert.Equal(t, wantContains, running[0].Filter.BodyContains, "the running config keeps body_contains")
	assert.Equal(t, wantRegex, running[0].Filter.BodyRegex, "the running config keeps body_regex")
}

// TestDeletingAProfileKeepsCommentBodyFilters: deleting a profile an
// automation uses rewrites the automation list without that automation;
// every other rule keeps its body filters.
func TestDeletingAProfileKeepsCommentBodyFilters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "WORKFLOW.md")
	content := `---
itervox_schema_version: 2
tracker:
  kind: memory
agent:
  command: claude
  profiles:
    merge-bot:
      command: claude
` + testProfileFileFields(t, dir, "merge-bot") + `    triage:
      command: claude
` + testProfileFileFields(t, dir, "triage") + `automations:
  - id: merge-gate
    profile: merge-bot
    trigger: {type: tracker_comment_added}
    filter:
      body_contains: ["ready for merge"]
      body_regex: '^\s*/merge\b'
  - id: triage-comments
    profile: triage
    trigger: {type: tracker_comment_added}
---

Prompt.
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	adapter := &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, workflowPath: path, notify: func() {}}

	require.NoError(t, adapter.DeleteProfile("triage"))

	again, err := config.Load(path)
	require.NoError(t, err)
	require.Len(t, again.Automations, 1)
	assert.Equal(t, "merge-gate", again.Automations[0].ID)
	assert.Equal(t, []string{"ready for merge"}, again.Automations[0].Filter.BodyContains)
	assert.Equal(t, `^\s*/merge\b`, again.Automations[0].Filter.BodyRegex)
}
