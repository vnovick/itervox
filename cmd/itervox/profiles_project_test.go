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
	require.NoError(t, probeConfigReload(wf))
	assert.Equal(t, "acceptEdits", withLocal.Agent.Profiles["coder"].PermissionMode, "the local value still applies on this machine")
	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	teammate, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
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
	require.NoError(t, probeConfigReload(wf))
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
	err := persistProjectAndLocal(wf,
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
	require.NoError(t, probeConfigReload(wf), "a project still loads")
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
	require.NoError(t, probeConfigReload(wf))

	_, err = importWorkflow(wf, false, time.Now())
	require.NoError(t, err)
	after, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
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
	require.NoError(t, probeConfigReload(wf))
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "secrets/**")
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "prompts/task.md", "the written list keeps the prompt file")
}

// A rename rewrites the references in each file that makes them, in that
// file's own value: the project file's reviewer and automations follow
// the renamed profile, and the local file, which sets only auto_review,
// gains nothing. A checkout without the local file still loads.
func TestProfileRenameRewritesEachFilesOwnReferences(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "reviewer", `, "coder", "reviewer")
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "automations", []any{
		map[string]any{"id": "nightly", "profile": "reviewer", "trigger": map[string]any{"type": "cron", "cron": "0 3 * * *"}},
	}))
	local := `{"agent": {"auto_review": true}}`
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(local), 0o644))

	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("review-bot", server.ProfileDef{Command: "claude", Enabled: true}, "reviewer"))

	assert.Equal(t, local, readString(t, config.LocalSettingsPath(wf)), "the local file gains no reviewer and no automations")
	data, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, "review-bot", yamlMap(data["agent"])["reviewer_profile"])
	assert.NotContains(t, yamlMap(data["agent"]), "auto_review", "auto_review is not copied from the local file")
	assert.Equal(t, "review-bot", yamlMap(data["automations"].([]any)[0])["profile"])
	assert.Equal(t, "nightly", yamlMap(data["automations"].([]any)[0])["id"], "the rest of the entry is kept")

	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	teammate, err := config.Load(wf)
	require.NoError(t, err, "a checkout without the local file loads")
	assert.Equal(t, "review-bot", teammate.Agent.ReviewerProfile)
}

// When the local file has its own automations list naming the profile, the
// rename rewrites it there too, and a delete removes the entries from both.
func TestProfileRenameAndDeleteRewriteALocalAutomationsList(t *testing.T) {
	wf := ppProject(t, "", "coder", "qa")
	entry := func(id, profile string) map[string]any {
		return map[string]any{"id": id, "profile": profile, "trigger": map[string]any{"type": "cron", "cron": "0 3 * * *"}}
	}
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "automations", []any{entry("team", "qa")}))
	require.NoError(t, config.SetSetting(config.LocalSettingsPath(wf), "automations", []any{entry("mine", "qa"), entry("other", "coder")}))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: true}, "qa"))
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, "tester", yamlMap(local["automations"].([]any)[0])["profile"])
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, "tester", yamlMap(project["automations"].([]any)[0])["profile"])

	a, _ = ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("tester"))
	local, err = config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.Len(t, local["automations"], 1, "the local entry naming it is removed, the other kept")
	project, err = config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Empty(t, project["automations"])
	require.NoError(t, probeConfigReload(wf))
}

// A reference only the user file makes is not the project's to rewrite: the
// rename is refused rather than leave it naming a profile that is gone.
func TestProfileRenameRefusesAReferenceOnlyTheUserFileMakes(t *testing.T) {
	wf := ppProject(t, "", "coder")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"automations": [{"id": "mine", "profile": "coder", "trigger": {"type": "cron", "cron": "0 3 * * *"}}]}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	a, _ := ppAdapter(t, wf)
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.UpsertProfile("dev", server.ProfileDef{Command: "claude", Enabled: true}, "coder"), "change them there first")
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)), "nothing written")
}

// A built-in profile declared as {} gets its command, backend, actions and
// prompt files from the embedded profile at load. An edit of its prompt and
// a rename write those out, so neither is lost at the next load.
func TestBuiltinProfileEditAndRenameKeepItsDefaults(t *testing.T) {
	wf := ppProject(t, "", "coder")
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "agent.profiles.merge-bot", map[string]any{}))
	a, orch := ppAdapter(t, wf)
	mb := orch.ProfilesCfg()["merge-bot"]
	def := server.ProfileDef{Command: mb.Command, Backend: mb.Backend, Enabled: true, AllowedActions: mb.AllowedActions, Soul: "# merge-bot, our way\n", SoulSet: true}
	require.NoError(t, a.UpsertProfile("merge-bot", def, "merge-bot"))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
	assert.Equal(t, "# merge-bot, our way", strings.TrimSpace(cfg.Agent.Profiles["merge-bot"].Soul), "the edited prompt is the one loaded")

	a, _ = ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("merger", server.ProfileDef{Command: mb.Command, Backend: mb.Backend, Enabled: true, AllowedActions: mb.AllowedActions}, "merge-bot"))
	cfg, err = config.Load(wf)
	require.NoError(t, err, "the renamed built-in still loads")
	assert.Equal(t, mb.Command, cfg.Agent.Profiles["merger"].Command)
	assert.Equal(t, mb.AllowedActions, cfg.Agent.Profiles["merger"].AllowedActions)
}

// A form field the local or user file sets for the profile wins over the
// project file, so changing it here is refused; changing another field is
// fine and does not write the overridden one.
func TestProfileSaveRefusesAFieldAnotherLayerSets(t *testing.T) {
	wf := ppProject(t, "", "coder")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"profiles": {"coder": {"command": "claude --model haiku"}}}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	assert.ErrorContains(t, a.UpsertProfile("coder", server.ProfileDef{Command: "claude --model sonnet", Enabled: true}, "coder"), "command is set in")
	require.NoError(t, a.UpsertProfile("coder", server.ProfileDef{Command: "claude --model haiku", Enabled: true, AllowedActions: []string{"comment"}}, "coder"))
	assert.Equal(t, "claude", settingsProfile(t, wf, "coder")["command"], "the local command is not copied")
}

// A running profile neither WORKFLOW.md nor the project file holds any more
// (removed there, waiting for a restart) cannot be edited: the save would
// bring it back as a partial entry.
func TestProfileSaveRefusesAProfileNoFileHolds(t *testing.T) {
	wf := ppProject(t, "", "coder", "qa")
	a, _ := ppAdapter(t, wf)
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(`{"agent": {"profiles": {`+ppProfileJSON("coder")+`}}}`), 0o644))
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude --model haiku", Enabled: true}, "qa"), "restart itervox")
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
}

// A "command: " prefix typed in the form is dropped, as the profile writer
// always did.
func TestProfileSaveDropsATypedCommandPrefix(t *testing.T) {
	wf := ppProject(t, "", "coder")
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("coder", server.ProfileDef{Command: "command: claude --model opus", Enabled: true}, "coder"))
	assert.Equal(t, "claude --model opus", settingsProfile(t, wf, "coder")["command"])
}

// A null entry in the local file declares nothing (the layers merge it as
// unset), so it does not block deleting the project's profile.
func TestProfileDeleteIgnoresALocalNull(t *testing.T) {
	wf := ppProject(t, "", "coder", "qa")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"profiles": {"qa": null}}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	assert.Equal(t, []string{"coder"}, ppKeys(settingsProfiles(t, wf)))
}

// A user file that holds a project-only key (written before it was refused,
// or by hand) can be repaired with `config unset --user`, outside a
// project too: the empty section the unset leaves sets nothing.
func TestConfigUnsetUserRepairsAProjectOnlyKey(t *testing.T) {
	home := t.TempDir()
	userFile := filepath.Join(home, ".itervox", "settings.jsonc")
	writeSettingsFile(t, userFile, `{"guardrails": {"enabled": false}}`)
	t.Setenv(config.UserSettingsEnv, userFile)
	t.Chdir(home)
	var out, errOut bytes.Buffer
	require.Equal(t, 0, configCmd([]string{"unset", "guardrails.enabled", "--user"}, &out, &errOut), errOut.String())
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(ppWorkflow), 0o644))
	require.NoError(t, probeConfigReload(wf), "the empty section left behind sets nothing")
}

// Deleting the reviewer clears it in each file that names it, and turns off
// an auto_review the local file sets, so neither checkout is left reviewing
// with a profile that is gone.
func TestProfileDeleteOfTheReviewerClearsItInEachFile(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "reviewer", `, "coder", "reviewer")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"auto_review": true}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("reviewer"))
	withLocal, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
	assert.Empty(t, withLocal.Agent.ReviewerProfile)
	assert.False(t, withLocal.Agent.AutoReview, "the local auto_review is turned off")
	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	teammate, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
	assert.Empty(t, teammate.Agent.ReviewerProfile)
}

// WORKFLOW.md's legacy schedules section takes over whenever the merged
// automations list is empty, so a save cannot rewrite it safely beside
// another file's list: a rename of a profile it names is refused, and
// nothing is written.
func TestProfileRenameRefusesALegacySchedulesReference(t *testing.T) {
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
schedules:
  - id: nightly
    cron: "0 3 * * *"
    profile: qa
---

Prompt.
`), 0o644))
	testProfileFileFields(t, dir, "qa")
	writeSettingsFile(t, config.ProjectSettingsPath(wf), `{"agent": {"profiles": {`+ppProfileJSON("qa")+`}}}`)
	a, _ := ppAdapter(t, wf)
	workflowBefore, projectBefore := readString(t, wf), readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: true}, "qa"), "legacy schedules")
	assert.Equal(t, workflowBefore, readString(t, wf))
	assert.Equal(t, projectBefore, readString(t, config.ProjectSettingsPath(wf)))
}

// The team's file changes only for its own values: deleting the profile the
// local file chose as reviewer drops that choice from the local file, and
// the project's reviewer and auto_review stay as they are.
func TestProfileDeleteOfALocalReviewerLeavesTheTeamFile(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "coder", "auto_review": true, `, "coder", "qa")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "qa"}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, "coder", yamlMap(project["agent"])["reviewer_profile"])
	assert.Equal(t, true, yamlMap(project["agent"])["auto_review"], "the team keeps auto review")
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(local["agent"]), "reviewer_profile", "the local choice is dropped, so the team's shows through")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
	assert.Equal(t, "coder", cfg.Agent.ReviewerProfile)
}

// Deleting the team's reviewer while the local file chose another drops it
// from the project file; this machine keeps its own reviewer.
func TestProfileDeleteOfTheTeamReviewerUnderALocalChoice(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", `, "coder", "qa")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "coder"}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(project["agent"]), "reviewer_profile")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, probeConfigReload(wf))
	assert.Equal(t, "coder", cfg.Agent.ReviewerProfile)
	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	require.NoError(t, probeConfigReload(wf), "a checkout without the local file loads")
}

// A rename that also disables the profile cannot carry the reviewer along
// (the load refuses a disabled reviewer): it is dropped instead.
func TestProfileRenameAndDisableDropsTheReviewer(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", `, "coder", "qa")
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: false}, "qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(project["agent"]), "reviewer_profile")
	require.NoError(t, probeConfigReload(wf))
}

// auto_review on in the user file, the reviewer only in the local file:
// deleting it turns auto review off in the local file, this machine's own,
// and the team's file is not written for it.
func TestProfileDeleteTurnsOffAutoReviewOnThisMachineOnly(t *testing.T) {
	wf := ppProject(t, "", "coder", "qa")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"agent": {"auto_review": true}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "qa"}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(project["agent"]), "auto_review")
	assert.NotContains(t, yamlMap(project["agent"]), "reviewer_profile")
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, false, yamlMap(local["agent"])["auto_review"])
	require.NoError(t, probeConfigReload(wf))
}

// agent.deps_analyzer_profile follows a rename and goes with a delete, in
// the file and in the running config.
func TestProfileRenameAndDeleteFollowTheDepsAnalyzer(t *testing.T) {
	wf := ppProject(t, `"deps_analyzer_profile": "qa", `, "coder", "qa")
	a, orch := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("analyzer", server.ProfileDef{Command: "claude", Enabled: true}, "qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, "analyzer", yamlMap(project["agent"])["deps_analyzer_profile"])
	assert.Equal(t, "analyzer", orch.DepsAnalyzerProfileCfg())
	require.NoError(t, probeConfigReload(wf))

	require.NoError(t, a.DeleteProfile("analyzer"))
	project, err = config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(project["agent"]), "deps_analyzer_profile")
	assert.Empty(t, orch.DepsAnalyzerProfileCfg())
	require.NoError(t, probeConfigReload(wf))
}

// A refused save writes nothing: not the prompt files, and no folder for a
// refused rename's new name.
func TestRefusedProfileSaveWritesNoPromptFiles(t *testing.T) {
	wf := ppProject(t, "", "coder")
	dir := filepath.Dir(wf)
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"profiles": {"coder": {"command": "claude --model haiku"}}}}`), 0o644))
	soul := filepath.Join(dir, ".itervox", "agents", "coder", "SOUL.md")
	before := readString(t, soul)
	a, _ := ppAdapter(t, wf)
	require.Error(t, a.UpsertProfile("coder", server.ProfileDef{Command: "claude --model sonnet", Enabled: true, Soul: "# rewritten\n", SoulSet: true}, "coder"))
	assert.Equal(t, before, readString(t, soul), "the prompt file is untouched")
	require.Error(t, a.UpsertProfile("dev", server.ProfileDef{Command: "claude --model haiku", Enabled: true}, "coder"))
	assert.NoDirExists(t, filepath.Join(dir, ".itervox", "agents", "dev"))
}

// A user file holding two project-only keys can be repaired one unset at a
// time: an unset adds nothing, so it is not checked.
func TestConfigUnsetUserRepairsTwoProjectOnlyKeys(t *testing.T) {
	home := t.TempDir()
	userFile := filepath.Join(home, ".itervox", "settings.jsonc")
	writeSettingsFile(t, userFile, `{"guardrails": {"enabled": false}, "sessions": {"tmux_control": true}}`)
	t.Setenv(config.UserSettingsEnv, userFile)
	t.Chdir(home)
	for _, key := range []string{"guardrails.enabled", "sessions.tmux_control"} {
		var out, errOut bytes.Buffer
		require.Equal(t, 0, configCmd([]string{"unset", key, "--user"}, &out, &errOut), errOut.String())
	}
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte(ppWorkflow), 0o644))
	require.NoError(t, probeConfigReload(wf))
}

// A reviewer only the user file names is not the project's to rewrite: a
// rename or disable of it is refused rather than leave it naming a profile
// that is gone or disabled.
func TestProfileRenameRefusesAReviewerOnlyTheUserFileNames(t *testing.T) {
	wf := ppProject(t, "", "coder", "qa")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"agent": {"reviewer_profile": "qa"}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	a, _ := ppAdapter(t, wf)
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: true}, "qa"), "change it there first")
	assert.ErrorContains(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude", Enabled: false}, "qa"), "change it there first")
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
}

// A plain edit of the deps-analyzer profile (no rename, still enabled)
// leaves the running deps analyzer as it is.
func TestProfileEditKeepsTheRunningDepsAnalyzer(t *testing.T) {
	wf := ppProject(t, `"deps_analyzer_profile": "qa", `, "coder", "qa")
	a, orch := ppAdapter(t, wf)
	require.Equal(t, "qa", orch.DepsAnalyzerProfileCfg())
	require.NoError(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude --model haiku", Enabled: true}, "qa"))
	assert.Equal(t, "qa", orch.DepsAnalyzerProfileCfg())
	require.NoError(t, probeConfigReload(wf))
}

// After a delete, the running reviewer, auto_review and deps analyzer are
// what the files give, as the next reload loads them.
func TestProfileDeleteSetsTheRunningReviewerFromTheFiles(t *testing.T) {
	t.Run("the team's reviewer shows through a deleted local one", func(t *testing.T) {
		wf := ppProject(t, `"reviewer_profile": "coder", "auto_review": true, "deps_analyzer_profile": "coder", `, "coder", "qa")
		require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "qa", "deps_analyzer_profile": "qa"}}`), 0o644))
		a, orch := ppAdapter(t, wf)
		reviewer, auto := orch.ReviewerCfg()
		require.Equal(t, []any{"qa", true, "qa"}, []any{reviewer, auto, orch.DepsAnalyzerProfileCfg()})
		require.NoError(t, a.DeleteProfile("qa"))
		reviewer, auto = orch.ReviewerCfg()
		assert.Equal(t, []any{"coder", true, "coder"}, []any{reviewer, auto, orch.DepsAnalyzerProfileCfg()})
		require.NoError(t, probeConfigReload(wf))
	})
	t.Run("the team's auto review goes with the team's reviewer", func(t *testing.T) {
		wf := ppProject(t, `"reviewer_profile": "qa", "auto_review": true, `, "coder", "qa")
		require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "coder"}}`), 0o644))
		a, orch := ppAdapter(t, wf)
		require.NoError(t, a.DeleteProfile("qa"))
		reviewer, auto := orch.ReviewerCfg()
		assert.Equal(t, "coder", reviewer)
		assert.False(t, auto, "the project file turned auto review off, so this machine's reload would too")
		cfg, err := config.Load(wf)
		require.NoError(t, err)
		assert.Equal(t, []any{cfg.Agent.ReviewerProfile, cfg.Agent.AutoReview}, []any{reviewer, auto})
		require.NoError(t, probeConfigReload(wf))
	})
}

// agent.reviewer_profiles (the reviewer chain) is load-time, so a rename,
// delete or disable of a profile a list names is refused, and nothing is
// written.
func TestProfileChangesRefuseAReviewerListThatNamesTheProfile(t *testing.T) {
	wf := ppProject(t, `"reviewer_profiles": ["qa", "coder"], `, "coder", "qa", "other")
	a, _ := ppAdapter(t, wf)
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: true}, "qa"), "agent.reviewer_profiles")
	assert.ErrorContains(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude", Enabled: false}, "qa"), "agent.reviewer_profiles")
	assert.ErrorContains(t, a.DeleteProfile("qa"), "agent.reviewer_profiles")
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
	require.NoError(t, a.DeleteProfile("other"), "a profile no list names is deleted")

	local := ppProject(t, "", "coder", "qa")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(local), []byte(`{"agent": {"reviewer_profiles": ["qa"]}}`), 0o644))
	b, _ := ppAdapter(t, local)
	assert.ErrorContains(t, b.DeleteProfile("qa"), config.LocalSettingsPath(local))
}

// Inside a project, a user file holding two project-only keys keeps the
// project from loading; each unset is kept, so the file can be repaired one
// key at a time.
func TestConfigUnsetUserRepairsTwoProjectOnlyKeysInAProject(t *testing.T) {
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	writeSettingsFile(t, userFile, `{"guardrails": {"enabled": false}, "sessions": {"tmux_control": true}}`)
	wf := ppProject(t, "", "coder")
	t.Setenv(config.UserSettingsEnv, userFile)
	t.Chdir(filepath.Dir(wf))
	_, err := config.Load(wf)
	require.Error(t, err, "the project does not load with the user file as it is")

	var out, errOut bytes.Buffer
	require.Equal(t, 0, configCmd([]string{"unset", "guardrails.enabled", "--user"}, &out, &errOut), errOut.String())
	assert.Contains(t, errOut.String(), "still does not load")
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, configCmd([]string{"unset", "sessions.tmux_control", "--user"}, &out, &errOut), errOut.String())
	assert.NotContains(t, errOut.String(), "still does not load")
	require.NoError(t, probeConfigReload(wf))

	// A change that breaks a project that loads is still undone.
	errOut.Reset()
	assert.Equal(t, 1, configCmd([]string{"set", "sessions.tmux_control", "true", "--user"}, &out, &errOut))
	require.NoError(t, probeConfigReload(wf))

	// Only an unset is kept in a project that does not load: a set there is
	// still undone.
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {`), 0o644))
	project := readString(t, config.ProjectSettingsPath(wf))
	errOut.Reset()
	assert.Equal(t, 1, configCmd([]string{"set", "agent.max_turns", "7"}, &out, &errOut))
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
}

// The files are written before the running values are read back: when the
// saved files do not load (here a user file the load refuses), the save
// still succeeds and the running reviewer follows the profile by name.
func TestProfileRenameSucceedsWhenTheSavedFilesDoNotLoad(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "deps_analyzer_profile": "qa", `, "coder", "qa")
	a, orch := ppAdapter(t, wf)
	notified := 0
	a.notify = func() { notified++ }
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"guardrails": {"enabled": false}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	require.NoError(t, a.UpsertProfile("tester", server.ProfileDef{Command: "claude", Enabled: true}, "qa"))
	reviewer, _ := orch.ReviewerCfg()
	assert.Equal(t, "tester", reviewer)
	assert.Equal(t, "tester", orch.DepsAnalyzerProfileCfg())
	assert.Equal(t, 1, notified)
}

// Deleting the project's reviewer can uncover the user file's, which may
// name a profile this project does not have: this machine's local file
// hides it (and turns the user's auto review off here), so this machine's
// next reload still loads. A user value that nothing removed uncovered is
// left alone.
func TestProfileDeleteHidesAUserValueThisProjectLacks(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "deps_analyzer_profile": "qa", `, "coder", "qa", "other")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"agent": {"reviewer_profile": "elsewhere", "auto_review": true, "deps_analyzer_profile": "elsewhere"}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	a, orch := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	agent := yamlMap(local["agent"])
	assert.Equal(t, "", agent["reviewer_profile"])
	assert.Equal(t, "", agent["deps_analyzer_profile"])
	assert.Equal(t, false, agent["auto_review"])
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.NotContains(t, yamlMap(project["agent"]), "reviewer_profile")
	require.NoError(t, probeConfigReload(wf))
	reviewer, auto := orch.ReviewerCfg()
	assert.Equal(t, []any{"", false, ""}, []any{reviewer, auto, orch.DepsAnalyzerProfileCfg()})

	// Already in effect before the save, nothing uncovered it: left alone.
	other := ppProject(t, "", "coder", "spare")
	t.Setenv(config.UserSettingsEnv, userFile)
	b, _ := ppAdapter(t, other)
	require.NoError(t, b.DeleteProfile("spare"))
	assert.NoFileExists(t, config.LocalSettingsPath(other))
}

// Only the reviewer lists that apply refuse a change: a list a higher
// layer's list replaces does not, and a null in the local file sets no list,
// so the user file's list still applies.
func TestReviewerListRefusalOnlyForListsThatApply(t *testing.T) {
	wf := ppProject(t, `"reviewer_profiles": ["coder"], `, "coder", "qa")
	withList := strings.Replace(ppWorkflow, "agent:\n  command: claude\n", "agent:\n  command: claude\n  reviewer_profiles: [qa]\n", 1)
	require.NotEqual(t, ppWorkflow, withList)
	require.NoError(t, os.WriteFile(wf, []byte(withList), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"), "the front matter's list is replaced by the project file's")
	require.NoError(t, probeConfigReload(wf))

	nulled := ppProject(t, "", "coder", "qa")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"agent": {"reviewer_profiles": ["qa"]}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(nulled), []byte(`{"agent": {"reviewer_profiles": null}}`), 0o644))
	b, _ := ppAdapter(t, nulled)
	assert.ErrorContains(t, b.DeleteProfile("qa"), userFile)
}

// A profile that was already disabled has nothing naming it that a save
// must change, so editing it is never refused by a reviewer list.
func TestEditingADisabledProfileIsNotRefusedByAReviewerList(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "coder", "reviewer_profiles": ["qa", "coder"], `, "coder", "qa")
	project := readString(t, config.ProjectSettingsPath(wf))
	disabled := strings.Replace(project, `"qa": {"command": "claude",`, `"qa": {"command": "claude", "enabled": false,`, 1)
	require.NotEqual(t, project, disabled)
	require.NoError(t, os.WriteFile(config.ProjectSettingsPath(wf), []byte(disabled), 0o644))
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.UpsertProfile("qa", server.ProfileDef{Command: "claude --model haiku", Enabled: false}, "qa"))
	assert.ErrorContains(t, a.DeleteProfile("qa"), "agent.reviewer_profiles", "a delete still changes the chain")
}

// A reviewer_profile left empty takes the first entry of the reviewer list
// in effect. Deleting the project's reviewer can so give this machine the
// user file's list entry, naming a profile this project lacks: the local
// file hides the user's list (and the user's own reviewer) here.
func TestProfileDeleteHidesAUserReviewerListThisProjectLacks(t *testing.T) {
	for name, user := range map[string]string{
		"list only":            `{"agent": {"reviewer_profiles": ["elsewhere"]}}`,
		"list and reviewer":    `{"agent": {"reviewer_profiles": ["elsewhere"], "reviewer_profile": "elsewhere"}}`,
		"list and auto review": `{"agent": {"reviewer_profiles": ["elsewhere"], "auto_review": true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			wf := ppProject(t, `"reviewer_profile": "qa", `, "coder", "qa")
			userFile := filepath.Join(t.TempDir(), "settings.jsonc")
			require.NoError(t, os.WriteFile(userFile, []byte(user), 0o644))
			t.Setenv(config.UserSettingsEnv, userFile)
			a, orch := ppAdapter(t, wf)
			require.NoError(t, a.DeleteProfile("qa"))
			local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
			require.NoError(t, err)
			assert.Equal(t, []any{}, yamlMap(local["agent"])["reviewer_profiles"])
			require.NoError(t, probeConfigReload(wf))
			reviewer, auto := orch.ReviewerCfg()
			assert.Equal(t, []any{"", false}, []any{reviewer, auto})
		})
	}
}

// A reviewer the team's list gives (once the reviewer it names is deleted)
// counts: the team's auto review stays on.
func TestProfileDeleteKeepsAutoReviewWhenAListGivesAReviewer(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "auto_review": true, "reviewer_profiles": ["coder"], `, "coder", "qa")
	a, orch := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	agent := yamlMap(project["agent"])
	assert.NotContains(t, agent, "reviewer_profile")
	assert.Equal(t, true, agent["auto_review"])
	require.NoError(t, probeConfigReload(wf))
	reviewer, auto := orch.ReviewerCfg()
	assert.Equal(t, []any{"coder", true}, []any{reviewer, auto})
}

// When the team's list would give the project a reviewer it does not have,
// the delete is refused and nothing is written.
func TestProfileDeleteRefusesWhenTheTeamListWouldGiveAMissingReviewer(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "reviewer_profiles": ["gone"], `, "coder", "qa")
	a, _ := ppAdapter(t, wf)
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.DeleteProfile("qa"), `"gone"`)
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
	assert.NoFileExists(t, config.LocalSettingsPath(wf))

	// Refused for the team even when this machine's own reviewer hides the
	// team's list here.
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"reviewer_profile": "coder"}}`), 0o644))
	b, _ := ppAdapter(t, wf)
	assert.ErrorContains(t, b.DeleteProfile("qa"), config.ProjectSettingsPath(wf))
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
}

// The team's list is checked against the team's profiles: a profile only
// this machine's local file declares does not count, so a delete that
// would give the team that reviewer is refused, though this machine loads.
func TestProfileDeleteRefusesWhenTheTeamListWouldGiveALocalOnlyProfile(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "reviewer_profiles": ["mine"], `, "coder", "qa")
	testProfileFileFields(t, filepath.Dir(wf), "mine")
	require.NoError(t, os.WriteFile(config.LocalSettingsPath(wf), []byte(`{"agent": {"profiles": {`+ppProfileJSON("mine")+`}}}`), 0o644))
	a, _ := ppAdapter(t, wf)
	project := readString(t, config.ProjectSettingsPath(wf))
	assert.ErrorContains(t, a.DeleteProfile("qa"), `"mine"`)
	assert.Equal(t, project, readString(t, config.ProjectSettingsPath(wf)))
}

// A blank reviewer_profile (" ") is kept as written by the load, which then
// promotes no list entry: it gives no reviewer. Deleting the project's
// reviewer under one in the user file turns this machine's auto review off,
// though the team's list still gives the team a reviewer.
func TestProfileDeleteUnderABlankUserReviewer(t *testing.T) {
	wf := ppProject(t, `"reviewer_profile": "qa", "auto_review": true, "reviewer_profiles": ["coder"], `, "coder", "qa")
	userFile := filepath.Join(t.TempDir(), "settings.jsonc")
	require.NoError(t, os.WriteFile(userFile, []byte(`{"agent": {"reviewer_profile": " "}}`), 0o644))
	t.Setenv(config.UserSettingsEnv, userFile)
	a, _ := ppAdapter(t, wf)
	require.NoError(t, a.DeleteProfile("qa"))
	local, err := config.ReadSettingsFile(config.LocalSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, false, yamlMap(local["agent"])["auto_review"])
	project, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	assert.Equal(t, true, yamlMap(project["agent"])["auto_review"], "the team's list still gives the team a reviewer")
	require.NoError(t, probeConfigReload(wf))
	t.Setenv(config.UserSettingsEnv, "off")
	require.NoError(t, os.Rename(config.LocalSettingsPath(wf), config.LocalSettingsPath(wf)+".mine"))
	require.NoError(t, probeConfigReload(wf), "the team's files load on their own")
}
