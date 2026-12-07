package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// #204: the guardrails: block. Absent, guardrails are on with no force
// pushes and the default approval commands; a list replaces the defaults
// (an empty one turns approvals off).
func TestGuardrailsConfigRoundTrip(t *testing.T) {
	defaults := config.DefaultGuardrailApprovalCommands
	lanes := config.GuardrailLanesConfig{Human: config.DefaultGuardrailHumanLane, SecondOpinion: config.DefaultGuardrailSecondOpinionLane}
	cases := []struct {
		name  string
		extra string
		want  config.GuardrailsConfig
	}{
		{"absent uses defaults", "", config.GuardrailsConfig{Enabled: true, ApprovalCommands: defaults, Lanes: lanes}},
		{"null list uses defaults", "guardrails:\n  approval_commands:\n", config.GuardrailsConfig{Enabled: true, ApprovalCommands: defaults, Lanes: lanes}},
		{"all set", "guardrails:\n  enabled: false\n  allow_force_push: true\n  approval_commands:\n    - \"helm  upgrade *-prod\"\n    - \"helm upgrade *-prod\"\n    - \"\"\n",
			config.GuardrailsConfig{Enabled: false, AllowForcePush: true, ApprovalCommands: []string{"helm upgrade *-prod"}, Lanes: lanes}},
		{"empty list turns approvals off", "guardrails:\n  approval_commands: []\n", config.GuardrailsConfig{Enabled: true, Lanes: lanes}},
		{"allow_unguarded_ssh opt-out (0.3.4)", "guardrails:\n  allow_unguarded_ssh: true\n",
			config.GuardrailsConfig{Enabled: true, AllowUnguardedSSH: true, ApprovalCommands: defaults, Lanes: lanes}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Guardrails)
		})
	}
	assert.Equal(t, []string{"vercel --prod", "fly deploy", "kubectl apply", "terraform apply", "gcloud deploy", "npm publish", "cargo publish"}, defaults)
}

// guardrails.lanes: absent, the human lane is the documented default and
// second_opinion is the lockfile list; a user's list replaces the default (an empty
// list turns the lane off); patterns are trimmed and de-duplicated; a
// pattern that can never match is refused at validation.
func TestLanesConfigRoundtrip(t *testing.T) {
	cases := []struct {
		name  string
		extra string
		want  config.GuardrailLanesConfig
	}{
		{"absent uses defaults", "", config.GuardrailLanesConfig{Human: config.DefaultGuardrailHumanLane, SecondOpinion: config.DefaultGuardrailSecondOpinionLane}},
		{"empty lanes block uses defaults", "guardrails:\n  lanes: {}\n", config.GuardrailLanesConfig{Human: config.DefaultGuardrailHumanLane, SecondOpinion: config.DefaultGuardrailSecondOpinionLane}},
		{"null human uses defaults", "guardrails:\n  lanes:\n    human:\n    second_opinion: [\"internal/auth/**\"]\n",
			config.GuardrailLanesConfig{Human: config.DefaultGuardrailHumanLane, SecondOpinion: []string{"internal/auth/**"}}},
		{"set: a user list replaces the default", "guardrails:\n  lanes:\n    human:\n      - \" .github/workflows/** \"\n      - \".github/workflows/**\"\n      - \"\"\n      - \"deploy/**\"\n    second_opinion:\n      - \"go.mod\"\n      - \"migrations/**\"\n",
			config.GuardrailLanesConfig{Human: []string{".github/workflows/**", "deploy/**"}, SecondOpinion: []string{"go.mod", "migrations/**"}}},
		{"empty human list turns only that lane off", "guardrails:\n  lanes:\n    human: []\n",
			config.GuardrailLanesConfig{SecondOpinion: config.DefaultGuardrailSecondOpinionLane}},
		{"empty lists turn both lanes off", "guardrails:\n  lanes:\n    human: []\n    second_opinion: []\n", config.GuardrailLanesConfig{}},
		{"split set (guardrails.lanes.split)", "guardrails:\n  lanes:\n    split: true\n",
			config.GuardrailLanesConfig{Human: config.DefaultGuardrailHumanLane, SecondOpinion: config.DefaultGuardrailSecondOpinionLane, Split: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Guardrails.Lanes)
			require.NoError(t, config.ValidateGuardrailLanes(cfg.Guardrails.Lanes))
		})
	}
	assert.Equal(t, []string{".github/**", ".gitlab-ci.yml", ".circleci/**", ".itervox/**", "!.itervox/handoff/**",
		"WORKFLOW.md", "CODEOWNERS", ".github/CODEOWNERS", "jest.config.*", "vitest.config.*", "pytest.ini",
		".coveragerc", "codecov.yml", ".golangci.yml", "Makefile"}, config.DefaultGuardrailHumanLane)
	assert.Equal(t, []string{"go.sum", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock",
		"bun.lock", "bun.lockb", "Cargo.lock", "poetry.lock", "uv.lock", "Pipfile.lock", "Gemfile.lock", "composer.lock"},
		config.DefaultGuardrailSecondOpinionLane)

	for _, bad := range []config.GuardrailLanesConfig{{Human: []string{".github/[ci"}}, {SecondOpinion: []string{"!"}}, {Human: []string{"/"}}} {
		assert.Error(t, config.ValidateGuardrailLanes(bad), "%+v", bad)
	}
}

// guardrails.approval_commands object entries: {match, when_env} is an
// environment-scoped rule; an object without when_env is a plain entry;
// absent, no scoped rule exists. Malformed entries fail validation rather
// than being dropped (a dropped rule would let its command run).
func TestGuardrailEnvApprovalConfigRoundtrip(t *testing.T) {
	cases := []struct {
		name      string
		extra     string
		wantPlain []string
		wantEnv   []config.GuardrailEnvApproval
	}{
		{"absent: defaults, no scoped rules", "", config.DefaultGuardrailApprovalCommands, nil},
		{"set: strings and objects mixed",
			"guardrails:\n  approval_commands:\n    - \"vercel --prod\"\n    - match: \"terraform  apply\"\n      when_env:\n        TF_WORKSPACE: \"prod*\"\n    - match: \"kubectl apply\"\n      when_env: {KUBECONFIG: \"*prod*\", STAGE: \"!dev*\"}\n    - match: \"npm publish\"\n",
			[]string{"vercel --prod", "npm publish"},
			[]config.GuardrailEnvApproval{
				{Match: "terraform apply", WhenEnv: map[string]string{"TF_WORKSPACE": "prod*"}},
				{Match: "kubectl apply", WhenEnv: map[string]string{"KUBECONFIG": "*prod*", "STAGE": "!dev*"}},
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(workflowWithContent(t, minimal(tc.extra)))
			require.NoError(t, err)
			assert.Equal(t, tc.wantPlain, cfg.Guardrails.ApprovalCommands)
			assert.Equal(t, tc.wantEnv, cfg.Guardrails.EnvApprovalCommands)
			require.NoError(t, config.ValidateGuardrailApprovals(cfg.Guardrails))
		})
	}
	for _, bad := range []string{
		"    - when_env: {X: \"a\"}\n",
		"    - match: \"terraform apply\"\n      when_env: \"prod\"\n",
		"    - match: \"terraform apply\"\n      when_env: {\"BAD-NAME\": \"x\"}\n",
		"    - match: \"terraform apply\"\n      when_env: {X: [\"a\"]}\n",
		"    - match: \"terraform apply\"\n      when: {X: \"a\"}\n",
	} {
		cfg, err := config.Load(workflowWithContent(t, minimal("guardrails:\n  approval_commands:\n"+bad)))
		require.NoError(t, err, bad)
		assert.Error(t, config.ValidateGuardrailApprovals(cfg.Guardrails), bad)
	}
}

// Plain-string approval_commands read exactly as before the object form
// existed: whitespace collapsed, de-duplicated, empty dropped, no scoped
// rules.
func TestPlainApprovalCommandsUnchanged(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("guardrails:\n  approval_commands:\n    - \"helm  upgrade *-prod\"\n    - \"helm upgrade *-prod\"\n    - \"\"\n    - \"kubectl apply\"\n")))
	require.NoError(t, err)
	assert.Equal(t, []string{"helm upgrade *-prod", "kubectl apply"}, cfg.Guardrails.ApprovalCommands)
	assert.Nil(t, cfg.Guardrails.EnvApprovalCommands)
	assert.NoError(t, config.ValidateGuardrailApprovals(cfg.Guardrails))
}

// guardrails.lanes.split is off by default and, when set, explains at
// startup why it can have no effect: it needs a push: daemon profile (the
// split is made where Itervox pushes), the guardrails, and a human lane.
func TestStackSplitIgnoredReason(t *testing.T) {
	cfg, err := config.Load(workflowWithContent(t, minimal("guardrails:\n  lanes:\n    split: true\n")))
	require.NoError(t, err)
	assert.True(t, cfg.Guardrails.Lanes.Split)
	assert.Contains(t, config.StackSplitIgnoredReason(cfg), "no profile pushes with push: daemon")

	cfg.Agent.Push = config.PushDaemon
	assert.Empty(t, config.StackSplitIgnoredReason(cfg))
	cfg.Guardrails.Lanes.Human = nil
	assert.Contains(t, config.StackSplitIgnoredReason(cfg), "guardrails.lanes.human is empty")
	cfg.Guardrails.Enabled = false
	assert.Contains(t, config.StackSplitIgnoredReason(cfg), "guardrails.enabled is false")
	cfg.Guardrails.Lanes.Split = false
	assert.Empty(t, config.StackSplitIgnoredReason(cfg), "off: nothing to warn about")

	off, err := config.Load(workflowWithContent(t, minimal("")))
	require.NoError(t, err)
	assert.False(t, off.Guardrails.Lanes.Split, "default off")
}
