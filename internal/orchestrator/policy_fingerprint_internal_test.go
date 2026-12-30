package orchestrator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
)

// TestPolicyFingerprintKeysAndFiles: the fingerprint names a changed
// effective config key of the run's profile (push, isolation, lanes) as
// "config:<key>", a created, edited or removed governing file by its name,
// and holds hashes only — never a file's text or a config value.
func TestPolicyFingerprintKeysAndFiles(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("secret-prompt-text"), 0o644))
	cfg := &config.Config{WorkflowPath: wf}
	cfg.Agent.Profiles = map[string]config.AgentProfile{"coder": {Push: config.PushAgent, Command: "claude --token=abc"}}
	o := &Orchestrator{cfg: cfg}

	start := o.runPolicyFingerprint("coder")
	for name, h := range start.files {
		assert.NotContains(t, h, "secret", name)
		if h != policyAbsent {
			assert.Len(t, h, policyHashLen, name)
		}
	}
	assert.Equal(t, policyAbsent, start.files[".itervox/rules.json"], "a missing file is recorded as absent")
	for k, v := range start.keys {
		assert.NotContains(t, v, "abc", k)
	}

	p := cfg.Agent.Profiles["coder"]
	p.Push, p.Isolation = config.PushDaemon, config.IsolationProcess
	p.EgressAllow = []string{"example.com"}
	cfg.Agent.Profiles["coder"] = p
	cfg.Guardrails.Lanes.Human = []string{".github/**"}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".itervox", "rules.json"), []byte("{}"), 0o644))
	require.NoError(t, os.WriteFile(wf, []byte("edited"), 0o644))

	got := policyChanges(start, o.runPolicyFingerprint("coder"))
	assert.Equal(t, []string{".itervox/rules.json", "WORKFLOW.md", "config:agent.egress", "config:agent.isolation", "config:agent.push", "config:guardrails.lanes"}, got)
	assert.Empty(t, policyChanges(start, start))
	assert.True(t, (&Orchestrator{cfg: &config.Config{}}).runPolicyFingerprint("x").empty(), "no workflow: nothing recorded")
	assert.Nil(t, o.runPolicyChanged(&runHandle{}), "a run without a fingerprint reports nothing")
}

// TestPolicyFeedPayloadIsBounded: a policy_changed payload keeps at most
// maxPolicyNames names, each capped like every feed label.
func TestPolicyFeedPayloadIsBounded(t *testing.T) {
	files := make([]string, 100)
	for i := range files {
		files[i] = "f"
	}
	ev := sanitizeFeedEvent(FeedEvent{Kind: FeedPolicyChanged, Payload: FeedPayload{Files: files, RunIDs: files}})
	assert.Len(t, ev.Payload.Files, maxPolicyNames)
	assert.Len(t, ev.Payload.RunIDs, maxPolicyNames)
}

// TestDispatchPolicyProfileAlternationRaisesNothing: dispatches that
// alternate profiles, with nothing edited, raise no policy change, although
// each profile's fingerprint names files the others do not read (a
// soul_file / instructions_file outside .itervox/agents, or one that does
// not exist). A shared file edited between them is still raised.
func TestDispatchPolicyProfileAlternationRaisesNothing(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("prompt"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "prompts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "prompts", "coder.md"), []byte("code"), 0o644))
	cfg := &config.Config{WorkflowPath: wf}
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"coder":    {InstructionsFile: "prompts/coder.md"},
		"reviewer": {SoulFile: ".itervox/agents/reviewer/SOUL.md"}, // absent: the built-in default
	}
	var alerts []PolicyChangeAlert
	o := &Orchestrator{cfg: cfg, onPolicyChange: func(a PolicyChangeAlert) { alerts = append(alerts, a) }}
	state := &State{Running: map[string]*RunEntry{"a": {RunID: "run-a", Issue: domain.Issue{ID: "a"}}}}
	dispatch := func(profile string) {
		o.observeDispatchPolicy(state, &RunEntry{Issue: domain.Issue{ID: "b"}, ProfileName: profile}, o.runPolicyFingerprint(profile))
	}

	for _, p := range []string{"coder", "", "reviewer", "coder", "reviewer", ""} {
		dispatch(p)
	}
	assert.Empty(t, alerts, "nothing was edited")

	require.NoError(t, os.WriteFile(wf, []byte("edited"), 0o644))
	dispatch("coder")
	require.Len(t, alerts, 1)
	assert.Equal(t, []string{"WORKFLOW.md"}, alerts[0].Files)
	assert.Equal(t, []string{"run-a"}, alerts[0].RunIDs)
}

// TestPolicyNamesMatchFingerprintForRelativeWorkflow: with a relative
// --workflow that has a directory, the config watcher's paths are named
// like the fingerprint names the same files, so one file has one name in
// every policy_changed event.
func TestPolicyNamesMatchFingerprintForRelativeWorkflow(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "proj", ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "proj", "WORKFLOW.md"), []byte("prompt"), 0o644))
	t.Chdir(cwd)
	o := &Orchestrator{cfg: &config.Config{WorkflowPath: filepath.Join("proj", "WORKFLOW.md")}}

	got := o.policyNames([]string{filepath.Join("proj", "WORKFLOW.md"), filepath.Join("proj", ".itervox", "settings.jsonc")})
	assert.Equal(t, []string{".itervox/settings.jsonc", "WORKFLOW.md"}, got)
	files := o.runPolicyFingerprint("").files
	for _, n := range got {
		assert.Contains(t, files, n, "the fingerprint names %s the same way", n)
	}
	assert.Equal(t, []string{"WORKFLOW.md"}, o.policyNames([]string{filepath.Join(cwd, "proj", "WORKFLOW.md")}), "an absolute path too")
}

// agent.prompt_file is the prompt in place of WORKFLOW.md's body, so an edit
// to it is a policy change like an edit to WORKFLOW.md.
func TestPolicyFingerprintCoversThePromptFile(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.WriteFile(wf, []byte("---\n---\n"), 0o644))
	prompt := filepath.Join(dir, ".itervox", "prompt.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(prompt), 0o755))
	require.NoError(t, os.WriteFile(prompt, []byte("Work on it."), 0o644))
	cfg := &config.Config{WorkflowPath: wf, PromptFile: prompt}
	cfg.Agent.Profiles = map[string]config.AgentProfile{"coder": {Command: "claude"}}
	o := &Orchestrator{cfg: cfg}
	start := o.runPolicyFingerprint("coder")
	require.NoError(t, os.WriteFile(prompt, []byte("Work on it now."), 0o644))
	assert.Equal(t, []string{".itervox/prompt.md"}, policyChanges(start, o.runPolicyFingerprint("coder")))
}
