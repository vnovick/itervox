package issueplan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

const sampleReply = `{"summary":"Retry without duplicates.","steps":[{"id":"s1","title":"Add lookup","files":["a.go"],"size":"S"}],
"flow":{"nodes":[{"id":"n1","label":"Outbox","status":"changed"},{"id":"n2","label":"Jira","status":"external"}],"edges":[{"from":"n1","to":"n2"}]},
"questions":[{"id":"q1","text":"Fail?","options":["yes","no"],"recommended":0}],"checks":["go test ./..."]}`

func TestParseOutputFindsThePlanObject(t *testing.T) {
	for name, text := range map[string]string{
		"plain":              sampleReply,
		"prose around":       "Here is the plan:\n" + sampleReply + "\nDone.",
		"fenced":             "```json\n" + sampleReply + "\n```",
		"other object first": `{"note":"thinking"} then ` + sampleReply,
	} {
		t.Run(name, func(t *testing.T) {
			c, err := ParseOutput(text)
			require.NoError(t, err)
			assert.Equal(t, "Retry without duplicates.", c.Summary)
			require.Len(t, c.Steps, 1)
			require.NotNil(t, c.Flow)
			assert.Len(t, c.Flow.Edges, 1)
		})
	}
}

func TestParseOutputRefusesNoPlan(t *testing.T) {
	for _, text := range []string{"", "no json here", `{"note":"x"}`, `{"steps":[{"title":" "}]}`, `{"steps": 3}`} {
		_, err := ParseOutput(text)
		assert.Error(t, err, text)
	}
}

func TestBuildPromptCarriesIssueNoteAndContract(t *testing.T) {
	p := BuildPrompt(Request{Identifier: "ENG-1", Title: "Fix retries", Description: "Body text", Labels: []string{"bug"},
		Comments: []string{"first", "second"}, Note: "Keep it small", RulesBlock: "## Rules\n- be careful", Grounded: true})
	assert.True(t, strings.HasPrefix(p, "## Rules"), "the rules lead the prompt")
	for _, want := range []string{"ENG-1: Fix retries", "Body text", "Labels: bug", "- second", "Keep it small", "throwaway checkout", "Do NOT edit", `"steps"`, `"flow"`} {
		assert.Contains(t, p, want)
	}
	ungrounded := BuildPrompt(Request{Identifier: "ENG-1", Title: "T"})
	assert.Contains(t, ungrounded, "plan from the issue text alone")
	assert.NotContains(t, ungrounded, "throwaway checkout")
}

type planRunner struct {
	res     agent.TurnResult
	err     error
	prompt  string
	dir     string
	mode    agent.PermissionMode
	command string
	env     agent.RunEnv
}

func (r *planRunner) RunTurn(ctx context.Context, _ agent.Logger, _ func(agent.TurnResult), _ *string, prompt, dir, command, _, _ string, _, _ int, mode agent.PermissionMode) (agent.TurnResult, error) {
	r.prompt, r.dir, r.mode, r.command = prompt, dir, mode, command
	r.env = agent.RunEnvFrom(ctx)
	return r.res, r.err
}

func TestDraftRunsSandboxedAndParses(t *testing.T) {
	r := &planRunner{res: agent.TurnResult{AllTextBlocks: []string{"Let me look."}, ResultText: sampleReply, InputTokens: 10, OutputTokens: 5}}
	dir := t.TempDir()
	c, tok, err := Draft(context.Background(), DraftInput{Runner: r, Profile: config.AgentProfile{Command: "claude", PermissionMode: "bypass"},
		Request: Request{Identifier: "ENG-1", Title: "T", Grounded: true}, Dir: dir})
	require.NoError(t, err)
	assert.Equal(t, agent.PermissionSandbox, r.mode, "planning never bypasses permissions, whatever the profile says")
	assert.Equal(t, dir, r.dir)
	assert.Equal(t, "claude", r.command)
	assert.Contains(t, r.prompt, "ENG-1")
	assert.Equal(t, Tokens{Input: 10, Output: 5}, tok)
	assert.Len(t, c.Steps, 1)
}

func TestDraftFailures(t *testing.T) {
	_, _, err := Draft(context.Background(), DraftInput{Runner: &planRunner{}, Profile: config.AgentProfile{}})
	assert.ErrorIs(t, err, ErrNoPlanner)

	_, _, err = Draft(context.Background(), DraftInput{Runner: &planRunner{res: agent.TurnResult{Failed: true, FailureText: "rate limited"}},
		Profile: config.AgentProfile{Command: "claude"}, Dir: t.TempDir()})
	assert.ErrorIs(t, err, ErrPlannerFailed)
	assert.Contains(t, err.Error(), "rate limited")

	_, _, err = Draft(context.Background(), DraftInput{Runner: &planRunner{err: errors.New("boom")},
		Profile: config.AgentProfile{Command: "claude"}, Dir: t.TempDir()})
	assert.ErrorIs(t, err, ErrPlannerFailed)

	_, _, err = Draft(context.Background(), DraftInput{Runner: &planRunner{res: agent.TurnResult{ResultText: "I could not plan this."}},
		Profile: config.AgentProfile{Command: "claude"}, Dir: t.TempDir()})
	assert.Error(t, err, "a reply without a plan is an error")
}

// TestBuildPromptPlacesProjectContext: rules then memory lead the prompt,
// the project context follows the issue, and the playbook comes right
// before the output contract; empty blocks leave no trace.
func TestBuildPromptPlacesProjectContext(t *testing.T) {
	p := BuildPrompt(Request{Identifier: "ENG-1", Title: "Crash", Description: "ISSUE-BODY",
		RulesBlock: "## Rules\n\n- RULE-MARK", MemoryBlock: "## Memory\n\n- MEM-MARK",
		ProjectBlock: "<project-context>BRIEF-MARK</project-context>", PlaybookBlock: "## Playbook: bug-fix\n\nPLAYBOOK-MARK",
		Note: "NOTE-MARK", Grounded: true})
	at := func(s string) int {
		i := strings.Index(p, s)
		require.GreaterOrEqual(t, i, 0, "%q missing:\n%s", s, p)
		return i
	}
	rules, mem, body, brief, note, pb, out := at("RULE-MARK"), at("MEM-MARK"), at("ISSUE-BODY"), at("BRIEF-MARK"), at("NOTE-MARK"), at("PLAYBOOK-MARK"), at("## Output")
	assert.Less(t, rules, mem)
	assert.Less(t, mem, body)
	assert.Less(t, body, brief, "project context after the issue, as for a worker")
	assert.Less(t, brief, note)
	assert.Less(t, note, pb)
	assert.Less(t, pb, out)

	bare := BuildPrompt(Request{Identifier: "ENG-1", Title: "Crash", Grounded: true})
	for _, s := range []string{"## Memory", "project-context", "## Playbook", "playbook approaches"} {
		assert.NotContains(t, bare, s)
	}
}
