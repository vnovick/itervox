package main

import (
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/server"
)

// Feed events in `itervox watch` (#240): one line per event of the
// daemon's feed (#213), with the command that answers an input request.

// eventText is one feed event as a line, and the command it asks for
// (input requests only).
func (w *watcher) eventText(ev server.FeedEvent) (line, command string) {
	p := w.p
	pl := ev.Payload
	who := strings.Trim(strings.Join(nonEmptyStrings(pl.Profile, pl.Backend, kindLabel(pl.RunKind)), " · "), " ")
	what, colour := strings.ReplaceAll(ev.Kind, "_", " "), ""
	switch ev.Kind {
	case "run_started":
		what = "started"
	case "run_finished":
		what, colour = "finished", sgrGreen
		if pl.Outcome != "" {
			what += ": " + pl.Outcome
		}
	case "run_failed":
		what, colour = "failed", sgrRed
		if pl.Outcome != "" {
			what += ": " + pl.Outcome
		}
		if pl.FaultClass == "exogenous" && pl.FaultCause != "" { // #390
			what += " (outside the run: " + pl.FaultCause + ")"
		}
	case "systemic_fault": // #390
		what, colour = "SYSTEMIC FAULT: "+cmpStr(pl.FaultCause, "?"), sgrBold+";"+sgrRed
		if pl.Count > 0 {
			what += fmt.Sprintf(" (%d issues)", pl.Count)
		}
		if pl.Until.IsZero() {
			what += "; no dispatch held"
		} else {
			what += "; new dispatches for it are held"
		}
	case "systemic_fault_cleared":
		what, colour = "systemic fault cleared: "+cmpStr(pl.FaultCause, "?"), sgrGreen
	case "pr_check_skipped":
		what = "check " + cmpStr(pl.Reason, "?") + " " + cmpStr(pl.Outcome, "failed") + " starts no run: "
		if pl.Kind == "ci_infra" {
			what += "it ended for an infrastructure reason"
		} else {
			what += "it also fails on the base branch"
		}
	case "input_required":
		colour = sgrBold + ";" + sgrYellow
		if pl.Kind == "guardrail_approval" {
			what, command = "wants approval to run a held command", w.approveCommandLine(ev.Identifier)
		} else {
			what, command = "is waiting for your input", w.replyCommand(ev.Identifier)
		}
	case "input_answered":
		what = "input answered"
		if pl.Via != "" {
			what += " via " + pl.Via
		}
	case "input_suggested":
		// The drafting profile is the line's "who"; the draft is under NEEDS YOU.
		what, colour = "has a drafted answer for its question", sgrYellow
	case "review_verdict":
		what = "review verdict: " + cmpStr(pl.Verdict, "?")
		if pl.Verdict == "approve" {
			colour = sgrGreen
		} else {
			colour = sgrYellow
		}
	case "pr_opened":
		what, colour = "opened a pull request "+pl.PRURL, sgrCyan
	case "pr_merged":
		what, colour = "pull request merged "+pl.PRURL, sgrGreen
	case "guardrail_blocked":
		what, colour = "guardrail refused a command", sgrRed
		if pl.Kind != "" {
			what += " (" + pl.Kind + ")"
		}
	case "egress_refused":
		what, colour = "egress refused", sgrRed
		if pl.Reason != "" {
			what += ": " + pl.Reason
		}
		if pl.Kind != "" {
			what += " (" + pl.Kind + ")"
		}
	case "guardrail_approved":
		what = "held command approved"
	case "label_transition":
		// #368: the daemon's own label edit, "Done: -a +b".
		what, colour = "labels "+cmpStr(pl.Reason, "edited"), sgrCyan
		if pl.Outcome == "failed" {
			what, colour = "label transition failed (retrying): "+pl.Reason, sgrRed
		}
	case "lesson_proposed":
		what = "proposed a lesson"
		if pl.MemoryID != "" {
			what += " (" + pl.MemoryID + ")"
		}
	case "brief_proposed":
		// An answer the manager keeps using (manager.md §5): never its text.
		project := cmpStr(pl.Project, "project")
		what = "proposed an answer for the " + project + " brief: itervox knowledge show " + project + " --proposal"
		if pl.Outcome == "merged" {
			what = "added an answer to the " + project + " brief proposal: itervox knowledge show " + project + " --proposal"
		}
	case "dispatch_paused":
		what, colour = "all dispatch paused", sgrMagenta
		if pl.Reason != "" {
			what += ": " + pl.Reason
		}
	case "dispatch_resumed":
		what = "dispatch resumed"
	case "halted": // #375
		what, colour = "HALTED", sgrRed
		if pl.Reason != "" {
			what += ": " + pl.Reason
		}
		if len(pl.Identifiers) > 0 {
			what += "; stopped " + strings.Join(pl.Identifiers, ", ")
		}
	case "issue_stopped": // #375
		what, colour = "stopped", sgrYellow
		if pl.Reason != "" {
			what += ": " + pl.Reason
		}
	case "stack_split": // guardrails.lanes.split
		what = "stack split: " + strings.ReplaceAll(cmpStr(pl.Outcome, "?"), "_", " ")
		if pl.Reason != "" {
			what += " (" + pl.Reason + ")"
		}
	case "session_stopped":
		what = "session stopped"
		if pl.Outcome != "" {
			what += ": " + pl.Outcome
		}
	case "session_interrupt_sent":
		what = "interrupt sent to session"
	case "policy_changed":
		what, colour = policyChangedText(pl), sgrBold+";"+sgrRed
	case "terminal_attached", "terminal_detached":
		what = "live terminal attached"
		if ev.Kind == "terminal_detached" {
			what = "live terminal detached"
		}
		if pl.Reason != "" {
			what += " (" + strings.ReplaceAll(pl.Reason, "_", "-") + ")"
		}
		if pl.Outcome != "" {
			what += ": " + strings.ReplaceAll(pl.Outcome, "_", " ")
		}
	}
	what = redactLine(what)
	if who != "" && ev.Kind != "dispatch_paused" && ev.Kind != "dispatch_resumed" && ev.Kind != "halted" && ev.Kind != "systemic_fault" {
		what += p.c(sgrDim, " ("+who+")")
	}
	id := ev.Identifier
	if id == "" {
		id = "-"
	}
	line = fmt.Sprintf("%s %s %-10s %s", p.c(sgrDim, ev.TS.Local().Format("15:04:05")), p.c(sgrDim, fmt.Sprintf("#%d", ev.Seq)), id, p.c(colour, what))
	if command != "" {
		line += "  " + p.c(sgrYellow, "→ ") + p.c(sgrBold, command)
	}
	return line, command
}

// policyChangedText is the line for a policy_changed event: the files that
// govern agents (names only) that changed while runs were active, the runs,
// and the warning when a running unsandboxed agent could have made it.
func policyChangedText(pl server.FeedPayload) string {
	files := cmpStr(strings.Join(pl.Files, ", "), "governing files")
	what := "POLICY CHANGED while agents ran: " + files
	if pl.Source == "run_exit" {
		what = "POLICY CHANGED during this run: " + files
	} else if len(pl.RunIDs) > 0 {
		what += " (active runs: " + strings.Join(pl.RunIDs, ", ") + ")"
	}
	if pl.PossiblyAgent {
		what += " — possibly changed by a running agent"
	}
	return what
}

func kindLabel(k string) string {
	if k == "worker" {
		return ""
	}
	return k
}

func nonEmptyStrings(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// gapText reports events that left the feed window unread.
func gapText(g *feedGap) string {
	return fmt.Sprintf("… events %d–%d left the daemon's feed before they were read; continuing from %d", g.after+1, g.oldest-1, g.oldest)
}

// wantEvent filters the events to --issue.
func (w *watcher) wantEvent(ev server.FeedEvent) bool {
	return w.opt.issue == "" || ev.Identifier == w.opt.issue
}

// printEvents prints events as lines (or JSON lines).
func (w *watcher) printEvents(events []server.FeedEvent, gap *feedGap) {
	if gap != nil {
		if w.opt.json {
			w.jsonLine(map[string]any{"type": "gap", "after": gap.after, "oldestSeq": gap.oldest})
		} else {
			_, _ = fmt.Fprintln(w.out, w.p.c(sgrDim, gapText(gap)))
		}
	}
	for _, ev := range events {
		if !w.wantEvent(ev) {
			continue
		}
		line, command := w.eventText(ev)
		if w.opt.json {
			w.jsonLine(watchEventJSON{Type: "event", FeedEvent: ev, Text: stripSGR(line), Command: command})
			continue
		}
		_, _ = fmt.Fprintln(w.out, line)
	}
}
