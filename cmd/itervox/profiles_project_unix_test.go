//go:build unix

package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// quickstart's local profile joins the project-level profiles in the
// project file, never the local file that sets a profile key.
func TestQuickstartLocalProfileGoesToTheProjectFile(t *testing.T) {
	dir, wf, _ := quickstartGitHubProject(t, wantStateLabels)
	testProfileFileFields(t, dir, "coder")
	writeSettingsFile(t, config.ProjectSettingsPath(wf), `{"agent": {"profiles": {`+ppProfileJSON("coder")+`}}}`)
	local := `{"agent": {"profiles": {"coder": {"permission_mode": "acceptEdits"}}}}`
	writeSettingsFile(t, config.LocalSettingsPath(wf), local)

	var out strings.Builder
	require.Equal(t, 0, quickstart(quickstartOptions{Dir: dir, NoStart: true, Yes: true, ModelServer: fakeModelServer(t)}, strings.NewReader(""), &out), out.String())
	assert.Contains(t, out.String(), "added the `local` profile")
	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)), "the local file is not written")
	assert.ElementsMatch(t, []string{"coder", "local"}, ppKeys(settingsProfiles(t, wf)))
	assert.NotContains(t, settingsProfile(t, wf, "coder"), "permission_mode", "the local value is not copied")
}
