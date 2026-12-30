package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

func githubWorkflow(extra string) string {
	return "---\nitervox_schema_version: 2\ntracker:\n  kind: github\n  api_key: k\n  project_slug: acme/app\n" + extra + "---\n\nPrompt.\n"
}

// TestGitHubProjectSettings: tracker.github_project turns project mode on
// with a project number (status_field defaults to Status); without one, or
// with 0 (what a settings form saves by default), it is off. Only GitHub,
// one owner login, and never with tracker.filter.
func TestGitHubProjectSettings(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    *config.GitHubProjectConfig
		wantErr string
	}{
		{"absent: labels", githubWorkflow(""), nil, ""},
		{"a number: project mode", githubWorkflow("  github_project:\n    number: 3\n"),
			&config.GitHubProjectConfig{Number: 3, StatusField: "Status"}, ""},
		{"every key", githubWorkflow("  github_project:\n    owner: acme-org\n    number: 7\n    status_field: Stage\n    query: is:open\n"),
			&config.GitHubProjectConfig{Owner: "acme-org", Number: 7, StatusField: "Stage", Query: "is:open"}, ""},
		{"number 0 is off", githubWorkflow("  github_project:\n    number: 0\n    owner: acme\n"), nil, ""},
		{"a negative number", githubWorkflow("  github_project:\n    number: -2\n"), nil, "must be the project's number"},
		{"an owner that is a path", githubWorkflow("  github_project:\n    number: 3\n    owner: acme/app\n"), nil, "is not a GitHub login"},
		{"with a filter", githubWorkflow("  filter:\n    - labels_any: [agent]\n  github_project:\n    number: 3\n"), nil, "cannot be combined with tracker.filter"},
		{"not github", "---\nitervox_schema_version: 2\ntracker:\n  kind: local\n  github_project:\n    number: 3\n---\n\nPrompt.\n", nil,
			"only supported with tracker.kind: github"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, tc.content))
			require.NoError(t, err)
			err = config.ValidateDispatch(cfg)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Tracker.GitHubProject)
		})
	}
}
