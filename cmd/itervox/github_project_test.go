package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/issuefilter"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/github"
)

type stubProjectChecker struct {
	check github.ProjectCheck
	err   error
}

func (s stubProjectChecker) CheckProject(context.Context, ...string) (github.ProjectCheck, error) {
	return s.check, s.err
}

func projectCfg() *config.Config {
	cfg := &config.Config{}
	cfg.Tracker.Kind = "github"
	cfg.Tracker.APIKey = "k"
	cfg.Tracker.ProjectSlug = "acme/app"
	cfg.Tracker.GitHubProject = &config.GitHubProjectConfig{Number: 3, StatusField: "Status"}
	return cfg
}

// TestDoctorChecksTheGitHubProject: in project mode doctor reads the board
// instead of the state labels, and names a configured state the board has no
// option for, and an unreadable board, with what to do about each.
func TestDoctorChecksTheGitHubProject(t *testing.T) {
	saved := newProjectChecker
	t.Cleanup(func() { newProjectChecker = saved })
	ctx := context.Background()
	cfg := projectCfg()

	assert.Equal(t, LabelCheck{}, checkGitHubLabels(ctx, cfg), "no state-label check in project mode")

	render := func(c stubProjectChecker) string {
		newProjectChecker = func(*config.Config) (projectChecker, error) {
			return c, nil
		}
		var b strings.Builder
		renderGitHubProjectCheck(&b, checkGitHubProject(ctx, cfg))
		return b.String()
	}
	ok := render(stubProjectChecker{check: github.ProjectCheck{Field: "Status", Options: []string{"Todo", "Done"}}})
	assert.Equal(t, "GitHub project acme/3: states are its \"Status\" field (Todo, Done)\n", ok)

	missing := render(stubProjectChecker{check: github.ProjectCheck{Field: "Status", Options: []string{"Todo", "Done"}, Missing: []string{"In Review"}}})
	assert.Contains(t, missing, "WARNING: GitHub project acme/3: \"Status\" has no option for In Review (its options: Todo, Done)")

	unreadable := render(stubProjectChecker{err: errors.New("github_api_request: 404")})
	assert.Contains(t, unreadable, "WARNING: GitHub project acme/3 could not be read")
	assert.Contains(t, unreadable, "project scope")

	cfg.Tracker.GitHubProject = nil
	assert.Empty(t, render(stubProjectChecker{}), "label mode: no project check")
}

// projectBoardServer is a GitHub answering the owner and the project's
// fields: a Status field with Todo, In Progress (the default working state)
// and Done.
func projectBoardServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/users/acme":
			_, _ = w.Write([]byte(`{"login":"acme","type":"User"}`))
		case "/users/acme/projectsV2/3/fields":
			_, _ = w.Write([]byte(`[{"id":100,"name":"Status","data_type":"single_select","options":[` +
				`{"id":"o1","name":{"raw":"Todo","html":"Todo"}},{"id":"o3","name":{"raw":"In Progress","html":"In Progress"}},` +
				`{"id":"o2","name":{"raw":"Done","html":"Done"}}]}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeProjectWorkflow(t *testing.T, endpoint, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(path, []byte("---\nitervox_schema_version: 2\ntracker:\n  kind: github\n  api_key: test-token\n"+
		"  project_slug: acme/app\n  endpoint: "+endpoint+"\n  active_states: [Todo]\n  terminal_states: [Done]\n"+extra+"---\n\nPrompt.\n"), 0o644))
	return path
}

// TestDoctorReportsTheProjectBoard: doctor's own run (not the helpers
// alone) reads the board in project mode instead of the state labels, names
// a configured state the board has no option for, and exits 1 for it.
func TestDoctorReportsTheProjectBoard(t *testing.T) {
	srv := projectBoardServer(t)
	wf := writeProjectWorkflow(t, srv.URL, "  completion_state: In Review\n  failed_state: Failed\n  github_project:\n    number: 3\n")
	report, _ := collectDoctorReport(wf)
	assert.Equal(t, LabelCheck{}, report.Labels, "no state-label check")
	require.True(t, report.GitHubProject.Ran, "%+v", report.GitHubProject)
	assert.Equal(t, []string{"In Review", "Failed"}, report.GitHubProject.Check.Missing, "the completion and failed states")
	out := renderDoctorReport(report)
	assert.Contains(t, out, `GitHub project acme/3: "Status" has no option for In Review, Failed`)
	assert.Equal(t, 1, doctorExitCode(DoctorReport{SchemaPassed: true, GitHubProject: report.GitHubProject}))

	ok, _ := collectDoctorReport(writeProjectWorkflow(t, srv.URL, "  github_project:\n    number: 3\n"))
	require.True(t, ok.GitHubProject.Ran)
	assert.Empty(t, ok.GitHubProject.Check.Missing)
	assert.Equal(t, 0, doctorExitCode(DoctorReport{SchemaPassed: true, GitHubProject: ok.GitHubProject}))
}

// TestGitHubProjectReachesTheDaemonsClient: tracker.github_project in the
// config is the client the daemon builds reading the board (project mode
// has no incremental reads; label mode does).
func TestGitHubProjectReachesTheDaemonsClient(t *testing.T) {
	srv := projectBoardServer(t)
	for _, tc := range []struct {
		extra       string
		incremental bool
	}{{"  github_project:\n    number: 3\n", false}, {"", true}} {
		cfg, err := config.Load(writeProjectWorkflow(t, srv.URL, tc.extra))
		require.NoError(t, err)
		tr, err := buildTracker(cfg)
		require.NoError(t, err)
		_, ok := tracker.IncrementalOn(tr)
		assert.Equal(t, tc.incremental, ok, "github_project %q", tc.extra)
	}
}

// TestAProjectBoardTakesNoFilter: a filter saved for a project-mode tracker
// would be ignored by its reads and fail the next start; it is refused.
func TestAProjectBoardTakesNoFilter(t *testing.T) {
	board := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app", Project: &github.ProjectConfig{Number: 3}})
	err := checkFilter(board, issuefilter.Filter{{LabelsAny: []string{"agent"}}})
	require.ErrorIs(t, err, server.ErrFilterInvalid)
	assert.Contains(t, err.Error(), "takes no filter")
	require.NoError(t, checkFilter(board, nil), "clearing the filter is fine")
	labels := github.NewClient(github.ClientConfig{APIKey: "t", ProjectSlug: "acme/app"})
	require.NoError(t, checkFilter(labels, issuefilter.Filter{{LabelsAny: []string{"agent"}}}))
}

// TestTheStoreScopeNamesTheProjectBoard: a store file pulled in label mode,
// or from another board, is not used for a board (its issues and states are
// another set); a label-mode key is as it was.
func TestTheStoreScopeNamesTheProjectBoard(t *testing.T) {
	srv := projectBoardServer(t)
	load := func(extra string) *config.Config {
		cfg, err := config.Load(writeProjectWorkflow(t, srv.URL, extra))
		require.NoError(t, err)
		return cfg
	}
	labels := trackerStoreScope(load(""))
	board3 := trackerStoreScope(load("  github_project:\n    number: 3\n"))
	board4 := trackerStoreScope(load("  github_project:\n    number: 4\n"))
	query := trackerStoreScope(load("  github_project:\n    number: 3\n    query: is:open\n"))
	assert.NotContains(t, labels, "github_project", "a label-mode key is unchanged")
	assert.NotEqual(t, labels, board3)
	assert.NotEqual(t, board3, board4)
	assert.NotEqual(t, board3, query)
}
