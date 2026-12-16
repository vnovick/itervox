package issueplan

import (
	"fmt"
	"strings"
)

// SubIssue is what one step becomes when a plan is split.
type SubIssue struct {
	StepID string
	Title  string
	Body   string
	// BlockerStepID is the step whose sub-issue blocks this one in the
	// tracker: the LAST of the step's dependencies in step order (an
	// adapter records one blocker, the issue it creates from). Every
	// dependency is named in Body. "" for a step that depends on none.
	BlockerStepID string
}

// maxSubIssueBody bounds a sub-issue's description.
const maxSubIssueBody = 16 << 10

// SplitPlan turns p's steps into sub-issues, in step order. parentTitle is
// the parent issue's title. A step depending on a step that is not in the
// plan is treated as independent.
func SplitPlan(p Plan, parentTitle string) []SubIssue {
	order := map[string]int{}
	for i, s := range p.Steps {
		order[s.ID] = i
	}
	out := make([]SubIssue, 0, len(p.Steps))
	for i, s := range p.Steps {
		sub := SubIssue{StepID: s.ID, Title: Cut(s.Title, maxTitleBytes)}
		last := -1
		for _, d := range s.DependsOn {
			if j, ok := order[d]; ok && j < i && j > last {
				last = j
			}
		}
		if last >= 0 {
			sub.BlockerStepID = p.Steps[last].ID
		}
		sub.Body = subIssueBody(p, parentTitle, i)
		out = append(out, sub)
	}
	return out
}

func subIssueBody(p Plan, parentTitle string, i int) string {
	s := p.Steps[i]
	var b strings.Builder
	fmt.Fprintf(&b, "Step %d of %d of %s", i+1, len(p.Steps), p.Identifier)
	if t := strings.TrimSpace(parentTitle); t != "" {
		fmt.Fprintf(&b, " (%s)", Cut(t, maxTitleBytes))
	}
	b.WriteString(", split from its approved plan. Do this step only; the other steps are separate issues.\n")
	if d := strings.TrimSpace(s.Detail); d != "" {
		b.WriteString("\n## This step\n\n" + d + "\n")
	}
	if len(s.Files) > 0 {
		b.WriteString("\n## Files\n\n")
		for _, f := range s.Files {
			b.WriteString("- `" + f + "`\n")
		}
	}
	if len(s.DependsOn) > 0 {
		b.WriteString("\n## Depends on\n\n")
		for _, d := range s.DependsOn {
			for j, o := range p.Steps {
				if o.ID == d {
					fmt.Fprintf(&b, "- Step %d: %s\n", j+1, o.Title)
				}
			}
		}
	}
	if sum := strings.TrimSpace(p.Summary); sum != "" {
		b.WriteString("\n## The whole change\n\n" + sum + "\n")
	}
	b.WriteString("\n## All steps\n\n")
	for j, o := range p.Steps {
		mark := ""
		if j == i {
			mark = " ← this issue"
		}
		fmt.Fprintf(&b, "%d. %s%s\n", j+1, o.Title, mark)
	}
	if len(p.Questions) > 0 {
		b.WriteString("\n## Decisions\n\n")
		for _, q := range p.Questions {
			ans := strings.TrimSpace(p.Answers[q.ID])
			if ans == "" && q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(q.Options) {
				ans = q.Options[*q.Recommended] + " (the planner's recommendation)"
			}
			if ans != "" {
				fmt.Fprintf(&b, "- %s %s\n", q.Text, ans)
			}
		}
	}
	if len(p.Checks) > 0 {
		b.WriteString("\n## Done means\n\nRun the checks that cover this step:\n\n")
		for _, c := range p.Checks {
			b.WriteString("- `" + strings.ReplaceAll(c, "`", "'") + "`\n")
		}
	}
	out := b.String()
	if len(out) > maxSubIssueBody {
		out = Cut(out, maxSubIssueBody) + "\n\n… (cut)\n"
	}
	return out
}
