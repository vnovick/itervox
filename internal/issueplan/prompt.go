package issueplan

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Request is what the planner is asked to plan.
type Request struct {
	Identifier  string
	Title       string
	Description string
	Labels      []string
	// Comments are the issue's latest comments, oldest first.
	Comments []string
	// Note is the operator's guidance for this draft.
	Note string
	// RulesBlock is the `## Rules` block for the planner profile.
	RulesBlock string
	// MemoryBlock is the `## Memory` block a worker run of the issue would
	// get; it follows the rules.
	MemoryBlock string
	// ProjectBlock is the issue's project context block (the approved
	// brief and goal chain, delimited as untrusted data); it follows the
	// issue.
	ProjectBlock string
	// PlaybookBlock is the issue's `## Playbook: <name>` block; it comes
	// before the output contract.
	PlaybookBlock string
	// Grounded is false when the planner runs without a checkout.
	Grounded bool
}

// Prompt bounds.
const (
	maxPromptDescription = 12 << 10
	maxPromptComment     = 1500
	maxPromptComments    = 8
)

// BuildPrompt is the planner's prompt: the issue, the operator's guidance
// and the output contract.
func BuildPrompt(r Request) string {
	var b strings.Builder
	if r.RulesBlock != "" {
		b.WriteString(r.RulesBlock)
		b.WriteString("\n\n")
	}
	if m := strings.TrimSpace(r.MemoryBlock); m != "" {
		b.WriteString(m)
		b.WriteString("\n\n")
	}
	b.WriteString("You are planning a code change before an AI coding agent implements it. Your plan is shown to a person as steps, a flow diagram and open questions; once they approve it, it is handed to the implementing agent.\n\n")
	if r.Grounded {
		b.WriteString("Your working directory is a throwaway checkout of the repository. Read the code to ground the plan: search, open files, look at the build and test setup (Makefile, CI config, package scripts). ")
		b.WriteString("Do NOT edit, create or delete files, commit, push, install packages or call network services: this is planning only, and the checkout is deleted afterwards.\n\n")
	} else {
		b.WriteString("There is no checkout of the repository: plan from the issue text alone, and say in the assumptions which files you could not check. Do not run tools.\n\n")
	}
	fmt.Fprintf(&b, "## Issue %s: %s\n\n", r.Identifier, Cut(strings.TrimSpace(r.Title), maxTitleBytes))
	if len(r.Labels) > 0 {
		fmt.Fprintf(&b, "Labels: %s\n\n", strings.Join(r.Labels, ", "))
	}
	if d := strings.TrimSpace(r.Description); d != "" {
		b.WriteString(Cut(d, maxPromptDescription))
		b.WriteString("\n\n")
	}
	if len(r.Comments) > 0 {
		b.WriteString("### Latest comments\n\n")
		comments := r.Comments
		if len(comments) > maxPromptComments {
			comments = comments[len(comments)-maxPromptComments:]
		}
		for _, c := range comments {
			b.WriteString("- " + strings.ReplaceAll(Cut(strings.TrimSpace(c), maxPromptComment), "\n", "\n  ") + "\n")
		}
		b.WriteString("\n")
	}
	if pc := strings.TrimSpace(r.ProjectBlock); pc != "" {
		b.WriteString(pc)
		b.WriteString("\n\n")
	}
	if n := strings.TrimSpace(r.Note); n != "" {
		b.WriteString("### Guidance from the operator for this plan\n\n")
		b.WriteString(Cut(n, MaxNoteBytes))
		b.WriteString("\n\n")
	}
	if pb := strings.TrimSpace(r.PlaybookBlock); pb != "" {
		b.WriteString(pb)
		b.WriteString("\n\nPlan the change the way this playbook approaches this kind of task; the steps and checks should follow it.\n\n")
	}
	b.WriteString(outputContract)
	return b.String()
}

const outputContract = `## Output

Reply with ONLY one JSON object, no prose before or after it and no code fence:

{
  "summary": "two or three sentences: what changes and why",
  "steps": [
    {"id": "s1", "title": "imperative, under 80 characters", "detail": "what to do and how, briefly",
     "files": ["path/relative/to/repo.go"], "size": "S", "shared": false, "dependsOn": []}
  ],
  "flow": {
    "nodes": [{"id": "n1", "label": "short component name", "status": "changed"}],
    "edges": [{"from": "n1", "to": "n2", "label": "when or what", "new": false}]
  },
  "questions": [
    {"id": "q1", "text": "a decision the person must make", "options": ["option A", "option B"], "recommended": 0}
  ],
  "assumptions": ["what you assumed without being able to check it"],
  "risks": ["what could break, and where"],
  "checks": ["a command or test name that will show the change works"]
}

Rules:
- steps: 2 to 8 ordered steps; files are repository-relative paths you expect to change (existing or new); size S/M/L; shared is true when the step changes code that other features also use. dependsOn lists the ids of EARLIER steps that must land first; leave it empty when a step can be built in parallel. The person may split the plan into one issue per step, each done by its own agent on its own branch, so make each step a change that builds and passes its tests on its own.
- flow: 3 to 12 nodes for the components the change touches and their neighbours. status is "new" (added by this change), "changed", "unchanged" or "external" (outside the repository: an API, a service). Edges show how data or control moves; "new": true for a connection this change adds.
- questions: only real decisions you cannot make from the issue and the code (0 to 3). Each has 2 to 4 options; recommended is the index of the option you would pick, or omit it.
- checks: concrete commands or test names in this repository's own conventions; include the new test you expect.
- No secrets, tokens or personal data in any field.
`

// ParseOutput reads the planner's reply: the first JSON object in it that
// carries steps or a summary.
func ParseOutput(text string) (Content, error) {
	const maxTries = 64
	tries := 0
	for i := strings.IndexByte(text, '{'); i >= 0 && tries < maxTries; tries++ {
		var raw map[string]json.RawMessage
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		if err := dec.Decode(&raw); err == nil {
			if _, hasSteps := raw["steps"]; hasSteps {
				return decodeContent(text[i : i+int(dec.InputOffset())])
			}
			if _, hasSummary := raw["summary"]; hasSummary {
				return decodeContent(text[i : i+int(dec.InputOffset())])
			}
		}
		next := strings.IndexByte(text[i+1:], '{')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return Content{}, errors.New("issueplan: the planner's reply has no plan object")
}

func decodeContent(obj string) (Content, error) {
	var c Content
	if err := json.Unmarshal([]byte(obj), &c); err != nil {
		return Content{}, fmt.Errorf("issueplan: the planner's plan does not parse: %w", err)
	}
	c = Normalize(c)
	if len(c.Steps) == 0 && strings.TrimSpace(c.Summary) == "" {
		return Content{}, errors.New("issueplan: the planner's plan has no steps and no summary")
	}
	return c, nil
}
