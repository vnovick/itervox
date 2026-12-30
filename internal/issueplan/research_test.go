package issueplan

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

const earlierWork = "## Earlier work\n\n<untrusted-work-data>\n- plan:ENG-7 (plan, approved) ENG-7: Retry jobs — How many retries? Answer: three\n</untrusted-work-data>"

// The planner looks for an earlier answer before asking (#412): the
// earlier-work block and the rule to cite what settles a decision instead
// of asking it, in a first draft and in a conversation, ahead of the
// output contract; the research commands are named only when the turn
// can run them.
func TestPromptCarriesEarlierWorkAndTheSearchFirstRule(t *testing.T) {
	base := Request{Identifier: "ENG-1", Title: "Fix retries"}
	assert.NotContains(t, BuildPrompt(base), "look for an earlier answer", "nothing to search: no rule")

	r := base
	r.EarlierWork = earlierWork
	p := BuildPrompt(r)
	assert.Contains(t, p, earlierWork)
	assert.Contains(t, p, "look for an earlier answer in the earlier work above.")
	assert.Contains(t, p, "list it under assumptions with the item's id, such as `plan:ENG-7` or `answer:<id>`")
	assert.NotContains(t, p, "itervox action search-work", "no grant: no commands")
	assert.Less(t, strings.Index(p, earlierWork), strings.Index(p, "## Output"))

	r.ResearchCommands = true
	p = BuildPrompt(r)
	assert.Contains(t, p, "in the earlier work above, and with `itervox action search-work --query")
	assert.Contains(t, p, "`itervox action read-work --id <id>`")

	r.EarlierWork = ""
	p = BuildPrompt(r)
	assert.Contains(t, p, "look for an earlier answer with `itervox action search-work --query")
	assert.NotContains(t, p, "## Earlier work")

	r.EarlierWork = earlierWork
	prev := Content{Summary: "Do it.", Steps: []Step{{ID: "s1", Title: "Add lookup"}}}
	r.Previous, r.Rounds = &prev, []Round{{Revision: 1, Message: "smaller, please"}}
	p = BuildPrompt(r)
	assert.Contains(t, p, earlierWork, "a continue round keeps it")
	assert.Contains(t, p, "look for an earlier answer")
	assert.Less(t, strings.Index(p, earlierWork), strings.Index(p, "## The planning conversation so far"))
}

// Draft hands the research bridge's environment and PATH entry to the
// planner's turn.
func TestDraftPassesTheResearchBridgeToTheTurn(t *testing.T) {
	r := &planRunner{res: agent.TurnResult{ResultText: sampleReply}}
	_, _, err := Draft(context.Background(), DraftInput{Runner: r, Profile: config.AgentProfile{Command: "claude"},
		Request: Request{Identifier: "ENG-1"}, Dir: t.TempDir(),
		Env: []string{"ITERVOX_ACTION_TOKEN=tok", "ITERVOX_ISSUE_IDENTIFIER=ENG-1"}, PathPrepend: "/tmp/shim"})
	require.NoError(t, err)
	assert.Contains(t, r.env.Set, "ITERVOX_ACTION_TOKEN=tok")
	assert.Contains(t, r.env.Set, "ITERVOX_ISSUE_IDENTIFIER=ENG-1")
	assert.Equal(t, "/tmp/shim", r.env.PathPrepend)
}
