package main

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/skills"
)

// The fixtures below follow shapes from Oh My Pi's (omp) own docs:
//   - agents: docs/task-agent-discovery.md ("Agent definition shape", the
//     role-backed `reviewer` with `model: "@review"`; `model` as a list;
//     `main`/`sub` reserved);
//   - modelRoles with `@role` values and `:high` suffixes: docs/models.md
//     ("Role aliases and settings");
//   - commands with `description` frontmatter and `$ARGUMENTS`:
//     docs/slash-command-internals.md (the `sitrep` example);
//   - tools.approvalMode / tools.restrictedFolders: docs/approval-mode.md.

const ompTestSecret = "sk-ant-api03-" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// writeOmpFixture writes a project .omp/ directory.
func writeOmpFixture(t *testing.T, project string) {
	t.Helper()
	omp := filepath.Join(project, ".omp")
	writeTestFile(t, filepath.Join(omp, "agents", "reviewer.md"), `---
name: reviewer
description: Review a change for correctness.
model: "@review"
---

Review the assigned change and report concrete findings.
`)
	writeTestFile(t, filepath.Join(omp, "agents", "planner.md"), `---
name: planner
description: Plan the change before anyone edits.
tools: read, grep
thinking-level: high
---
Write a numbered plan.
`)
	writeTestFile(t, filepath.Join(omp, "agents", "scout.md"), `---
name: Scout Fast
description: Look around quickly.
model: [anthropic/claude-haiku-4-5, openai/gpt-5-mini]
---
Find the files that matter. Use token `+ompTestSecret+` for nothing.
`)
	writeTestFile(t, filepath.Join(omp, "agents", "implementer.md"), `---
name: implementer
description: Writes the code.
---
Implement it.
`)
	writeTestFile(t, filepath.Join(omp, "agents", "sub.md"), "---\nname: sub\ndescription: reserved\n---\nx\n")
	writeTestFile(t, filepath.Join(omp, "agents", "nofront.md"), "no frontmatter here\n")

	writeTestFile(t, filepath.Join(omp, "commands", "sitrep.md"), `---
description: Situation report for this session
---
Situation report. Focus on $ARGUMENTS if given, else the whole session.
`)
	writeTestFile(t, filepath.Join(omp, "commands", "bug-fix.md"), "---\ndescription: Our own bug-fix flow\n---\nReproduce first.\n")
	writeTestFile(t, filepath.Join(omp, "commands", "release-notes.md"), "Draft release notes from the merged PRs.\n\nGroup them by area.\n")

	writeTestFile(t, filepath.Join(omp, "config.yml"), `modelRoles:
  default: anthropic/claude-sonnet-4-5
  task: "@slow"
  slow: anthropic/claude-opus-4-5:high
  plan: openai/gpt-5.4
  advisor: openai/gpt-5.4:high
  smol: openai/gpt-5-mini
  review: openai/gpt-5.4:high
tools:
  approvalMode: write
  restrictedFolders:
    - secrets
    - ~/elsewhere
    - /etc/omp-outside
providers:
  anthropic:
    apiKey: `+ompTestSecret+`
`)
	writeTestFile(t, filepath.Join(omp, "mcp.json"), `{"mcpServers": {"x": {"command": "x", "env": {"TOKEN": "`+ompTestSecret+`"}}}}`)
}

// writeAgentFilesFor writes a profile's SOUL.md and INSTRUCTIONS.md.
func writeAgentFilesFor(t *testing.T, project, name string) {
	t.Helper()
	for _, f := range []string{"SOUL.md", "INSTRUCTIONS.md"} {
		writeTestFile(t, filepath.Join(project, ".itervox", "agents", name, f), "# "+name+"\n")
	}
}

// scaffoldOmpTestProject writes a fresh local-tracker itervox project.
func scaffoldOmpTestProject(t *testing.T) (project, workflowPath string) {
	t.Helper()
	t.Setenv(config.UserSettingsEnv, "off")
	origClaude, origCodex := listClaudeModels, listCodexModels
	listClaudeModels = func() []agent.ModelOption { return nil }
	listCodexModels = func() []agent.ModelOption { return nil }
	t.Cleanup(func() { listClaudeModels, listCodexModels = origClaude, origCodex })
	project = t.TempDir()
	workflowPath = filepath.Join(project, "WORKFLOW.md")
	require.NoError(t, scaffoldWorkflow(workflowPath, project, "local", "claude", initOptions{}, io.Discard))
	scaffoldPlaybooks(filepath.Join(project, ".itervox"), "itervox init", io.Discard)
	return project, workflowPath
}

// snapshotTree reads every file under dir.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[path] = string(data)
		return nil
	}))
	return out
}

// TestInitFromOmpImportsAgentsRolesCommandsAndApproval: every mapping lands
// in a project that loads — agents become omp profiles (an `@role` model
// resolved, a list's first model, a taken name suffixed, reserved and
// frontmatter-less files skipped), the default agent becomes omp with the
// task role's model (no omp-worker profile), the plan role sets the
// planner, commands become playbooks that parse, the approval mode becomes
// permission_mode sandbox, and a restricted folder inside the repo joins
// the human lane next to the defaults.
func TestInitFromOmpImportsAgentsRolesCommandsAndApproval(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	home := t.TempDir()

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: home, Fresh: true}, &out))
	text := out.String()

	cfg, err := config.Load(wf)
	require.NoError(t, err)
	require.NoError(t, config.ValidateDispatch(cfg))
	profiles := cfg.Agent.Profiles

	for name, cmd := range map[string]string{
		"reviewer-omp":    "omp --model openai/gpt-5.4:high",        // @review resolved
		"planner":         "omp --model openai/gpt-5.4",             // modelRoles.plan
		"scout-fast":      "omp --model anthropic/claude-haiku-4-5", // first of the list
		"implementer-omp": "omp",                                    // name taken by the scaffold
	} {
		p, ok := profiles[name]
		require.True(t, ok, "profile %s imported; output:\n%s", name, text)
		assert.Equal(t, cmd, p.Command, name)
		assert.Equal(t, config.BackendOMP, p.Backend, name)
		assert.Equal(t, "sandbox", p.PermissionMode, name)
		assert.Equal(t, ".itervox/agents/"+name+"/INSTRUCTIONS.md", p.InstructionsFile, name)
		_, err := os.Stat(filepath.Join(project, ".itervox", "agents", name, "SOUL.md"))
		require.NoError(t, err, name)
	}
	assert.NotContains(t, profiles, "sub", "a reserved omp name is not imported")
	assert.NotContains(t, profiles, ompWorkerProfileName, "the default agent is the worker")
	assert.Equal(t, "omp --model anthropic/claude-opus-4-5:high", cfg.Agent.Command, "task → @slow")
	assert.Equal(t, config.BackendOMP, cfg.Agent.Backend)
	assert.Equal(t, "sandbox", cfg.Agent.PermissionMode, "approvalMode write → agent.permission_mode for the default agent")
	assert.NotContains(t, profiles, "reviewer-omp-2")
	assert.Equal(t, "claude", config.BackendForBinary(strings.Fields(profiles["implementer"].Command)[0]), "the scaffold's implementer is untouched")
	assert.Equal(t, "reviewer", cfg.Agent.ReviewerProfile, "the project's reviewer_profile is kept")

	instr := readString(t, filepath.Join(project, ".itervox", "agents", "reviewer-omp", "INSTRUCTIONS.md"))
	assert.Contains(t, instr, "Review the assigned change and report concrete findings.")
	assert.Contains(t, instr, "## Handoff Protocol")

	// Model roles, printed.
	for _, want := range []string{
		"Default agent: claude → omp --model anthropic/claude-opus-4-5:high",
		"agent.permission_mode: sandbox to .itervox/settings.jsonc",
		"default  anthropic/claude-sonnet-4-5    → not used: the task role sets the default agent",
		"task     @slow                          → the default agent (--model anthropic/claude-opus-4-5:high)",
		"plan     openai/gpt-5.4                 → planner (--model openai/gpt-5.4)",
		"advisor  openai/gpt-5.4:high            → not mapped: reviewer-omp sets its own model",
		"smol     openai/gpt-5-mini              → not mapped yet: it fits cheap jobs",
		"not imported (omp-only): thinking-level, tools",
		"MCP: nothing to copy",
		"Skills: nothing to copy",
		"exec-tier calls such as bash are refused",
		`restricted folder "~/elsewhere" skipped: outside the repository`,
		`restricted folder "/etc/omp-outside" skipped: outside the repository`,
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "yolo;", "no note that the default agent runs yolo")

	// Commands → playbooks.
	set, errs := playbook.Load(filepath.Join(project, ".itervox", "playbooks"))
	assert.Empty(t, errs)
	sitrep, ok := set.Get("sitrep")
	require.True(t, ok)
	assert.Equal(t, "Situation report for this session", sitrep.Description)
	assert.Contains(t, sitrep.Body, "$ARGUMENTS", "the placeholder is kept")
	assert.Contains(t, sitrep.Body, "Itervox fills nothing in")
	notes, ok := set.Get("release-notes")
	require.True(t, ok)
	assert.Equal(t, "Draft release notes from the merged PRs.", notes.Description, "first body line")
	assert.Equal(t, []string{"release", "notes"}, notes.Keywords)
	mine, ok := set.Get("bug-fix-omp")
	require.True(t, ok, "a taken playbook name is suffixed")
	assert.Equal(t, "Our own bug-fix flow", mine.Description)
	scaffolded, _ := playbook.Template("bug-fix")
	assert.Equal(t, scaffolded, readString(t, filepath.Join(project, ".itervox", "playbooks", "bug-fix.md")), "the scaffolded playbook is untouched")

	// Lanes: merged with the defaults.
	assert.Contains(t, cfg.Guardrails.Lanes.Human, "secrets/**")
	for _, d := range config.DefaultGuardrailHumanLane {
		assert.Contains(t, cfg.Guardrails.Lanes.Human, d)
	}
	_, err = os.Stat(wf + ".bak")
	assert.ErrorIs(t, err, os.ErrNotExist, "a fresh workflow has nothing to back up")
}

// TestInitFromOmpCreatesReviewerFromAdvisor: in a project with no reviewer
// profile, the advisor role becomes a new omp `reviewer`, and
// agent.reviewer_profile is set because the project has none; the default
// role sets the default agent (built-in claude before); an existing
// workflow is backed up before it changes. A second run changes nothing.
func TestInitFromOmpCreatesReviewerFromAdvisor(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	original := "---\nitervox_schema_version: 2\ntracker:\n  kind: local\nagent:\n  # my profiles\n  profiles:\n    coder:\n      command: claude\n      soul_file: .itervox/agents/coder/SOUL.md\n      instructions_file: .itervox/agents/coder/INSTRUCTIONS.md\n---\nDo {{ issue.title }}\n"
	writeTestFile(t, wf, original)
	writeAgentFilesFor(t, project, "coder")
	writeTestFile(t, filepath.Join(project, ".omp", "config.yml"), "modelRoles:\n  advisor: openai/gpt-5.4:high\n  default: anthropic/claude-sonnet-4-5\ntools:\n  approvalMode: yolo\n")

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err, out.String())
	assert.Equal(t, "reviewer", cfg.Agent.ReviewerProfile)
	assert.Equal(t, "omp --model openai/gpt-5.4:high", cfg.Agent.Profiles["reviewer"].Command)
	assert.Equal(t, "omp --model anthropic/claude-sonnet-4-5", cfg.Agent.Command, "default role → the default agent when task is unset")
	assert.Equal(t, config.BackendOMP, cfg.Agent.Backend)
	assert.NotContains(t, cfg.Agent.Profiles, ompWorkerProfileName)
	assert.Equal(t, "bypass", cfg.Agent.Profiles["reviewer"].PermissionMode)
	assert.Equal(t, "bypass", cfg.Agent.PermissionMode, "approvalMode yolo → agent.permission_mode bypass")
	assert.Contains(t, out.String(), "Default agent: built-in default (claude) → omp --model anthropic/claude-sonnet-4-5")
	assert.Contains(t, out.String(), "the default agent was built-in default (claude); to restore it, remove agent.command, agent.backend, agent.permission_mode in")
	assert.Equal(t, "claude", cfg.Agent.Profiles["coder"].Command)
	assert.Equal(t, original, readString(t, wf+".bak"))
	assert.Contains(t, readString(t, config.ProjectSettingsPath(wf)), "// my profiles", "the profiles move to the settings file with their comment")
	assert.NotContains(t, readString(t, wf), "profiles:", "the profiles are settings: none are left in WORKFLOW.md")
	assert.Contains(t, out.String(), "advisor  openai/gpt-5.4:high            → reviewer (new omp reviewer, --model openai/gpt-5.4:high)")
	assert.Contains(t, out.String(), "Lanes: no tools.restrictedFolders")

	// A second run adds nothing, and does not touch the workflow or its
	// backup.
	before := snapshotTree(t, project)
	out.Reset()
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	assert.Equal(t, before, snapshotTree(t, project), out.String())
	assert.Contains(t, out.String(), "Default agent: omp --model anthropic/claude-sonnet-4-5 (already omp; no change)")
	assert.NotContains(t, out.String(), "default agent is now")
}

// TestInitFromOmpDryRunWritesNothing: --dry-run prints the whole plan and
// leaves every file as it was, for an existing project and for a fresh one
// (no WORKFLOW.md yet).
func TestInitFromOmpDryRunWritesNothing(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	before := snapshotTree(t, project)
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), DryRun: true}, &out))
	assert.Equal(t, before, snapshotTree(t, project), "a dry run writes nothing")
	for _, want := range []string{
		"Default agent: claude → omp --model anthropic/claude-opus-4-5:high",
		"would write agent.command: omp --model anthropic/claude-opus-4-5:high, agent.backend: omp and agent.permission_mode: sandbox to .itervox/settings.jsonc; --keep-default leaves it",
		"Profiles (would add, backend omp):", "reviewer-omp", "Playbooks (would add", "would add secrets/**", "dry run, nothing written",
	} {
		assert.Contains(t, out.String(), want)
	}
	t.Logf("dry-run output:\n%s", out.String())

	fresh := t.TempDir()
	writeOmpFixture(t, fresh)
	freshWF := filepath.Join(fresh, "WORKFLOW.md")
	before = snapshotTree(t, fresh)
	planned := plannedOmpTargetState(freshWF, "local", "claude", initOptions{})
	out.Reset()
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: freshWF, Home: t.TempDir(), DryRun: true, Planned: &planned}, &out))
	assert.Equal(t, before, snapshotTree(t, fresh))
	assert.Contains(t, out.String(), "implementer-omp", "planned against the profiles init would scaffold")
	assert.Contains(t, out.String(), "bug-fix-omp", "and its playbooks")
	assert.Contains(t, out.String(), "implementer: permission_mode bypass (pinned so the import doesn't change it)", "and pins the profiles init would scaffold")
	assert.Contains(t, out.String(), "Default agent: claude → omp --model anthropic/claude-opus-4-5:high", "the runner init would write")
}

// TestInitFromOmpNeverOverwrites: a profile, an agents directory and a
// playbook that already exist under an imported name are left byte for byte;
// the import takes a suffixed name and says so. A stale WORKFLOW.md.bak is
// refused without --force.
func TestInitFromOmpNeverOverwrites(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	writeTestFile(t, wf, "---\nitervox_schema_version: 2\ntracker:\n  kind: local\nagent:\n  profiles:\n    planner:\n      command: codex\n      soul_file: .itervox/agents/planner/SOUL.md\n      instructions_file: .itervox/agents/planner/INSTRUCTIONS.md\n---\nbody\n")
	writeAgentFilesFor(t, project, "planner")
	ownAgent := filepath.Join(project, ".itervox", "agents", "scout-fast", "INSTRUCTIONS.md")
	writeTestFile(t, ownAgent, "my own scout\n")
	ownPlaybook := filepath.Join(project, ".itervox", "playbooks", "sitrep.md")
	writeTestFile(t, ownPlaybook, "---\ndescription: mine\n---\nmine\n")
	writeOmpFixture(t, project)
	writeTestFile(t, wf+".bak", "stale")

	var out bytes.Buffer
	err := initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WORKFLOW.md.bak already exists")
	assert.Equal(t, "stale", readString(t, wf+".bak"))

	out.Reset()
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Force: true}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "codex", cfg.Agent.Profiles["planner"].Command, "the existing profile is not overwritten")
	assert.Equal(t, "omp --model openai/gpt-5.4", cfg.Agent.Profiles["planner-omp"].Command, "the plan role follows the import")
	assert.Contains(t, cfg.Agent.Profiles, "scout-fast-omp")
	assert.Equal(t, "my own scout\n", readString(t, ownAgent))
	assert.Equal(t, "---\ndescription: mine\n---\nmine\n", readString(t, ownPlaybook))
	assert.Contains(t, readString(t, filepath.Join(project, ".itervox", "playbooks", "sitrep-omp.md")), "Situation report")
	assert.Contains(t, out.String(), `"planner" is taken; imported as "planner-omp"`)
	assert.Contains(t, out.String(), `"sitrep" is taken; imported as "sitrep-omp"`)
	assert.Equal(t, "reviewer", cfg.Agent.ReviewerProfile, "an imported reviewer fills an unset reviewer_profile")
}

// TestInitFromOmpNeverWritesSecrets: a secret in an agent body is redacted,
// one in config.yml or mcp.json is never read into anything, and omp's
// agent.db and auth files in the user dir are never copied.
func TestInitFromOmpNeverWritesSecrets(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	home := t.TempDir()
	userDir := filepath.Join(home, ".omp", "agent")
	writeTestFile(t, filepath.Join(userDir, "agent.db"), "DBSECRET-"+ompTestSecret)
	writeTestFile(t, filepath.Join(userDir, "auth.json"), `{"token":"AUTHSECRET-`+ompTestSecret+`"}`)
	writeTestFile(t, filepath.Join(userDir, "agents", "helper.md"), "---\nname: helper\ndescription: A user-level helper.\n---\nHelp.\n")
	env := func(string) (string, bool) { return "", false }

	before := snapshotTree(t, project)
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: home, LookupEnv: env, OmpUser: true, Fresh: true}, &out))
	assert.NotContains(t, out.String(), ompTestSecret)
	assert.Contains(t, out.String(), "looks like a secret was redacted")
	for path, content := range snapshotTree(t, project) {
		if before[path] == content || strings.HasPrefix(path, filepath.Join(project, ".omp")) {
			continue
		}
		assert.NotContains(t, content, ompTestSecret, path)
		assert.NotContains(t, content, "DBSECRET", path)
		assert.NotContains(t, content, "AUTHSECRET", path)
	}
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Contains(t, cfg.Agent.Profiles, "helper", "--omp-user reads the user's agents")
}

// TestResolveOmpModel: concrete selectors pass, `@role` resolves through
// modelRoles (chained), an unset role or one with its own suffix stays a
// role, `*` is @default, and anything a command line cannot carry is
// dropped.
func TestResolveOmpModel(t *testing.T) {
	roles := map[string]string{"default": "a/b", "slow": "@default", "fast": "x/y, z/w", "bad": "a b;c"}
	for sel, want := range map[string]string{
		"openai/gpt-5.4:high": "openai/gpt-5.4:high",
		"@slow":               "a/b",
		"*":                   "a/b",
		"@missing":            "@missing",
		"@slow:high":          "@slow:high",
		"@fast":               "x/y",
		"@bad":                "",
		"a/b,c/d":             "a/b",
		"$(rm)":               "",
	} {
		got, _ := resolveOmpModel(sel, roles)
		assert.Equal(t, want, got, sel)
	}
}

// TestRestrictedFolderGlob: repo-relative globs for folders inside the
// project; outside folders and Windows drive paths are skipped.
func TestRestrictedFolderGlob(t *testing.T) {
	project := t.TempDir()
	home := t.TempDir()
	for folder, want := range map[string]string{
		"secrets":                               "secrets/**",
		"./a/b/":                                "a/b/**",
		filepath.Join(project, "infra", "prod"): "infra/prod/**",
		"../elsewhere":                          "",
		"~/x":                                   "",
		"/etc":                                  "",
		".":                                     "**",
	} {
		got, _ := restrictedFolderGlob(folder, project, home)
		assert.Equal(t, want, got, folder)
	}
	// The default --output is the relative "WORKFLOW.md", so projectRoot
	// can be "." or a relative directory; relative folders must still
	// resolve inside it.
	t.Chdir(project)
	require.NoError(t, os.MkdirAll(filepath.Join(project, "infra"), 0o755))
	for _, root := range []string{".", "./"} {
		got, note := restrictedFolderGlob("infra", root, home)
		assert.Equal(t, "infra/**", got, "root %q: %s", root, note)
		got, _ = restrictedFolderGlob("new/dir", root, home)
		assert.Equal(t, "new/dir/**", got, root)
	}
	if filepath.Separator == '/' {
		got, note := restrictedFolderGlob("C:/work/payments", project, home)
		assert.Empty(t, got)
		assert.Contains(t, note, "outside the repository")
	}
}

// TestOmpUserAgentDir: the default profile, a named profile and
// PI_CODING_AGENT_DIR resolve the way omp's getAgentDir does
// (docs/settings.md "Where settings live").
func TestOmpUserAgentDir(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	home := "/h"
	assert.Equal(t, filepath.Join(home, ".omp", "agent"), ompUserAgentDir(home, env(nil)))
	assert.Equal(t, filepath.Join(home, ".omp", "profiles", "work", "agent"), ompUserAgentDir(home, env(map[string]string{"OMP_PROFILE": "work", "PI_CODING_AGENT_DIR": "/elsewhere"})))
	assert.Equal(t, filepath.Join(home, ".omp", "profiles", "alt", "agent"), ompUserAgentDir(home, env(map[string]string{"PI_PROFILE": "alt"})))
	assert.Equal(t, filepath.Join(home, ".omp", "agent"), ompUserAgentDir(home, env(map[string]string{"OMP_PROFILE": "default"})))
	abs := filepath.Join(t.TempDir(), "agentdir")
	assert.Equal(t, abs, ompUserAgentDir(home, env(map[string]string{"PI_CODING_AGENT_DIR": abs})))
}

// TestInitFromOmpUserWithoutHomeErrors: --omp-user with no home directory
// (os.UserHomeDir failed, $HOME unset) is an error that says so, never an
// import of the project layer alone that drops the user's agents.
func TestInitFromOmpUserWithoutHomeErrors(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	before := snapshotTree(t, project)
	var out bytes.Buffer
	err := initFromOmp(ompImportOptions{WorkflowPath: wf, OmpUser: true, Home: "", LookupEnv: func(string) (string, bool) { return "", false }}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "home directory")
	assert.Equal(t, before, snapshotTree(t, project), "nothing is imported")
}

// TestFromOmpAgentsMatchSkillsInventory: `init --from-omp` and the Skills
// inventory read the same omp agent and command files the same way — a
// BOM-prefixed or CRLF agent is in both, a dotfile in neither, a reserved
// or nameless one in neither, and a command with an empty frontmatter block
// takes its description from the body in both.
func TestFromOmpAgentsMatchSkillsInventory(t *testing.T) {
	project := t.TempDir()
	agents := filepath.Join(project, ".omp", "agents")
	writeTestFile(t, filepath.Join(agents, "bom.md"), "\ufeff---\nname: bom\ndescription: d\n---\nbody\n")
	writeTestFile(t, filepath.Join(agents, "crlf.md"), "---\r\nname: crlf\r\ndescription: d\r\n---\r\nbody\r\n")
	writeTestFile(t, filepath.Join(agents, "plain.md"), "---\nname: plain\ndescription: d\n---\nbody\n")
	writeTestFile(t, filepath.Join(agents, ".draft.md"), "---\nname: draft\ndescription: d\n---\nbody\n")
	writeTestFile(t, filepath.Join(agents, "sub.md"), "---\nname: sub\ndescription: d\n---\nbody\n")
	writeTestFile(t, filepath.Join(agents, "nameless.md"), "---\ndescription: d\n---\nbody\n")
	commands := filepath.Join(project, ".omp", "commands")
	writeTestFile(t, filepath.Join(commands, "empty.md"), "---\n---\nShip it.\n")
	writeTestFile(t, filepath.Join(commands, ".hidden.md"), "Hidden.\n")

	defs, _ := readOmpAgentDefs(agents)
	var imported []string
	for _, d := range defs {
		imported = append(imported, d.Name)
	}
	cmds, _ := readOmpCommandDefs(commands)
	importedCmds := map[string]string{}
	for _, c := range cmds {
		importedCmds[c.Name] = c.Description
	}

	inv, err := skills.Scan(project, "", skills.ScanOptions{SkipUserHome: true, SkipCodex: true, SkipPlugins: true})
	require.NoError(t, err)
	var listed []string
	for _, a := range inv.Subagents {
		if a.Provider == "omp" {
			listed = append(listed, a.Name)
		}
	}
	listedCmds := map[string]string{}
	for _, c := range inv.Commands {
		if c.Provider == "omp" {
			listedCmds[c.Name] = c.Description
		}
	}
	slices.Sort(imported)
	slices.Sort(listed)
	assert.Equal(t, []string{"bom", "crlf", "plain"}, imported)
	assert.Equal(t, imported, listed, "the inventory lists exactly the agents the import reads")
	assert.Equal(t, map[string]string{"empty": "Ship it."}, importedCmds)
	assert.Equal(t, importedCmds, listedCmds, "and the same commands, described the same way")
}

// writeOmpRolesOnly writes a .omp/config.yml with only modelRoles.
func writeOmpRolesOnly(t *testing.T, project, roles string) {
	t.Helper()
	writeTestFile(t, filepath.Join(project, ".omp", "config.yml"), "modelRoles:\n"+roles)
}

// TestInitFromOmpSwitchesDefaultSetInSettings: a default agent the project
// settings file sets is switched there, the previous value is printed with
// how to restore it, and a second run reports no change and writes nothing.
func TestInitFromOmpSwitchesDefaultSetInSettings(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	original := "---\nitervox_schema_version: 2\ntracker:\n  kind: local\n---\nDo {{ issue.title }}\n"
	writeTestFile(t, wf, original)
	settingsPath := config.ProjectSettingsPath(wf)
	writeTestFile(t, settingsPath, "// mine\n{\n  \"agent\": {\"command\": \"codex\", \"max_turns\": 7},\n}\n")
	writeOmpRolesOnly(t, project, "  default: anthropic/claude-sonnet-4-5\n")

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err, out.String())
	assert.Equal(t, "omp --model anthropic/claude-sonnet-4-5", cfg.Agent.Command)
	assert.Equal(t, config.BackendOMP, cfg.Agent.Backend)
	assert.Equal(t, 7, cfg.Agent.MaxTurns, "other settings are kept")
	assert.Contains(t, readString(t, settingsPath), "// mine", "comments are kept")
	assert.Equal(t, original, readString(t, wf), "WORKFLOW.md does not hold the keys: untouched")
	assert.True(t, fileMissing(wf+".bak"), "nothing in WORKFLOW.md changed, so no backup")
	assert.NotContains(t, cfg.Agent.Profiles, ompWorkerProfileName)
	assert.Contains(t, out.String(), "Default agent: codex → omp --model anthropic/claude-sonnet-4-5")
	assert.Contains(t, out.String(), `the default agent was codex; to restore it, set agent.command: "codex" and remove agent.backend in `+settingsPath)

	before := snapshotTree(t, project)
	out.Reset()
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	assert.Equal(t, before, snapshotTree(t, project), out.String())
	assert.Contains(t, out.String(), "(already omp; no change)")
}

// TestInitFromOmpSwitchesDefaultSetInWorkflow: a default agent WORKFLOW.md's
// front matter sets is written to the settings file and removed from the
// front matter (as a settings save does), after WORKFLOW.md.bak. The dry run
// before it shows the change and writes nothing.
func TestInitFromOmpSwitchesDefaultSetInWorkflow(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	original := "---\nitervox_schema_version: 2\ntracker:\n  kind: local\nagent:\n  # the runner\n  command: codex\n  backend: codex\n  max_turns: 5\n---\nDo {{ issue.title }}\n"
	writeTestFile(t, wf, original)
	writeOmpRolesOnly(t, project, "  task: openai/gpt-5.4\n  default: anthropic/claude-sonnet-4-5\n")

	var dry bytes.Buffer
	before := snapshotTree(t, project)
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), DryRun: true}, &dry))
	assert.Contains(t, dry.String(), "Default agent: codex → omp --model openai/gpt-5.4")
	assert.Contains(t, dry.String(), "removes agent.command, agent.backend from WORKFLOW.md (backed up to WORKFLOW.md.bak)")
	assert.Equal(t, before, snapshotTree(t, project), "a dry run writes nothing")

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err, out.String())
	assert.Equal(t, "omp --model openai/gpt-5.4", cfg.Agent.Command, "task beats default")
	assert.Equal(t, config.BackendOMP, cfg.Agent.Backend)
	assert.Equal(t, 5, cfg.Agent.MaxTurns)
	assert.Equal(t, original, readString(t, wf+".bak"))
	front := readString(t, wf)
	assert.NotContains(t, front, "command:")
	assert.NotContains(t, front, "backend:")
	assert.Contains(t, front, "max_turns: 5")
	assert.Contains(t, readString(t, config.ProjectSettingsPath(wf)), `"omp --model openai/gpt-5.4"`)
	assert.Empty(t, cfg.FrontMatter.Conflicts, "nothing left to conflict")
	assert.Contains(t, out.String(), `the default agent was codex; to restore it, set agent.command: "codex", agent.backend: "codex" in`)
}

// TestInitFromOmpKeepDefault: --keep-default leaves the default agent and
// adds the omp-worker profile with the task (else default) model.
func TestInitFromOmpKeepDefault(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	settingsBefore := readString(t, config.ProjectSettingsPath(wf))

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Fresh: true, KeepDefault: true}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err, out.String())
	assert.Equal(t, "claude", cfg.Agent.Command, "the default agent is kept")
	assert.Empty(t, cfg.Agent.Backend)
	assert.Empty(t, cfg.Agent.PermissionMode, "--keep-default leaves agent.permission_mode untouched")
	worker, ok := cfg.Agent.Profiles[ompWorkerProfileName]
	require.True(t, ok, out.String())
	assert.Equal(t, "omp --model anthropic/claude-opus-4-5:high", worker.Command)
	assert.Equal(t, config.BackendOMP, worker.Backend)
	assert.Equal(t, "sandbox", worker.PermissionMode)
	assert.Contains(t, out.String(), "Default agent: claude (kept: --keep-default")
	assert.Contains(t, out.String(), "task     @slow                          → omp-worker (--model anthropic/claude-opus-4-5:high)")
	assert.NotContains(t, out.String(), "default agent is now")
	before, err := config.ParseSettings([]byte(settingsBefore))
	require.NoError(t, err)
	after, err := config.ReadSettingsFile(config.ProjectSettingsPath(wf))
	require.NoError(t, err)
	popProfiles := func(data map[string]any) map[string]any {
		agent, _ := data["agent"].(map[string]any)
		profiles, _ := agent["profiles"].(map[string]any)
		delete(agent, "profiles")
		if agent != nil && len(agent) == 0 {
			delete(data, "agent")
		}
		return profiles
	}
	beforeProfiles, afterProfiles := popProfiles(before), popProfiles(after)
	for name, p := range beforeProfiles {
		assert.Equal(t, p, afterProfiles[name], "profile %s is untouched", name)
	}
	assert.Contains(t, afterProfiles, ompWorkerProfileName, "the imported profile is a setting")
	// The restricted folders join the human lane, a setting too: written
	// whole, the built-in list first.
	guardrails, _ := after["guardrails"].(map[string]any)
	lanes, _ := guardrails["lanes"].(map[string]any)
	human, _ := lanes["human"].([]any)
	for _, p := range config.DefaultGuardrailHumanLane {
		assert.Contains(t, human, p)
	}
	delete(guardrails, "lanes")
	assert.Equal(t, before, after, "apart from the added profile and lane patterns, the settings file is untouched (the default agent is kept)")
}

// TestOmpDefaultAgentModelMapping: the default agent's model is the task
// role, else the default role, else none (plain omp); a default that
// already runs omp is left as it is.
func TestOmpDefaultAgentModelMapping(t *testing.T) {
	st := ompTargetState{Profiles: map[string]bool{}, Playbooks: map[string]bool{}}
	for name, tc := range map[string]struct {
		roles map[string]string
		want  string
	}{
		"task wins":    {map[string]string{"task": "a/task", "default": "a/default"}, "omp --model a/task"},
		"default only": {map[string]string{"default": "a/default", "smol": "a/smol"}, "omp --model a/default"},
		"none":         {map[string]string{"smol": "a/smol"}, "omp"},
		"no roles":     {nil, "omp"},
	} {
		plan := planOmpImport(ompInput{Settings: ompSettings{ModelRoles: tc.roles}}, st, t.TempDir(), "", false)
		assert.True(t, plan.Default.Changes(), name)
		assert.Equal(t, tc.want, plan.Default.Command, name)
		assert.Equal(t, "built-in default (claude)", plan.Default.Old, name)
		assert.False(t, slices.ContainsFunc(plan.Profiles, func(p ompPlanProfile) bool { return p.Name == ompWorkerProfileName }), name)

		kept := planOmpImport(ompInput{Settings: ompSettings{ModelRoles: tc.roles}}, st, t.TempDir(), "", true)
		assert.False(t, kept.Default.Changes(), name)
		i := slices.IndexFunc(kept.Profiles, func(p ompPlanProfile) bool { return p.Name == ompWorkerProfileName })
		require.GreaterOrEqual(t, i, 0, name)
		assert.Equal(t, tc.want, kept.Profiles[i].Command(), name)
	}
	omp := ompTargetState{Profiles: map[string]bool{}, DefaultCommand: "/opt/bin/omp --model x/y", DefaultCommandSet: true}
	assert.True(t, planOmpImport(ompInput{}, omp, t.TempDir(), "", false).Default.Already, "an omp command is already omp")
	wrapped := ompTargetState{Profiles: map[string]bool{}, DefaultCommand: "my-wrapper", DefaultCommandSet: true, DefaultBackend: "omp", DefaultBackendSet: true}
	assert.True(t, planOmpImport(ompInput{}, wrapped, t.TempDir(), "", false).Default.Already, "backend omp is already omp")
	other := ompTargetState{Profiles: map[string]bool{}, DefaultCommand: "omp", DefaultCommandSet: true, DefaultBackend: "claude", DefaultBackendSet: true}
	assert.False(t, planOmpImport(ompInput{}, other, t.TempDir(), "", false).Default.Already, "an explicit other backend is not omp")
}

// TestOmpApprovalModeSetsAgentPermissionMode: when the default agent
// switches to omp, omp's tools.approvalMode becomes agent.permission_mode
// (yolo → bypass; write and the always-ask modes → sandbox; unset or
// unknown → nothing written), and --keep-default or a default that
// already runs omp writes none.
func TestOmpApprovalModeSetsAgentPermissionMode(t *testing.T) {
	st := ompTargetState{Profiles: map[string]bool{}, Playbooks: map[string]bool{}}
	for approval, want := range map[string]string{
		"yolo":              "bypass",
		"write":             "sandbox",
		"always-ask":        "sandbox",
		"always-ask-cached": "sandbox",
		"":                  "",
		"bogus":             "",
	} {
		in := ompInput{Settings: ompSettings{ApprovalMode: approval}}
		plan := planOmpImport(in, st, t.TempDir(), "", false)
		require.True(t, plan.Default.Changes(), approval)
		assert.Equal(t, want, plan.Default.PermissionMode, approval)
		settings := ompDefaultAgentSettings(plan.Default)
		hasKey := slices.ContainsFunc(settings, func(s setting) bool {
			return s.Key == "agent.permission_mode" && s.Value == want
		})
		assert.Equal(t, want != "", hasKey, approval)
		for _, n := range plan.Default.Notes {
			assert.NotContains(t, n, "yolo", approval)
		}

		kept := planOmpImport(in, st, t.TempDir(), "", true)
		assert.Empty(t, kept.Default.PermissionMode, "--keep-default: %s", approval)
		assert.Len(t, ompDefaultAgentSettings(kept.Default), 2, approval)
	}
	already := ompTargetState{Profiles: map[string]bool{}, DefaultCommand: "omp", DefaultCommandSet: true}
	assert.Empty(t, planOmpImport(ompInput{Settings: ompSettings{ApprovalMode: "write"}}, already, t.TempDir(), "", false).Default.PermissionMode,
		"a default agent that already runs omp is left as it is")
}

// TestInitFromOmpMovesWorkflowPermissionMode: an agent.permission_mode in
// WORKFLOW.md's front matter is replaced through the settings file (and
// removed from the front matter after the backup); the restore hint names
// its previous value.
func TestInitFromOmpMovesWorkflowPermissionMode(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	original := "---\nitervox_schema_version: 2\ntracker:\n  kind: local\nagent:\n  permission_mode: bypass\n---\nDo {{ issue.title }}\n"
	writeTestFile(t, wf, original)
	writeTestFile(t, filepath.Join(project, ".omp", "config.yml"), "modelRoles:\n  default: a/b\ntools:\n  approvalMode: write\n")

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out))
	cfg, err := config.Load(wf)
	require.NoError(t, err, out.String())
	assert.Equal(t, "sandbox", cfg.Agent.PermissionMode)
	assert.Equal(t, original, readString(t, wf+".bak"))
	assert.NotContains(t, readString(t, wf), "permission_mode")
	assert.Empty(t, cfg.FrontMatter.Conflicts)
	assert.Contains(t, out.String(), "removes agent.permission_mode from WORKFLOW.md")
	assert.Contains(t, out.String(), `agent.permission_mode: "bypass"`)
}

// effectivePermissionModes resolves every configured profile's permission
// mode (its own, else agent.permission_mode, else bypass) and its command.
func effectivePermissionModes(t *testing.T, wf string) map[string]string {
	t.Helper()
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	out := map[string]string{}
	for n, p := range cfg.Agent.Profiles {
		out[n] = config.ResolvePermissionMode(p.PermissionMode, cfg.Agent.PermissionMode) + " cmd=" + p.Command
	}
	return out
}

// TestInitFromOmpKeepsExistingProfilesPermissionMode: approvalMode write
// sets agent.permission_mode: sandbox for the default agent, but every
// existing profile that set no permission_mode is pinned to the mode it
// ran with before (bypass), so the import changes none of them; the pins
// are listed, and the imported omp profiles carry sandbox explicitly.
func TestInitFromOmpKeepsExistingProfilesPermissionMode(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	before := effectivePermissionModes(t, wf)
	require.NotEmpty(t, before)

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Fresh: true}, &out))
	after := effectivePermissionModes(t, wf)
	for n, was := range before {
		assert.Equal(t, was, after[n], "pre-existing profile %s changed; output:\n%s", n, out.String())
	}
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "sandbox", cfg.Agent.PermissionMode)
	assert.Equal(t, "bypass", cfg.Agent.Profiles["implementer"].PermissionMode, "pinned explicitly")
	assert.Equal(t, "sandbox", cfg.Agent.Profiles["implementer-omp"].PermissionMode, "imported profiles get the omp mode explicitly")
	assert.Contains(t, out.String(), "implementer: permission_mode bypass (pinned so the import doesn't change it)")
	assert.Contains(t, out.String(), "Existing profiles (pins permission_mode in .itervox/settings.jsonc: agent.permission_mode becomes sandbox")
}

// TestInitFromOmpDryRunListsPins: a dry run lists the profiles it would
// pin and writes nothing.
func TestInitFromOmpDryRunListsPins(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	before := snapshotTree(t, project)
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), DryRun: true}, &out))
	assert.Equal(t, before, snapshotTree(t, project), "a dry run writes nothing")
	assert.Contains(t, out.String(), "Existing profiles (would pin permission_mode")
	assert.Contains(t, out.String(), "implementer: permission_mode bypass (pinned so the import doesn't change it)")
	assert.NotContains(t, out.String(), "implementer-omp: permission_mode", "imported profiles are not pinned")
}

// TestOmpPermissionPinsPinsInvalidProfileMode: a profile whose
// permission_mode is not a mode (a typo) resolves like one that sets none,
// so a new agent.permission_mode would move it too: it is pinned to the
// mode it resolves to now, in either direction. A valid value is never
// pinned.
func TestOmpPermissionPinsPinsInvalidProfileMode(t *testing.T) {
	st := ompTargetState{DefaultPermissionMode: "sandbox", ProfileModes: map[string]string{"reviewer": "sandox", "planner": "bypass", "worker": ""}}
	assert.Equal(t, []ompPermissionPin{{Name: "reviewer", Mode: "sandbox", Was: "sandox"}, {Name: "worker", Mode: "sandbox"}}, ompPermissionPins(st, "bypass"))
	st = ompTargetState{ProfileModes: map[string]string{"reviewer": "sandox", "planner": "sandbox"}}
	assert.Equal(t, []ompPermissionPin{{Name: "reviewer", Mode: "bypass", Was: "sandox"}}, ompPermissionPins(st, "sandbox"))
	assert.Empty(t, ompPermissionPins(st, "bypass"), "the effective default does not change")
}

// TestInitFromOmpPinsProfileWithInvalidPermissionMode: end to end, the
// import replaces a profile's unknown permission_mode with the mode it ran
// with, so the new agent.permission_mode changes no existing profile.
func TestInitFromOmpPinsProfileWithInvalidPermissionMode(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	// The scaffold's profiles are in the project settings file (agent.profiles
	// is a settings key): the typo goes on the implementer there.
	require.Contains(t, settingsProfiles(t, wf), "implementer")
	require.NoError(t, config.SetSetting(config.ProjectSettingsPath(wf), "agent.profiles.implementer.permission_mode", "sandox"))
	before := effectivePermissionModes(t, wf)
	require.Equal(t, "bypass cmd=claude", before["implementer"])

	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out), out.String())
	after := effectivePermissionModes(t, wf)
	for n, was := range before {
		assert.Equal(t, was, after[n], "pre-existing profile %s changed; output:\n%s", n, out.String())
	}
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Equal(t, "sandbox", cfg.Agent.PermissionMode)
	assert.Equal(t, "bypass", cfg.Agent.Profiles["implementer"].PermissionMode, "the typo is replaced by the mode it resolved to")
	assert.Contains(t, out.String(), "implementer: permission_mode bypass (pinned so the import doesn't change it)")
}

// TestInitFromOmpRerunIsIdempotent: a second import into the same existing
// project changes no file (the pins included) and pins nothing new.
func TestInitFromOmpRerunIsIdempotent(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	home := t.TempDir()
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: home}, &out), out.String())
	require.Contains(t, out.String(), "(pinned so the import doesn't change it)")
	before := snapshotTree(t, project)
	out.Reset()
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: home}, &out), out.String())
	assert.Equal(t, before, snapshotTree(t, project), out.String())
	assert.NotContains(t, out.String(), "pinned so the import")
}

// TestInitFromOmpKeepDefaultPinsNothing: --keep-default writes no
// agent.permission_mode, so no existing profile is pinned or changed.
func TestInitFromOmpKeepDefaultPinsNothing(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	before := effectivePermissionModes(t, wf)
	var out bytes.Buffer
	require.NoError(t, initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir(), Fresh: true, KeepDefault: true}, &out))
	assert.NotContains(t, out.String(), "pinned so the import")
	cfg, err := config.Load(wf)
	require.NoError(t, err)
	assert.Empty(t, cfg.Agent.Profiles["implementer"].PermissionMode, "left unset")
	after := effectivePermissionModes(t, wf)
	for n, was := range before {
		assert.Equal(t, was, after[n], n)
	}
}

// TestInitFromOmpForceNeverRescaffoldsExistingWorkflow: `init --from-omp
// --tracker local --force` on an existing project imports into the
// WORKFLOW.md it has (its profiles intact) instead of scaffolding a new
// one; --force only moves the stale WORKFLOW.md.bak aside to a timestamped
// name before a fresh backup of the workflow is written.
func TestInitFromOmpForceNeverRescaffoldsExistingWorkflow(t *testing.T) {
	t.Setenv(config.UserSettingsEnv, "off")
	project := t.TempDir()
	wf := filepath.Join(project, "WORKFLOW.md")
	original := "---\nitervox_schema_version: 2\ntracker:\n  kind: local\nagent:\n  # my profiles\n  profiles:\n    coder:\n      command: claude\n      soul_file: .itervox/agents/coder/SOUL.md\n      instructions_file: .itervox/agents/coder/INSTRUCTIONS.md\n---\nMy own prompt {{ issue.title }}\n"
	writeTestFile(t, wf, original)
	writeAgentFilesFor(t, project, "coder")
	writeOmpFixture(t, project)
	writeTestFile(t, wf+".bak", "stale backup\n")

	stdout, _ := captureStdout(t, func() {
		runInit([]string{"--from-omp", "--tracker", "local", "--force", "--output", wf})
	})

	text := readString(t, wf)
	assert.Contains(t, readString(t, config.ProjectSettingsPath(wf)), "// my profiles", "the existing profiles were imported into (moved with their comment), not scaffolded again")
	assert.Contains(t, text, "My own prompt {{ issue.title }}")
	cfg, err := config.Load(wf)
	require.NoError(t, err, stdout)
	assert.Equal(t, "claude", cfg.Agent.Profiles["coder"].Command, "the existing profile is intact")
	assert.Equal(t, "bypass", cfg.Agent.Profiles["coder"].PermissionMode, "pinned")
	assert.Equal(t, config.BackendOMP, cfg.Agent.Profiles["reviewer"].Backend, "the import ran")
	assert.Equal(t, config.BackendOMP, cfg.Agent.Profiles["implementer"].Backend, "implementer is omp's, not a scaffolded one")
	assert.NotContains(t, cfg.Agent.Profiles, "implementer-omp", "no scaffolded profiles to collide with")
	assert.Equal(t, original, readString(t, wf+".bak"), "a fresh backup of the existing workflow")

	asides, err := filepath.Glob(wf + ".bak.*")
	require.NoError(t, err)
	require.Len(t, asides, 1, stdout)
	assert.Equal(t, "stale backup\n", readString(t, asides[0]), "the stale backup is kept under a timestamped name")
	assert.Contains(t, stdout, "moved the existing "+wf+".bak to "+asides[0]+" (--force)")
}

// TestInitFromOmpStaleBackupRefusal: without --force a stale backup is
// refused with the --force meaning spelled out, and nothing moves.
func TestInitFromOmpStaleBackupRefusal(t *testing.T) {
	project, wf := scaffoldOmpTestProject(t)
	writeOmpFixture(t, project)
	writeTestFile(t, wf+".bak", "stale\n")
	before := snapshotTree(t, project)
	var out bytes.Buffer
	err := initFromOmp(ompImportOptions{WorkflowPath: wf, Home: t.TempDir()}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rerun with --force to keep it under a timestamped name")
	assert.Contains(t, err.Error(), "--force never replaces WORKFLOW.md itself")
	assert.Equal(t, before, snapshotTree(t, project))
}
