package issueplan

import (
	"fmt"
	"strings"
)

// HandoffRole is the role part of an approved plan's handoff file name:
// <ISO8601>_plan.md.
const HandoffRole = "plan"

// maxHandoffBytes bounds the rendered handoff.
const maxHandoffBytes = 24 << 10

// RenderHandoff is the Markdown an approved plan becomes for the issue's
// next worker run (its first entry in "Prior Agent Handoffs"). hotspots are
// the steps' failure-hotspot matches (MatchHotspots), each written as a
// short note under its step; a plan without matches renders as it did
// before the notes existed.
func RenderHandoff(p Plan, hotspots map[string][]HotspotMatch) string {
	var b strings.Builder
	b.WriteString("# Approved plan\n\n")
	fmt.Fprintf(&b, "The operator approved this plan (revision %d) for %s before this run. Follow it. ", p.Revision, p.Identifier)
	b.WriteString("Where the code shows a step is wrong or incomplete, do what the code needs and say in your own handoff which step you changed and why.\n")
	if !p.Grounded {
		b.WriteString("\nThe planner had no checkout of the repository and planned from the issue text alone: check every file it names.\n")
	}
	if s := strings.TrimSpace(p.Summary); s != "" {
		b.WriteString("\n## Summary\n\n" + s + "\n")
	}
	if len(p.Steps) > 0 {
		b.WriteString("\n## Steps\n")
		for i, s := range p.Steps {
			fmt.Fprintf(&b, "\n%d. **%s**", i+1, s.Title)
			var tags []string
			if s.Size != "" {
				tags = append(tags, "size "+s.Size)
			}
			if s.Shared {
				tags = append(tags, "changes shared code")
			}
			if len(tags) > 0 {
				b.WriteString(" (" + strings.Join(tags, ", ") + ")")
			}
			b.WriteString("\n")
			if d := strings.TrimSpace(s.Detail); d != "" {
				b.WriteString("   " + strings.ReplaceAll(d, "\n", "\n   ") + "\n")
			}
			if len(s.Files) > 0 {
				b.WriteString("   Files: `" + strings.Join(s.Files, "`, `") + "`\n")
			}
			writeHotspotNote(&b, hotspots[s.ID])
		}
	}
	if p.Flow != nil && len(p.Flow.Edges) > 0 {
		labels := map[string]FlowNode{}
		for _, n := range p.Flow.Nodes {
			labels[n.ID] = n
		}
		b.WriteString("\n## Flow\n\n")
		for _, e := range p.Flow.Edges {
			line := fmt.Sprintf("- %s → %s", nodeLabel(labels[e.From]), nodeLabel(labels[e.To]))
			if e.Label != "" {
				line += " (" + e.Label + ")"
			}
			if e.New {
				line += " [new]"
			}
			b.WriteString(line + "\n")
		}
	}
	if len(p.Questions) > 0 {
		b.WriteString("\n## Decisions\n")
		for _, q := range p.Questions {
			ans := strings.TrimSpace(p.Answers[q.ID])
			if ans == "" && q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(q.Options) {
				ans = q.Options[*q.Recommended] + " (the planner's recommendation; the operator did not choose)"
			}
			if ans == "" {
				ans = "not decided: choose the safest option and say which in your handoff"
			}
			fmt.Fprintf(&b, "\n- %s\n  Decision: %s\n", q.Text, ans)
		}
	}
	writeList(&b, "Assumptions", p.Assumptions)
	writeList(&b, "Risks", p.Risks)
	if len(p.Checks) > 0 {
		b.WriteString("\n## Done means\n\nRun these and report the results in your handoff:\n\n")
		for _, c := range p.Checks {
			b.WriteString("- `" + strings.ReplaceAll(c, "`", "'") + "`\n")
		}
	}
	if n := strings.TrimSpace(p.Note); n != "" {
		b.WriteString("\n## Operator guidance given to the planner\n\n" + n + "\n")
	}
	out := b.String()
	if len(out) > maxHandoffBytes {
		out = Cut(out, maxHandoffBytes) + "\n\n… (plan cut)\n"
	}
	return out
}

func nodeLabel(n FlowNode) string {
	if n.Status == NodeNew || n.Status == NodeChanged {
		return n.Label + " (" + n.Status + ")"
	}
	return n.Label
}

func writeList(b *strings.Builder, title string, items []string) {
	if len(items) == 0 {
		return
	}
	b.WriteString("\n## " + title + "\n\n")
	for _, it := range items {
		b.WriteString("- " + it + "\n")
	}
}
