package orchestrator_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

// githubWorkflowPath is a WORKFLOW.md path in a fresh git repository whose
// origin is github.com/<slug>: the project's repository the PR detector
// reads (#398), so links to that repository's pull requests are followed.
func githubWorkflowPath(t *testing.T, slug string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, gitexec.Command(context.Background(), dir, "init", "-q").Run())
	require.NoError(t, gitexec.Command(context.Background(), dir, "remote", "add", "origin", "https://github.com/"+slug+".git").Run())
	return filepath.Join(dir, "WORKFLOW.md")
}
