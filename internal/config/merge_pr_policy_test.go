package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMergePRPolicy (#398): agent.merge_pr is off by default, reads from
// WORKFLOW.md and the settings layer, and fails the load on anything that
// would quietly turn a condition off.
func TestMergePRPolicy(t *testing.T) {
	t.Setenv("ITERVOX_USER_SETTINGS", "off")
	cfg, err := Load(writeWorkflowAt(t, t.TempDir(), ""))
	require.NoError(t, err)
	assert.Equal(t, MergePRPolicy{}, cfg.Agent.MergePR)
	assert.True(t, cfg.Agent.MergePR.BaseAllowed("main"), "no list: any base")

	cfg, err = Load(writeWorkflowAt(t, t.TempDir(),
		"agent:\n  merge_pr:\n    allowed_bases: [\"stack/*\", \" release \"]\n    blockers_first: true\n    same_parent: true\n    required_checks: [build, lint]\n"))
	require.NoError(t, err)
	p := cfg.Agent.MergePR
	assert.Equal(t, MergePRPolicy{AllowedBases: []string{"stack/*", "release"}, BlockersFirst: true, SameParent: true,
		RequiredChecks: []string{"build", "lint"}}, p)
	assert.True(t, p.BaseAllowed("stack/root"))
	assert.True(t, p.BaseAllowed("release"))
	assert.False(t, p.BaseAllowed("main"))
	assert.False(t, p.BaseAllowed("stack/a/b"), "* stops at /")
	assert.False(t, p.BaseAllowed(""))

	dir := t.TempDir()
	wf := writeWorkflowAt(t, dir, "")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "settings.jsonc"),
		[]byte(`{"agent": {"merge_pr": {"allowed_bases": ["stack/*"], "required_checks": ["build"]}}}`), 0o644))
	cfg, err = Load(wf)
	require.NoError(t, err)
	assert.Equal(t, MergePRPolicy{AllowedBases: []string{"stack/*"}, RequiredChecks: []string{"build"}}, cfg.Agent.MergePR,
		"the settings layer carries it too")

	for body, want := range map[string]string{
		"agent:\n  merge_pr: stack/*\n":                              "agent.merge_pr must be an object",
		"agent:\n  merge_pr:\n    allowed_bases: \"stack/*\"\n":      "agent.merge_pr.allowed_bases must be a list of strings",
		"agent:\n  merge_pr:\n    allowed_bases: [stack/*, 3]\n":     "agent.merge_pr.allowed_bases must be a list of strings",
		"agent:\n  merge_pr:\n    allowed_bases: [\"\"]\n":           "agent.merge_pr.allowed_bases has an empty entry",
		"agent:\n  merge_pr:\n    allowed_bases: [\"stack/[\"]\n":    "is not a valid glob",
		"agent:\n  merge_pr:\n    blockers_first: \"yes\"\n":         "agent.merge_pr.blockers_first must be true or false",
		"agent:\n  merge_pr:\n    same_parent: 1\n":                  "agent.merge_pr.same_parent must be true or false",
		"agent:\n  merge_pr:\n    required_checks: build\n":          "agent.merge_pr.required_checks must be a list of strings",
		"agent:\n  merge_pr:\n    required_checks: [build, \" \"]\n": "agent.merge_pr.required_checks has an empty entry",
	} {
		_, err := Load(writeWorkflowAt(t, t.TempDir(), body))
		require.ErrorContains(t, err, want, body)
	}
}
