package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

const ppWorkflow = `---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
---

Prompt.
`

func ppProfileJSON(name string) string {
	return `"` + name + `": {"command": "claude", "soul_file": ".itervox/agents/` + name + `/SOUL.md", "instructions_file": ".itervox/agents/` + name + `/INSTRUCTIONS.md"}`
}

// ppProject writes a project whose profiles (names) live in the project
// settings file, with extra JSON members in its agent section.
func ppProject(t *testing.T, agentExtra string, names ...string) string {
	t.Helper()
	t.Setenv(config.UserSettingsEnv, "off")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(ppWorkflow), 0o644))
	profiles := ""
	for i, n := range names {
		testProfileFileFields(t, dir, n)
		if i > 0 {
			profiles += ", "
		}
		profiles += ppProfileJSON(n)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"agent": {`+agentExtra+`"profiles": {`+profiles+`}}}`), 0o644))
	return wf
}

func ppAdapter(t *testing.T, wf string) (*orchestratorAdapter, *orchestrator.Orchestrator) {
	t.Helper()
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil)
	return &orchestratorAdapter{orch: orch, cfg: cfg, tr: mt, workflowPath: wf, notify: func() {}}, orch
}

func ppKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func ppNames(m map[string]config.AgentProfile) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A profile save writes the profiles to the project settings file even
// when the gitignored local file sets one of their keys: before, the whole
// profile set moved to the local file, and a teammate's checkout had none.
// The local file's own value is never copied into the team's file.
func TestProfileSaveWritesTheProjectFileWhenTheLocalFileSetsAProfileKey(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(`---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: key
  project_slug: proj
agent:
  command: claude
  profiles:
    coder:
      command: claude
`+testProfileFileFields(t, dir, "coder")+`    qa:
      command: claude
`+testProfileFileFields(t, dir, "qa")+`---

Prompt.
`), 0o644))
	local := `{"agent": {"profiles": {"coder": {"permission_mode": "acceptEdits"}}}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))

	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("pm", server.ProfileDef{Command: "claude", Enabled: true}, ""))

	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)), "the local file is not written")
	assert.ElementsMatch(t, []string{"coder", "pm", "qa"}, ppKeys(settingsProfiles(t, wf)), "every team profile is in the project file")
	assert.NotContains(t, settingsProfile(t, wf, "coder"), "permission_mode", "the local file's value stays in the local file")
	assert.NotContains(t, frontMatterAgent(t, wf), "profiles")

	withLocal, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "acceptEdits", withLocal.Agent.Profiles["coder"].PermissionMode, "the local value still applies on this machine")
	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	teammate, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"coder", "pm", "qa"}, ppNames(teammate.Agent.Profiles), "a checkout without the local file has every profile")
}

// Rename and delete change the project file, so the old name and the
// deleted profile do not come back at the next load, while the reviewer
// the rename carries goes to the local file that already sets the
// reviewer settings.
func TestProfileRenameAndDeleteChangeTheProjectFile(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "reviewer", `, "coder", "reviewer", "qa")
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "agent.profiles.reviewer.create_issue_labels", []any{"repo:web"}))
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"auto_review": true, "profiles": {"coder": {"permission_mode": "acceptEdits"}}}}`), 0o644))

	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("review-bot", server.ProfileDef{Command: "claude", Enabled: true}, "reviewer"))
	require.NoError(t, a.DeleteProfile("qa"))

	re, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, []string{"coder", "review-bot"}, ppNames(re.Agent.Profiles), "neither the old name nor the deleted profile comes back")
	assert.Equal(t, "review-bot", re.Agent.ReviewerProfile)
	assert.Equal(t, []any{"repo:web"}, settingsProfile(t, wf, "review-bot")["create_issue_labels"], "the rename keeps what the form does not edit")
}

// An edit saved from the Settings page's JSON view applies at the next
// restart, so the running profiles are stale until then; a later save from
// the Agents page keeps it, whether it saves another profile or this one.
func TestProfileSaveKeepsAJSONViewEdit(t *testing.T) {
	wf := ppProject(t, "", "coder")
	a, _ := ppAdapter(t, wf)
	view := readSettingsLayerView(wf, config.LayerProject)
	raw := `{"agent": {"profiles": {"coder": {"command": "claude --model opus", "soul_file": ".itervox/agents/coder/SOUL.md", "instructions_file": ".itervox/agents/coder/INSTRUCTIONS.md"}}}}`
	res, err := a.SaveSettingsLayer(config.LayerProject, server.SettingsLayerSaveRequest{BaseVersion: view.Version, Raw: &raw})
	require.NoError(t, err)
	require.Contains(t, res.RestartRequired, "agent.profiles", "the JSON view's profile edit waits for a restart")

	require.NoError(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude", Enabled: true}, ""))
	assert.Equal(t, "claude --model opus", settingsProfile(t, wf, "coder")["command"], "another profile's save keeps it")

	// The form, showing the running (stale) command, changes only the
	// allowed actions: the command is not written back.
	require.NoError(t, a.UpsertProfile("coder", server.ProfileDef{Command: "claude", Enabled: true, AllowedActions: []string{"comment"}}, "coder"))
	coder := settingsProfile(t, wf, "coder")
	assert.Equal(t, "claude --model opus", coder["command"], "a field the save did not change keeps the file's value")
	assert.Equal(t, []any{"comment"}, coder["allowed_actions"], "the field it changed is written")
}

// A profile the local or user settings file declares cannot be deleted,
// renamed or edited from the dashboard, which writes the project file
// only: it would stay set there. Nothing is written.
func TestProfileSaveRefusesProfilesAnotherLayerDeclares(t *testing.T) {
	wf := ppProject(t, "", "coder")
	testProfileFileFields(t, filepath.Dir(wf), "mine")
	local := `{"agent": {"profiles": {` + ppProfileJSON("mine") + `, "coder": {"permission_mode": "acceptEdits"}}}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))
	project := readString(t, config.ProjectSettingsPath(wf))
	a, _ := ppAdapter(t, wf)

	assert.ErrorContains(t, a.DeleteProfile("mine"), "settings.local.jsonc")
	assert.ErrorContains(t, a.UpsertProfile("yours", server.ProfileDef{Command: "claude", Enabled: true}, "mine"), "settings.local.jsonc")
	assert.ErrorContains(t, a.UpsertProfile("mine", server.ProfileDef{Command: "codex", Enabled: true}, "mine"), "edit it there")
	assert.ErrorContains(t, a.UpsertProfile("coder2", server.ProfileDef{Command: "claude", Enabled: true}, "coder"), "rename or remove it there first", "the old name would come back from the local file")
	assert.ErrorContains(t, a.DeleteProfile("coder"), "settings.local.jsonc")

	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)))
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))

	// A project profile the local file only tunes can still be edited.
	require.NoError(t, a.UpsertProfile("coder", server.ProfileDef{Command: "claude --model haiku", Enabled: true}, "coder"))
	assert.Equal(t, "claude --model haiku", settingsProfile(t, wf, "coder")["command"])
}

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

// A profile save whose other settings go to the local file writes that file
// first; when the project file then cannot be written, the local file is
// put back as it was.
func TestProfileSaveSplitPutsTheLocalFileBackWhenTheProjectWriteFails(t *testing.T) {
	wf := ppProject(t, "", "coder")
	local := `{"agent": {"auto_review": true}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))
	require.NoError(t, os.Remove(config.ProjectSettingsPath(wf)))
	require.NoError(t, os.Mkdir(config.ProjectSettingsPath(wf), 0o755)) // cannot be written as a file
	err := persistSettingsSplit(wf,
		[]setting{{Key: "agent.profiles", Value: map[string]any{"coder": map[string]any{"command": "claude"}}}},
		[]setting{{Key: "agent.auto_review", Value: false}})
	require.Error(t, err)
	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)), "the local file is put back")
}

// `itervox config set --user` outside a project has no load to refuse a
// project-only key, so it checks the user file itself: the change is not
// made, and projects keep loading.
func TestConfigSetUserRefusesProjectOnlyKeysOutsideAProject(t *testing.T) {
	home := t.TempDir()
	userFile := filepath.Join(home, ".itervox", "settings.jsonc")
	t.Setenv(config.UserSettingsEnv, userFile)
	t.Chdir(home) // no WORKFLOW.md here
	for _, key := range []string{"guardrails.enabled", "sessions.tmux_control"} {
		var out, errOut bytes.Buffer
		assert.Equal(t, 1, configCmd([]string{"set", key, "false", "--user"}, &out, &errOut), key)
		assert.Contains(t, errOut.String(), "cannot be set in the user settings file", key)
	}
	if data, err := config.ReadSettingsFile(userFile); err == nil {
		assert.False(t, config.SettingsDataSets(data, "guardrails"), "nothing was written")
		assert.False(t, config.SettingsDataSets(data, "sessions.tmux_control"))
	}
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(ppWorkflow), 0o644))
	_, err := config.Load(wf)
	assert.NoError(t, err, "a project still loads")
}

// init --from-omp adds restricted folders to the human lane only where the
// list in effect lives: a list the local file sets wins over the project's,
// so the import writes none and says where to add them instead of reporting
// patterns that would never apply.
func TestInitFromOmpLeavesALocalHumanLaneAlone(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	local := `{"guardrails": {"lanes": {"human": [".github/**"]}}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Fresh: true}, &out))
	assert.Contains(t, out.String(), "not added: "+config.LocalSettingsPath(wf)+" sets guardrails.lanes.human")
	assert.Contains(t, out.String(), "and 0 lane pattern(s) to "+config.ProjectSettingsPath(wf))
	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)))
	data, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.False(t, config.SettingsDataSets(data, "guardrails.lanes.human"), "no list the local one shadows")
}

// import merges WORKFLOW.md's profiles with the project file's instead of
// replacing them, the file's entries winning as at load: the profiles split
// between the two files are all kept.
func TestImportMergesProfilesWithTheSettingsFile(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	t.Setenv("LINEAR_API_KEY", "k")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(`---
itervox_schema_version: 2
tracker:
  kind: linear
  api_key: $LINEAR_API_KEY
  project_slug: proj
agent:
  command: claude
  deps_analyzer_profile: deps-analyzer
  profiles:
    implementer:
      command: claude
`+testProfileFileFields(t, dir, "implementer")+`    qa:
      command: claude --model haiku
`+testProfileFileFields(t, dir, "qa")+`---

Prompt.
`), 0o644))
	testProfileFileFields(t, dir, "deps-analyzer")
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"agent": {"profiles": {`+ppProfileJSON("qa")+`, `+ppProfileJSON("deps-analyzer")+`}}}`), 0o644))
	before, err := config.Load(wf)
	require.NoError(t, err)

	_, err = importWorkflow(wf, false, time.Now())
	require.NoError(t, err)
	after, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, ppNames(before.Agent.Profiles), ppNames(after.Agent.Profiles), "no profile is lost")
	assert.Equal(t, before.Agent.Profiles["qa"].Command, after.Agent.Profiles["qa"].Command, "the file's entry still wins")
	assert.NotContains(t, frontMatterAgent(t, wf), "profiles")
}

// init --update decides whether the deps-analyzer profile is missing from
// every layer, without reading the prompt file (a missing one used to make
// it fall back to WORKFLOW.md alone and scaffold over a customised profile
// in the settings file), and never replaces an entry the project file has.
func TestInitUpdateNeverScaffoldsOverAProfileInTheSettingsFile(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(ppWorkflow), 0o644))
	testProfileFileFields(t, dir, "deps-analyzer")
	require.NoError(t, os.MkdirAll(filepath.Dir(config.ProjectSettingsPath(wf)), 0o755))
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"agent": {"prompt_file": "prompts/task.md", "deps_analyzer_profile": "deps-analyzer", "profiles": {"deps-analyzer": {"command": "codex --model o3", "backend": "codex", "soul_file": ".itervox/agents/deps-analyzer/SOUL.md", "instructions_file": ".itervox/agents/deps-analyzer/INSTRUCTIONS.md"}}}}`), 0o644))
	res, err := migrateWorkflowToSchema2(wf, false, time.Now()) // prompts/task.md does not exist
	require.NoError(t, err)
	assert.Equal(t, "codex --model o3", settingsProfile(t, wf, "deps-analyzer")["command"])
	assert.NotContains(t, res.Profiles, initDepsAnalyzerProfileName, "nothing is scaffolded: the profile exists")

	// A null in the local file does not hide it either: the layers merge
	// a null as unset.
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"profiles": {"deps-analyzer": null}}}`), 0o644))
	_, err = migrateWorkflowToSchema2(wf, true, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "codex --model o3", settingsProfile(t, wf, "deps-analyzer")["command"])
}

// When only the gitignored local file sets a profile key, the deps-analyzer
// scaffold still goes to the project file: the committed
// agent.deps_analyzer_profile names it.
func TestInitUpdateScaffoldsTheDepsAnalyzerIntoTheProjectFile(t *testing.T) {
	wf := ppProject(t, "", "coder")
	local := `{"agent": {"profiles": {"coder": {"permission_mode": "acceptEdits"}}}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))
	_, err := migrateWorkflowToSchema2(wf, false, time.Now())
	require.NoError(t, err)
	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)))
	assert.Contains(t, settingsProfiles(t, wf), initDepsAnalyzerProfileName)
}

// The import writes the human lane out whole when it adds a restricted
// folder; with a prompt file, the project's default list it starts from
// includes it, so the written list keeps holding it for a person.
func TestInitFromOmpKeepsThePromptFileInTheLane(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	writeSettingsFile(t, filepath.Join(project, "prompts", "task.md"), "Work.")
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "agent.prompt_file", "prompts/task.md"))
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Fresh: true}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "secrets/**")
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "prompts/task.md", "the written list keeps the prompt file")
}
