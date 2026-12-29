package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// agent.prompt_file, set in a settings file, makes that Markdown file the
// prompt template in place of WORKFLOW.md's body (relative to the project).
func TestPromptFileReplacesTheWorkflowBody(t *testing.T) {
	wf := layeredProject(t, "", "", `{"agent": {"prompt_file": "prompts/task.md"}}`)
	prompt := filepath.Join(filepath.Dir(wf), "prompts", "task.md")
	writeSettings(t, prompt, "\nWork on {{ issue.identifier }}.\n")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "Work on {{ issue.identifier }}.", cfg.PromptTemplate)
	assert.Equal(t, prompt, cfg.PromptFile)
	assert.NotEqual(t, [32]byte{}, cfg.PromptFileHash)
	assert.True(t, cfg.PromptFileShadowsBody, "the workflow's body is then unused")
	assert.Contains(t, config.PromptFileShadowsBodyMessage(cfg), prompt)

	_, body, err := config.MergedFrontMatter(wf)
	require.NoError(t, err)
	assert.Equal(t, "Work on {{ issue.identifier }}.", body, "export and import see the file's prompt")
	assert.Equal(t, config.LayerProject, explainByKey(t, wf)["agent.prompt_file"].Layer)
}

func TestNoPromptFileKeepsTheWorkflowBody(t *testing.T) {
	wf := layeredProject(t, "", "", "")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "Prompt.", cfg.PromptTemplate)
	assert.Empty(t, cfg.PromptFile)
	assert.False(t, cfg.PromptFileShadowsBody)
	assert.Empty(t, config.PromptFileShadowsBodyMessage(cfg))
}

// A prompt file that is missing, not a regular file or too big fails the
// load, naming the setting.
func TestPromptFileMustBeAReadableRegularFile(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(dir string)
		want  string
	}{
		"missing":   {func(string) {}, "agent.prompt_file"},
		"directory": {func(dir string) { require.NoError(t, os.MkdirAll(filepath.Join(dir, "prompts", "task.md"), 0o755)) }, "not a regular file"},
		"too large": {func(dir string) {
			writeSettings(t, filepath.Join(dir, "prompts", "task.md"), strings.Repeat("x", 1<<20+1))
		}, "larger than"},
	} {
		t.Run(name, func(t *testing.T) {
			wf := layeredProject(t, "", "", `{"agent": {"prompt_file": "prompts/task.md"}}`)
			tc.setup(filepath.Dir(wf))
			_, err := config.Load(wf)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "agent.prompt_file")
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}
