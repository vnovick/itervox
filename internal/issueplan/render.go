package issueplan

import (
	"fmt"
	"strings"
)

// HandoffRole is the role part of an approved plan's handoff file name:
// <ISO8601>_plan.md.
const HandoffRole = "plan"

// maxHandoffBytes bounds the rendered handoff; maxHandoffMessage each
// operator message of the planning conversation in it.
const (
	maxHandoffBytes   = 32 << 10
	maxHandoffMessage = 1500
)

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
			if tags := StepTags(s); tags != "" {
				b.WriteString(" (" + tags + ")")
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
	if lines := FlowLines(p); len(lines) > 0 {
		b.WriteString("\n## Flow\n\n")
		for _, line := range lines {
			b.WriteString("- " + line + "\n")
		}
	}
	if len(p.Questions) > 0 {
		b.WriteString("\n## Decisions\n")
		for _, q := range p.Questions {
			ans := Decision(p, q)
			if ans == "" {
				ans = "not decided: choose the safest option and say which in your handoff"
			}
			fmt.Fprintf(&b, "\n- %s\n  Decision: %s\n", q.Text, ans)
		}
	}
	writeEarlierDecisions(&b, p.Rounds)
	writeList(&b, "Assumptions", p.Assumptions)
	writeList(&b, "Risks", p.Risks)
	if len(p.Checks) > 0 {
		b.WriteString("\n## Done means\n\nRun these and report the results in your handoff:\n\n")
		for _, c := range p.Checks {
			b.WriteString("- `" + strings.ReplaceAll(c, "`", "'") + "`\n")
		}
	}
	if refs := p.AllAttachments(); len(refs) > 0 {
		b.WriteString("\n## Files the operator attached while planning\n\nThey are in your working directory:\n\n")
		for _, a := range refs {
			fmt.Fprintf(&b, "- `%s` (%s, %s)\n", AttachmentPath(a), a.Type, humanBytes(a.Size))
		}
	}
	if n := strings.TrimSpace(p.Note); n != "" {
		b.WriteString("\n## Operator guidance given to the planner\n\n" + n + "\n")
	}
	writeOperatorMessages(&b, p.Rounds)
	out := b.String()
	if len(out) > maxHandoffBytes {
		out = Cut(out, maxHandoffBytes) + "\n\n… (plan cut)\n"
	}
	return out
}

// The parts of a plan every view of it shows alike (the approved plan's
// handoff, research's read of a plan), each view keeping its own framing.

// StepTags are a step's tags: "size S, changes shared code"; "" when it
// has none.
func StepTags(s Step) string {
	var tags []string
	if s.Size != "" {
		tags = append(tags, "size "+s.Size)
	}
	if s.Shared {
		tags = append(tags, "changes shared code")
	}
	return strings.Join(tags, ", ")
}

// FlowLines are the plan's flow, one line per edge: "Outbox (changed) →
// Tracker (post) [new]". Nil when it has no edges.
func FlowLines(p Plan) []string {
	if p.Flow == nil || len(p.Flow.Edges) == 0 {
		return nil
	}
	labels := map[string]FlowNode{}
	for _, n := range p.Flow.Nodes {
		labels[n.ID] = n
	}
	lines := make([]string, 0, len(p.Flow.Edges))
	for _, e := range p.Flow.Edges {
		line := fmt.Sprintf("%s → %s", nodeLabel(labels[e.From]), nodeLabel(labels[e.To]))
		if e.Label != "" {
			line += " (" + e.Label + ")"
		}
		if e.New {
			line += " [new]"
		}
		lines = append(lines, line)
	}
	return lines
}

// Decision is what was decided on q: the operator's answer, else the
// planner's recommendation, marked as one; "" when neither.
func Decision(p Plan, q Question) string {
	if ans := strings.TrimSpace(p.Answers[q.ID]); ans != "" {
		return ans
	}
	if q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(q.Options) {
		return q.Options[*q.Recommended] + " (the planner's recommendation; the operator did not choose)"
	}
	return ""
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

// writeEarlierDecisions lists what the operator decided in the planning
// conversation's earlier rounds; the current questions are the Decisions.
func writeEarlierDecisions(b *strings.Builder, rounds []Round) {
	var lines []string
	for _, r := range rounds {
		for _, q := range r.Questions {
			if ans := strings.TrimSpace(r.Answers[q.ID]); ans != "" {
				lines = append(lines, fmt.Sprintf("- %s\n  Decision: %s\n", q.Text, strings.ReplaceAll(ans, "\n", "\n  ")))
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	b.WriteString("\n## Decided earlier while planning\n\n")
	for _, l := range lines {
		b.WriteString(l)
	}
}

// writeOperatorMessages quotes what the operator wrote to the planner in
// each round, each message cut to maxHandoffMessage.
func writeOperatorMessages(b *strings.Builder, rounds []Round) {
	first := true
	for i, r := range rounds {
		m := strings.TrimSpace(r.Message)
		if m == "" {
			continue
		}
		if first {
			b.WriteString("\n## What the operator said while planning\n")
			first = false
		}
		if len(m) > maxHandoffMessage {
			m = Cut(m, maxHandoffMessage) + " …"
		}
		fmt.Fprintf(b, "\nRound %d:\n\n> %s\n", i+1, strings.ReplaceAll(m, "\n", "\n> "))
	}
}
