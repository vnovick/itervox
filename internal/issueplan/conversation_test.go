package issueplan

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var shotRef = AttachmentRef{ID: "0123456789abcdef", Name: "shot.png", File: "shot.png", Type: "image/png", Size: 2048}

// A New task's instructions and files reach the planner, which is told
// where the files are and that it may read them even without a checkout.
func TestPromptCarriesTaskInstructionsAndAttachments(t *testing.T) {
	logRef := AttachmentRef{ID: "fedcba9876543210", Name: "pasted text.txt", File: "pasted text.txt", Type: "text/plain", Size: 40000}
	p := BuildPrompt(Request{Identifier: "ENG-1", Title: "Fix checkout", Grounded: false,
		TaskInstructions: "Totals are off by a cent.\nSee the screenshot.",
		TaskAttachments:  []AttachmentRef{shotRef}, Note: "keep it small", Attachments: []AttachmentRef{logRef}})
	assert.Contains(t, p, "### Task instructions from the person who created this task\n\nTotals are off by a cent.\nSee the screenshot.")
	assert.Contains(t, p, "- `.itervox/attachments/shot.png` (image/png, 2 KB)")
	assert.Contains(t, p, "### Files attached with the guidance\n\n- `.itervox/attachments/pasted text.txt` (text/plain, 39 KB)")
	assert.Contains(t, p, "Do not run tools, except to read the files the person attached.")
	assert.Contains(t, p, "Open the attached files with your file tools")
	assert.Less(t, strings.Index(p, "Task instructions"), strings.Index(p, "Guidance from the operator"))

	plain := BuildPrompt(Request{Identifier: "ENG-1", Title: "Fix checkout"})
	assert.NotContains(t, plain, "attached")
	assert.Contains(t, plain, "Do not run tools.")
	assert.NotContains(t, plain, "planning conversation")
	assert.Contains(t, plain, `"reply"`, "the output contract always offers a reply")
}

func conversationRequest(rounds []Round) Request {
	return Request{Identifier: "ENG-1", Title: "Fix checkout", Grounded: true,
		Previous: &Content{Summary: "Round once.", Steps: []Step{{ID: "s1", Title: "Round the total", Detail: strings.Repeat("d", 2000),
			Files: []string{"a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go", "h.go", "i.go", "j.go"}}},
			Questions: []Question{{ID: "q1", Text: "Half-even?", Options: []string{"yes", "no"}}}},
		Rounds: rounds}
}

// A continued draft gets the plan so far and every round: what the planner
// said and asked, the answers (options or the operator's own words), what
// the operator wrote and attached.
func TestPromptCarriesTheConversation(t *testing.T) {
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	rounds := []Round{
		{Revision: 1, Summary: "Round per line.", Questions: []Question{{ID: "q1", Text: "Round per line or on the total?", Options: []string{"per line", "on the total"}},
			{ID: "q2", Text: "Change the receipt too?", Options: []string{"yes", "no"}}},
			Answers: map[string]string{"q1": "Neither: keep cents exact\nand round only for display"}, Message: "What about refunds?", Attachments: []AttachmentRef{shotRef}, At: at},
		{Revision: 2, Reply: "Refunds use the same path now.", Questions: []Question{{ID: "q1", Text: "Half-even?", Options: []string{"yes", "no"}}},
			Answers: map[string]string{"q1": "yes"}, At: at},
	}
	p := BuildPrompt(conversationRequest(rounds))
	assert.Contains(t, p, "## The planning conversation so far")
	assert.Contains(t, p, "### Round 1 (your plan v1)")
	assert.Contains(t, p, "- Round per line or on the total?\n  Answer: Neither: keep cents exact\n  and round only for display")
	assert.Contains(t, p, "- Change the receipt too?\n  Answer: (no answer)")
	assert.Contains(t, p, "The person wrote:\n\nWhat about refunds?")
	assert.Contains(t, p, "### They attached\n\n- `.itervox/attachments/shot.png`")
	assert.Contains(t, p, "### Round 2 (your plan v2)\n\nYou said: Refunds use the same path now.")
	assert.Contains(t, p, "### Your plan so far")
	assert.Contains(t, p, `"title":"Round the total"`)
	assert.NotContains(t, p, strings.Repeat("d", 700), "step details are cut for the prompt")
	assert.NotContains(t, p, `"j.go"`, "file lists are cut for the prompt")
	assert.Contains(t, p, "Ask new questions only about decisions that are still open.")
	assert.Less(t, strings.Index(p, "Round 1"), strings.Index(p, "Round 2"))
	assert.Less(t, strings.Index(p, "planning conversation"), strings.Index(p, "## Output"))
}

// A long conversation keeps its newest rounds within the prompt budget.
func TestPromptConversationKeepsTheNewestRoundsThatFit(t *testing.T) {
	var rounds []Round
	for i := range MaxRounds {
		rounds = append(rounds, Round{Revision: i + 1, Message: "message " + strings.Repeat("m", 7000)})
	}
	p := BuildPrompt(conversationRequest(rounds))
	assert.Contains(t, p, "earliest rounds are left out for length")
	assert.Contains(t, p, "### Round 20 (your plan v20)")
	assert.NotContains(t, p, "### Round 1 (your plan v1)")
	assert.Less(t, len(p), 80<<10, "the conversation stays within its budget")
}

func TestNormalizeCleansTheReply(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 36)
	c := Normalize(Content{Reply: "  Moved refunds.\nToken " + token + strings.Repeat("x", 3000), Summary: "s"})
	assert.True(t, strings.HasPrefix(c.Reply, "Moved refunds.\nToken "))
	assert.NotContains(t, c.Reply, token)
	assert.LessOrEqual(t, len(c.Reply), maxReplyBytes)
	var p Plan
	p.Apply(c)
	assert.Equal(t, c.Reply, p.Reply)
	assert.Equal(t, c.Reply, p.Content().Reply)
	assert.True(t, p.HasContent())
	assert.False(t, Plan{}.HasContent())
}

// The approved plan's handoff carries what was decided in earlier rounds,
// what the operator said, and where the attached files are.
func TestHandoffCarriesThePlanningConversation(t *testing.T) {
	p := Plan{Identifier: "ENG-1", Revision: 3, Grounded: true, Summary: "Round once.",
		Questions:   []Question{{ID: "q1", Text: "Half-even?", Options: []string{"yes", "no"}}},
		Answers:     map[string]string{"q1": "yes"},
		Attachments: []AttachmentRef{shotRef},
		Rounds: []Round{
			{Revision: 1, Questions: []Question{{ID: "q1", Text: "Round per line or on the total?"}},
				Answers: map[string]string{"q1": "On the total\nonly"}, Message: "And refunds?\nThey matter.",
				Attachments: []AttachmentRef{shotRef, {ID: "aaaaaaaaaaaaaaaa", Name: "log.txt", File: "log.txt", Type: "text/plain", Size: 10}}},
			{Revision: 2, Message: strings.Repeat("long ", 600)},
		}}
	h := RenderHandoff(p, nil)
	assert.Contains(t, h, "## Decisions\n\n- Half-even?\n  Decision: yes")
	assert.Contains(t, h, "## Decided earlier while planning\n\n- Round per line or on the total?\n  Decision: On the total\n  only")
	assert.Contains(t, h, "## Files the operator attached while planning\n\nThey are in your working directory:\n\n- `.itervox/attachments/shot.png` (image/png, 2 KB)\n- `.itervox/attachments/log.txt` (text/plain, 10 bytes)\n")
	assert.Equal(t, 1, strings.Count(h, "shot.png"), "an attachment is listed once")
	assert.Contains(t, h, "## What the operator said while planning\n\nRound 1:\n\n> And refunds?\n> They matter.")
	assert.Contains(t, h, "Round 2:\n\n> long long")
	assert.Contains(t, h, " …\n", "a long message is cut")
	assert.Less(t, strings.Index(h, "## Decisions"), strings.Index(h, "## Decided earlier"))

	require.Equal(t, []AttachmentRef{shotRef, p.Rounds[0].Attachments[1]}, p.AllAttachments())
}
