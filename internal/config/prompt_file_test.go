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

// The prompt file tells every agent what to do, as WORKFLOW.md's body does,
// so the default human lane holds a push that changes it the same way. A
// list the project sets replaces the default, prompt file and all, and a
// prompt file outside the project folder is never a lane pattern.
func TestDefaultHumanLaneCoversThePromptFile(t *testing.T) {
	wf := layeredProject(t, "", "", `{"agent": {"prompt_file": "prompts/task.md"}}`)
	writeSettings(t, filepath.Join(filepath.Dir(wf), "prompts", "task.md"), "Work.")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, append(append([]string{}, config.DefaultGuardrailHumanLane...), "prompts/task.md"), cfg.Guardrails.Lanes.Human)
	assert.Equal(t, cfg.Guardrails.Lanes.Human, config.DefaultHumanLaneFor(cfg.WorkflowPath, cfg.PromptFile))

	set := layeredProject(t, "", "", `{"agent": {"prompt_file": "prompts/task.md"}, "guardrails": {"lanes": {"human": [".github/**"]}}}`)
	writeSettings(t, filepath.Join(filepath.Dir(set), "prompts", "task.md"), "Work.")
	cfg, err = config.Load(set)
	require.NoError(t, err)
	assert.Equal(t, []string{".github/**"}, cfg.Guardrails.Lanes.Human)

	assert.Equal(t, config.DefaultGuardrailHumanLane, config.DefaultHumanLaneFor(wf, ""))
	assert.Equal(t, config.DefaultGuardrailHumanLane, config.DefaultHumanLaneFor(wf, filepath.Join(filepath.Dir(filepath.Dir(wf)), "shared", "task.md")), "outside the project folder")
	assert.Equal(t, config.DefaultGuardrailHumanLane, config.DefaultHumanLaneFor(wf, filepath.Join(filepath.Dir(wf), "prompts", "[draft].md")), "no literal pattern for it")
	root := config.DefaultHumanLaneFor(wf, filepath.Join(filepath.Dir(wf), "AGENTS.md"))
	assert.Equal(t, "/AGENTS.md", root[len(root)-1], "anchored at the root: a bare name would match at any depth")
}

// MergedSettings reads no prompt file: the migrations and writers that need
// only the settings do not fail on a prompt file that is missing (export,
// which needs the prompt, still does).
func TestMergedSettingsReadsNoPromptFile(t *testing.T) {
	wf := layeredProject(t, "", "", `{"agent": {"prompt_file": "prompts/task.md", "max_turns": 7}}`)
	merged, err := config.MergedSettings(wf)
	require.NoError(t, err)
	assert.EqualValues(t, 7, merged["agent"].(map[string]any)["max_turns"])
	_, _, err = config.MergedFrontMatter(wf)
	assert.ErrorContains(t, err, "agent.prompt_file")
}
