package main

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/rules"
	"github.com/vnovick/itervox/internal/server"
)

// TestPromoteLessonToRuleArchivesAndLinks (#217): POST
// /api/v1/memory/{id}/promote-to-rule adds an approved lesson as a rule in
// the chosen layer (id lesson-<entry id>, the lesson's text, the chosen
// severity, scoped to the lesson's profiles, a description linking back to
// the lesson) and archives the lesson with a pointer to the rule, so runs
// get the rule instead of the memory. A proposed lesson cannot be promoted
// (409), nor can the archived one again; only the user and project layers
// are accepted (404 otherwise).
func TestPromoteLessonToRuleArchivesAndLinks(t *testing.T) {
	f := newMemoryAPIFixture(t)
	userRules := filepath.Join(t.TempDir(), "rules.json")
	t.Setenv(rules.UserRulesEnv, userRules)
	lesson := proposeTestLesson(t, f.wf, "Don't add a CSV dependency; use the csv helper instead.")
	proposed := proposeTestLesson(t, f.wf, "Never log the API token; redact it.")
	store := memory.Store{WorkflowPath: f.wf}
	approved, err := store.ApproveLesson(lesson.ID, memory.ApproveOptions{Scope: memory.ScopeProject})
	require.NoError(t, err)
	_, err = store.Update(lesson.ID, memory.Patch{Profiles: &[]string{"coder"}})
	require.NoError(t, err)

	path := "/api/v1/memory/" + lesson.ID + "/promote-to-rule"
	f.do(t, http.MethodPost, "/api/v1/memory/"+proposed.ID+"/promote-to-rule", map[string]any{"layer": "project"}, http.StatusConflict, nil)
	f.do(t, http.MethodPost, path, map[string]any{"layer": "local"}, http.StatusNotFound, nil)
	f.do(t, http.MethodPost, path, map[string]any{"layer": "project", "severity": "maybe"}, http.StatusBadRequest, nil)

	var res server.LessonRuleResult
	f.do(t, http.MethodPost, path, map[string]any{"layer": "project", "severity": "must"}, http.StatusOK, &res)
	assert.Equal(t, "project", res.Layer)
	assert.Equal(t, rules.ProjectPath(f.wf), res.Path)
	wantID := "lesson-" + lesson.ID
	assert.Equal(t, wantID, res.Rule.ID)

	layer := rules.ReadLayer(rules.LayerProject, rules.ProjectPath(f.wf))
	require.NoError(t, layer.Err)
	require.Len(t, layer.Rules, 1, "the rule is in the project layer's file")
	r := layer.Rules[0]
	assert.Equal(t, wantID, r.ID)
	assert.Equal(t, rules.SeverityMust, r.Severity)
	assert.Equal(t, approved.Text, r.Text)
	assert.Contains(t, r.Description, lesson.ID, "the rule links back to the lesson")
	assert.Contains(t, r.Description, "ENG-1")
	assert.Equal(t, []string{"coder"}, r.Scope.Profiles, "scoped like the lesson")

	got, err := store.Get(lesson.ID)
	require.NoError(t, err)
	assert.Equal(t, memory.StatusArchived, got.Status, "the lesson is archived")
	require.NotNil(t, got.Lesson.Rule)
	assert.Equal(t, memory.RuleLink{Layer: "project", ID: wantID, At: got.Lesson.Rule.At}, *got.Lesson.Rule, "with a pointer to the rule")
	assert.False(t, got.Lesson.Rule.At.IsZero())
	assert.Equal(t, memory.StatusArchived, res.Entry.Status)

	set := rules.Resolve(f.wf, rules.Target{Profile: "coder", Backend: "claude"})
	assert.Contains(t, set.IDs(), wantID, "runs of the profile get the rule")
	sel, _ := memory.Resolve(f.wf, memory.Target{Profile: "coder", Title: "CSV export"}, 2000, nil)
	assert.NotContains(t, sel.IDs(), lesson.ID, "and no longer the archived lesson")

	f.do(t, http.MethodPost, path, map[string]any{"layer": "project"}, http.StatusConflict, nil)

	// The user layer is accepted too: the rule goes to the user rules file
	// (not the project's), and the lesson points at the user layer.
	userLesson := proposeTestLesson(t, f.wf, "Prefer table-driven tests for parsers.")
	_, err = store.ApproveLesson(userLesson.ID, memory.ApproveOptions{Scope: memory.ScopeProject})
	require.NoError(t, err)
	var userRes server.LessonRuleResult
	f.do(t, http.MethodPost, "/api/v1/memory/"+userLesson.ID+"/promote-to-rule", map[string]any{"layer": "user"}, http.StatusOK, &userRes)
	assert.Equal(t, "user", userRes.Layer)
	assert.Equal(t, userRules, userRes.Path)
	userLayer := rules.ReadLayer(rules.LayerUser, userRules)
	require.NoError(t, userLayer.Err)
	require.Len(t, userLayer.Rules, 1, "the rule is in the user layer's file")
	assert.Equal(t, "lesson-"+userLesson.ID, userLayer.Rules[0].ID)
	assert.Len(t, rules.ReadLayer(rules.LayerProject, rules.ProjectPath(f.wf)).Rules, 1, "the project layer is unchanged")
	gotUser, err := store.Get(userLesson.ID)
	require.NoError(t, err)
	require.NotNil(t, gotUser.Lesson.Rule)
	assert.Equal(t, "user", gotUser.Lesson.Rule.Layer)
	assert.Equal(t, memory.StatusArchived, gotUser.Status)
}

// TestPromoteLessonToRuleRetryAfterPartialWrite (#217): a promotion whose
// rule was written but whose lesson was not archived (a crash between the
// two writes) completes on retry without a duplicate rule; a different rule
// under the same id is a conflict.
func TestPromoteLessonToRuleRetryAfterPartialWrite(t *testing.T) {
	f := newMemoryAPIFixture(t)
	lesson := proposeTestLesson(t, f.wf, "Always regenerate the API client after editing the schema.")
	store := memory.Store{WorkflowPath: f.wf}
	approved, err := store.ApproveLesson(lesson.ID, memory.ApproveOptions{})
	require.NoError(t, err)
	path := rules.ProjectPath(f.wf)
	require.NoError(t, rules.SaveRules(path, []rules.Rule{{ID: lessonRuleID(lesson.ID), Severity: rules.SeverityShould, Text: approved.Text}}, ""))

	a := &memoryAdapter{cfg: &config.Config{WorkflowPath: f.wf}}
	res, err := a.PromoteLessonToRule(lesson.ID, server.LessonRuleRequest{Layer: "project"})
	require.NoError(t, err)
	assert.Equal(t, memory.StatusArchived, res.Entry.Status)
	assert.Len(t, rules.ReadLayer(rules.LayerProject, path).Rules, 1, "no duplicate rule")

	other := proposeTestLesson(t, f.wf, "Never commit generated files without regenerating them first.")
	_, err = store.ApproveLesson(other.ID, memory.ApproveOptions{})
	require.NoError(t, err)
	layer := rules.ReadLayer(rules.LayerProject, path)
	list := append(layer.Rules, rules.Rule{ID: lessonRuleID(other.ID), Severity: rules.SeverityShould, Text: "something else"})
	require.NoError(t, rules.SaveRules(path, list, layer.Version))
	_, err = a.PromoteLessonToRule(other.ID, server.LessonRuleRequest{Layer: "project"})
	require.ErrorIs(t, err, memory.ErrConflict)
}

// TestPromoteLessonToRuleRefusesLessonWithoutRecordBeforeWriting: an
// active entry typed "lesson" without its lesson record (a raw create, or
// a fact retyped through the API) can never be archived as a rule, so the
// promotion refuses it (409) BEFORE writing the rule: the layer stays
// empty and the entry stays active. The adapter and ArchiveLessonAsRule
// share one check (memory.PromotableToRule).
func TestPromoteLessonToRuleRefusesLessonWithoutRecordBeforeWriting(t *testing.T) {
	f := newMemoryAPIFixture(t)
	store := memory.Store{WorkflowPath: f.wf}
	bare, err := store.Create(memory.Entry{Type: memory.TypeLesson, Scope: memory.ScopeProject, Text: "Run the linter before pushing."})
	require.NoError(t, err)
	require.Nil(t, bare.Lesson)
	require.Equal(t, memory.StatusActive, bare.Status)

	a := &memoryAdapter{cfg: &config.Config{WorkflowPath: f.wf}}
	_, err = a.PromoteLessonToRule(bare.ID, server.LessonRuleRequest{Layer: "project"})
	require.ErrorIs(t, err, memory.ErrConflict)
	layer := rules.ReadLayer(rules.LayerProject, rules.ProjectPath(f.wf))
	require.NoError(t, layer.Err)
	assert.Empty(t, layer.Rules, "no orphaned rule is written")
	got, err := store.Get(bare.ID)
	require.NoError(t, err)
	assert.Equal(t, memory.StatusActive, got.Status)

	_, err = store.ArchiveLessonAsRule(bare.ID, memory.RuleLink{Layer: "project", ID: "x"})
	require.ErrorIs(t, err, memory.ErrConflict, "the archive applies the same check")
	assert.ErrorIs(t, memory.PromotableToRule(got), memory.ErrConflict)
}

// fakeEnforcer stands in for the orchestrator's enforcement accept/dismiss.
type fakeEnforcer struct {
	wf  string
	err error
}

func (f *fakeEnforcer) AcceptLessonEnforcement(_ context.Context, id string) (memory.Entry, *domain.Issue, error) {
	if f.err != nil {
		return memory.Entry{}, nil, f.err
	}
	e, err := memory.Store{WorkflowPath: f.wf}.DecideEnforcement(id, true, "ENG-9", "https://tracker/ENG-9")
	if err != nil {
		return memory.Entry{}, nil, err
	}
	url := "https://tracker/ENG-9"
	return e, &domain.Issue{Identifier: "ENG-9", Title: memory.EnforcementIssueTitle(e), URL: &url}, nil
}

func (f *fakeEnforcer) DismissLessonEnforcement(id string) (memory.Entry, error) {
	return memory.Store{WorkflowPath: f.wf}.DecideEnforcement(id, false, "", "")
}

// TestLessonEnforcementAPI (#217): POST
// /api/v1/memory/{id}/enforcement/accept returns the lesson with its
// accepted suggestion and the issue created; a lesson with no pending
// suggestion is 409, a tracker failure 502; GET /api/v1/memory carries the
// threshold, each lesson's analytics and the "enforced" state.
func TestLessonEnforcementAPI(t *testing.T) {
	f := newMemoryAPIFixture(t)
	lesson := proposeTestLesson(t, f.wf, "Don't add a CSV dependency; use the csv helper instead.")
	store := memory.Store{WorkflowPath: f.wf}
	_, err := store.ApproveLesson(lesson.ID, memory.ApproveOptions{})
	require.NoError(t, err)
	enf := &fakeEnforcer{wf: f.wf}
	cfg := &config.Config{WorkflowPath: f.wf, Memory: config.MemoryConfig{Enabled: true, Lessons: config.LessonsConfig{Enabled: true, StaleAfterRuns: 20, EnforceThreshold: 3}}}
	adapter := &memoryAdapter{cfg: cfg, enforcement: enf, history: func() []orchestrator.CompletedRun {
		return []orchestrator.CompletedRun{
			{Identifier: "ENG-2", Status: "succeeded", MemoryIDs: []string{lesson.ID}},
			{Identifier: "ENG-3", Status: "failed", MemoryIDs: []string{lesson.ID}},
			{Identifier: "ENG-4", Status: "succeeded"},
		}
	}}
	srv := server.New(server.Config{
		Snapshot: func() server.StateSnapshot { return server.StateSnapshot{} }, RefreshChan: make(chan struct{}, 1),
		Memory: adapter, AllowedHosts: []string{"example.com"},
	})
	do := func(path string, want int, out any) {
		t.Helper()
		f.srv = srv
		f.do(t, http.MethodPost, path, nil, want, out)
	}

	do("/api/v1/memory/"+lesson.ID+"/enforcement/accept", http.StatusConflict, nil)
	_, ok, err := store.SuggestEnforcement(lesson.ID, memory.TemplateEnforcement(lesson))
	require.NoError(t, err)
	require.True(t, ok)

	enf.err = errors.New("tracker down")
	do("/api/v1/memory/"+lesson.ID+"/enforcement/accept", http.StatusBadGateway, nil)
	enf.err = nil
	var res server.LessonEnforceResult
	do("/api/v1/memory/"+lesson.ID+"/enforcement/accept", http.StatusOK, &res)
	assert.Equal(t, "ENG-9", res.Issue.Identifier)
	assert.Equal(t, "https://tracker/ENG-9", res.Issue.URL)
	assert.Equal(t, memory.EnforcementAccepted, res.Entry.Lesson.Enforcement.Status)
	do("/api/v1/memory/"+lesson.ID+"/enforcement/dismiss", http.StatusConflict, nil)

	var view server.MemoryView
	f.do(t, http.MethodGet, "/api/v1/memory", nil, http.StatusOK, &view)
	assert.Equal(t, 3, view.Lessons.EnforceThreshold)
	require.Len(t, view.Entries, 1)
	e := view.Entries[0]
	assert.Equal(t, memory.LessonEnforced, e.NotHelping)
	require.NotNil(t, e.Analytics)
	assert.Equal(t, memory.LessonAnalytics{Runs: 2, Succeeded: 1, Failed: 1}, *e.Analytics)
}

// TestLessonRevertScanReadsRevertedPRs (#217): the orchestrator's
// RevertScan hook reuses #201's revert detection on the base branch, read
// through gitexec: the hotspot fixture's reverted PR #7 comes back with
// the revert's subject. A repository without the base branch scans nothing.
func TestLessonRevertScanReadsRevertedPRs(t *testing.T) {
	repo := hotspotFixture(t)
	cfg := &config.Config{}
	cfg.Workspace.BaseBranch = "main"
	got, err := lessonRevertScan(cfg, filepath.Join(repo, "WORKFLOW.md"))(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 7, got[0].Number)
	assert.Equal(t, `Revert "Add the guide (#7)"`, got[0].Subject)

	cfg.Workspace.BaseBranch = "trunk"
	got, err = lessonRevertScan(cfg, filepath.Join(repo, "WORKFLOW.md"))(t.Context())
	require.NoError(t, err)
	assert.Empty(t, got)
}

// TestLessonRuleIDLongIDsDoNotCollide: two hand-written 58-character entry
// ids that share their first 57 characters get different rule ids, each a
// valid rules id (64 characters at most); a short id keeps lesson-<id>.
func TestLessonRuleIDLongIDsDoNotCollide(t *testing.T) {
	prefix := strings.Repeat("a", 57)
	idA, idB := prefix+"x", prefix+"y"
	require.Len(t, idA, 58)
	ruleA, ruleB := lessonRuleID(idA), lessonRuleID(idB)
	assert.NotEqual(t, ruleA, ruleB)
	assert.LessOrEqual(t, len(ruleA), 64)
	assert.LessOrEqual(t, len(ruleB), 64)
	assert.Equal(t, "lesson-m-0123456789", lessonRuleID("m-0123456789"))
	assert.Equal(t, ruleA, lessonRuleID(idA), "stable, so a retry finds its own rule")

	path := filepath.Join(t.TempDir(), "rules.json")
	require.NoError(t, rules.SaveRules(path, []rules.Rule{
		{ID: ruleA, Severity: rules.SeverityShould, Text: "one"},
		{ID: ruleB, Severity: rules.SeverityShould, Text: "two"},
	}, ""), "the rules layer accepts both ids side by side")
	assert.Len(t, rules.ReadLayer(rules.LayerProject, path).Rules, 2)
}

// TestLessonRevertScanReportsGitFailures: a missing base branch is no
// error, but git failing for any other reason is, so the loop's
// "reverted-PR scan failed" warning fires: a cancelled context, git not
// starting, a directory that is no repository, and the base-branch log
// failing after the ref resolved.
func TestLessonRevertScanReportsGitFailures(t *testing.T) {
	repo := hotspotFixture(t)
	got, err := revertScanWith(gitexecHotspotGit, hotspotSource{repo: repo, base: "trunk"})(t.Context())
	require.NoError(t, err, "a missing base branch is nothing to scan")
	assert.Empty(t, got)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = revertScanWith(gitexecHotspotGit, hotspotSource{repo: repo, base: "main"})(ctx)
	require.Error(t, err, "a cancelled context")

	_, err = revertScanWith(gitexecHotspotGit, hotspotSource{repo: t.TempDir(), base: "main"})(t.Context())
	require.Error(t, err, "not a git repository (exit 128)")

	noGit := func(context.Context, string, ...string) ([]byte, error) { return nil, exec.ErrNotFound }
	_, err = revertScanWith(noGit, hotspotSource{repo: repo, base: "main"})(t.Context())
	require.ErrorIs(t, err, exec.ErrNotFound, "git did not start")

	logFails := func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		if args[0] == "log" {
			return nil, errors.New("log failed")
		}
		return gitexecHotspotGit(ctx, dir, args...)
	}
	_, err = revertScanWith(logFails, hotspotSource{repo: repo, base: "main"})(t.Context())
	require.ErrorContains(t, err, "log failed")
}
