package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/server"
)

// Rendering of `itervox watch` (#240): the status header, the lanes, the
// prompts waiting for a human and the event lines, as text (coloured or
// plain) or as JSON lines.

// paint colours text with ANSI SGR codes when true; plain otherwise.
type paint bool

// SGR codes watch uses.
const (
	sgrBold    = "1"
	sgrDim     = "2"
	sgrRed     = "31"
	sgrGreen   = "32"
	sgrYellow  = "33"
	sgrMagenta = "35"
	sgrCyan    = "36"
)

func (p paint) c(code, s string) string {
	if !p || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// redactLine is agent-derived text made safe for a terminal line: known
// secret shapes redacted (before any cut, so a cut secret cannot slip
// through), control characters dropped, whitespace folded.
func redactLine(s string) string {
	s = logging.RedactString(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' ' // no escape sequence from agent text reaches the terminal
		}
		return r
	}, s)
	return oneLine(s)
}

// shellWord quotes s for a POSIX shell when it needs it (a GitHub "#12"
// would otherwise start a comment).
func shellWord(s string) string {
	shellSafe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@%+=,", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !shellSafe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command is an itervox command line that reaches the watched daemon.
func (w *watcher) command(verb, identifier string, rest ...string) string {
	parts := []string{"itervox", verb}
	for _, a := range w.opt.target {
		parts = append(parts, shellWord(a))
	}
	parts = append(parts, shellWord(identifier))
	return strings.Join(append(parts, rest...), " ")
}

// replyCommand answers an input request.
func (w *watcher) replyCommand(identifier string) string {
	return w.command("reply", identifier, `"<your answer>"`)
}

// approveCommand answers a guardrail approval request.
func (w *watcher) approveCommandLine(identifier string) string {
	return w.command("approve", identifier)
}

// prompt is one request waiting for a human.
type prompt struct {
	Identifier string `json:"identifier"`
	// Kind is "input" (a question), "approval" (a guardrail approval) or
	// "needs_person" (#389: an item no run waits on, answered or dismissed
	// in the dashboard).
	Kind    string `json:"kind"`
	Context string `json:"context"`
	// Command answers it; Reject (approvals only) refuses it with a reason.
	// Empty for a needs-person item: nothing answers it.
	Command string `json:"command"`
	Reject  string `json:"reject,omitempty"`
	// WaitingSince is when the request started waiting (RFC 3339, UTC);
	// absent when the daemon did not say.
	WaitingSince *time.Time `json:"waitingSince,omitempty"`
	// Reasons say why a held push needs a person, one line each with file
	// and line (guardrails.lanes; the text view prints the first few).
	Reasons []string `json:"reasons,omitempty"`
	// Draft is a question's drafted answer (suggest_input), shown and never
	// sent: watch reads only. The text view prints its first lines; Command
	// stays the plain reply, never one with the draft in it (the text is an
	// agent's, and pasting it into a shell line could run it).
	Draft *promptDraft `json:"draft,omitempty"`
	// pipeline marks a held pipeline change (an approval of a push that
	// changes guardrails.lanes.human files).
	pipeline bool
}

// watchReasonsShown is how many reasons the text view prints per prompt.
const watchReasonsShown = 3

// promptDraft is a drafted answer as watch prints it: each line clipped and
// stripped of terminal escapes.
type promptDraft struct {
	Text      string   `json:"text"`
	Sources   []string `json:"sources,omitempty"`
	DraftedBy string   `json:"draftedBy,omitempty"`
}

// watchDraftLinesShown is how many lines of a draft the text view prints.
const watchDraftLinesShown = 3

// draftOf is the drafted answer on a question row, ready for a terminal.
func draftOf(s *server.InputSuggestionView) *promptDraft {
	if s == nil || strings.TrimSpace(s.Text) == "" {
		return nil
	}
	d := &promptDraft{Text: clip(redactMultiline(s.Text), 1000), DraftedBy: clip(redactLine(s.DraftedBy), 60)}
	for _, src := range s.Sources {
		if src = clip(redactLine(src), 80); src != "" {
			d.Sources = append(d.Sources, src)
		}
	}
	return d
}

// redactMultiline is redactLine for each line of a multi-line text.
func redactMultiline(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = redactLine(l)
	}
	return strings.Join(lines, "\n")
}

// prompts lists the requests waiting for a human: the daemon's "Needs you"
// lane (server.BuildNeedsYou — its order, kind, one-line summary and
// waiting time), with the commands that answer each and, for a held push,
// the lane reasons from its input-required row. A daemon older than the
// lane, or one with nothing waiting, sends no needsYou; the same derivation
// then runs here over its input-required rows, so watch never words or
// orders the lane differently from the dashboard.
func (w *watcher) prompts(st *watchState) []prompt {
	lane := st.NeedsYou
	if lane == nil {
		lane = server.BuildNeedsYou(st.inputRows(), nil, "")
	}
	rows := make(map[string]watchInput, len(st.InputRequired))
	for _, in := range st.InputRequired {
		if in.waiting() {
			rows[in.Identifier] = in
		}
	}
	out := make([]prompt, 0, len(lane))
	for _, n := range lane {
		var since *time.Time
		if t, err := time.Parse(time.RFC3339, n.WaitingSince); err == nil && t.Year() > 1 {
			t = t.UTC()
			since = &t
		}
		// The summary is already one redacted line; redactLine again keeps
		// any escape sequence a daemon sent off the terminal.
		summary := clip(redactLine(n.Summary), 120)
		if n.Kind == server.NeedsYouQuestion {
			out = append(out, prompt{Identifier: n.Identifier, Kind: "input", Context: summary,
				Command: w.replyCommand(n.Identifier), WaitingSince: since, Draft: draftOf(n.Suggestion)})
			continue
		}
		if n.Kind == server.NeedsYouNeedsPerson { // #389: no run waits; never an approval
			out = append(out, prompt{Identifier: n.Identifier, Kind: "needs_person", Context: summary, WaitingSince: since})
			continue
		}
		pr := prompt{Identifier: n.Identifier, Kind: "approval", Context: summary,
			Command: w.approveCommandLine(n.Identifier), Reject: w.command("reply", n.Identifier, `"<why not>"`),
			WaitingSince: since, pipeline: n.Kind == server.NeedsYouPipelineChange}
		in := rows[n.Identifier]
		for _, r := range guardrails.LaneReasonLines(in.GuardrailLaneReasons, in.GuardrailLaneReasonsTotal, guardrails.MaxLaneReasonsShown) {
			pr.Reasons = append(pr.Reasons, clip(redactLine(r), 160))
		}
		out = append(out, pr)
	}
	return out
}

// renderPrompts is the NEEDS YOU block, oldest first. With live, each
// request shows how long it has waited (left out otherwise: the stream
// modes compare the view without it).
func (w *watcher) renderPrompts(b *strings.Builder, ps []prompt, now time.Time, live bool) {
	if len(ps) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s\n", w.p.c(sgrBold+";"+sgrYellow, "NEEDS YOU"))
	for _, pr := range ps {
		label, mark := "question", "?"
		switch {
		case pr.pipeline:
			label, mark = "pipeline change", "!"
		case pr.Kind == "approval":
			label, mark = "approval", "!"
		case pr.Kind == "needs_person":
			label, mark = "needs a person", "*"
		}
		wait := ""
		if live && pr.WaitingSince != nil {
			wait = shortDuration(max(now.Sub(*pr.WaitingSince), 0)) + "  "
		}
		fmt.Fprintf(b, "  %s %-10s %s%s: %s\n", w.p.c(sgrBold+";"+sgrYellow, mark), pr.Identifier, w.p.c(sgrDim, wait), label, pr.Context)
		for i, r := range pr.Reasons {
			if i == watchReasonsShown {
				fmt.Fprintf(b, "      %s\n", w.p.c(sgrDim, "why: … more in the dashboard's Lanes view"))
				break
			}
			fmt.Fprintf(b, "      %s %s\n", w.p.c(sgrDim, "why:"), r)
		}
		w.renderDraft(b, pr.Draft)
		if pr.Command == "" {
			fmt.Fprintf(b, "      %s %s\n", w.p.c(sgrYellow, "→"), w.p.c(sgrDim, "the issue keeps running; dismiss it in the dashboard's Needs you"))
			continue
		}
		fmt.Fprintf(b, "      %s %s\n", w.p.c(sgrYellow, "→"), w.p.c(sgrBold, pr.Command))
		if pr.Reject != "" {
			fmt.Fprintf(b, "      %s\n", w.p.c(sgrDim, "to refuse it: "+pr.Reject))
		}
	}
}

// renderDraft prints a question's drafted answer under it: the first lines
// and the sources. Sending it stays a person's reply (the dashboard's Send,
// or the reply command with the text).
func (w *watcher) renderDraft(b *strings.Builder, d *promptDraft) {
	if d == nil {
		return
	}
	head := "draft:"
	if d.DraftedBy != "" {
		head = "draft by " + d.DraftedBy + ":"
	}
	for i, line := range strings.Split(d.Text, "\n") {
		if i == watchDraftLinesShown {
			fmt.Fprintf(b, "      %s\n", w.p.c(sgrDim, "… the rest in the dashboard's Needs you lane"))
			break
		}
		if i == 0 {
			fmt.Fprintf(b, "      %s %s\n", w.p.c(sgrDim, head), clip(line, 160))
			continue
		}
		fmt.Fprintf(b, "      %s %s\n", strings.Repeat(" ", len(head)), clip(line, 160))
	}
	if len(d.Sources) > 0 {
		fmt.Fprintf(b, "      %s %s\n", w.p.c(sgrDim, "from:"), strings.Join(d.Sources, ", "))
	}
}

// laneWho is a lane's "profile · backend reviewer @host".
func laneWho(r watchRunning) string {
	who := r.Backend
	if r.Profile != "" {
		who = r.Profile + " · " + cmpStr(r.Backend, "?")
	}
	if r.Kind != "" && r.Kind != "worker" {
		who += " " + r.Kind
	}
	if r.WorkerHost != "" {
		who += " @" + r.WorkerHost
	}
	return who
}

// renderStatus is the header and the lanes (and, unless issueOnly, the
// prompts and the other queues). Without live, the fields that change on
// every poll (elapsed time, tokens, cost, retry due times) are left out:
// that view is what the stream modes compare to decide whether to print
// again.
func (w *watcher) renderStatus(s *watchState, now time.Time, live bool) string {
	var b strings.Builder
	p := w.p
	slotBound := s.DispatchPressure.EligibleWaiting > 0 && len(s.Running) >= s.MaxConcurrentAgents
	depBound := s.DispatchPressure.BlockedByDependency > 0 && len(s.Running) < s.MaxConcurrentAgents
	prompts := w.prompts(s)
	fmt.Fprintf(&b, "%s · %d/%d running · %d queued · %d retrying · %d waiting for you · %d waiting for a slot · %d blocked by dependencies · %d paused\n",
		p.c(sgrBold, "itervox"), len(s.Running), s.MaxConcurrentAgents, len(s.AutomationQueue), len(s.Retrying), len(prompts),
		s.DispatchPressure.EligibleWaiting, s.DispatchPressure.BlockedByDependency, len(s.Paused))
	switch {
	case slotBound:
		b.WriteString(p.c(sgrYellow, "slot-bound: every slot is busy and work is waiting (itervox workers N adds slots)") + "\n")
	case depBound:
		b.WriteString(p.c(sgrYellow, "dependency-bound: slots are free, but the waiting work is blocked by its dependencies") + "\n")
	}
	if dp := s.DispatchPaused; dp != nil { // #213
		line := "ALL DISPATCH PAUSED — running agents continue, nothing new starts"
		if dp.Halt { // #375
			line = "HALTED — every agent was stopped, nothing starts"
		}
		if dp.Reason != "" {
			line += ": " + redactLine(dp.Reason)
		}
		b.WriteString(p.c(sgrBold+";"+sgrMagenta, line) + " (itervox resume)\n")
	}
	if w.opt.hubLine != nil {
		if h := w.opt.hubLine(); h != "" {
			b.WriteString(p.c(sgrCyan, "hub: "+h) + "\n")
		}
	}
	if len(s.Running) > 0 {
		b.WriteString("\n")
	}
	for _, r := range s.Running {
		if w.opt.issue != "" && r.Identifier != w.opt.issue {
			continue
		}
		elapsed, tokens, cost := "", "", ""
		if live {
			elapsed = shortDuration(time.Duration(r.ElapsedMs) * time.Millisecond)
			tokens = fmtTokens(r.Tokens) + " tok"
			if r.CostUSDEstimated != nil {
				cost = fmt.Sprintf("$%.2f", *r.CostUSDEstimated)
			}
		}
		colour := sgrGreen
		if r.Kind == "reviewer" {
			colour = sgrCyan
		}
		lane := fmt.Sprintf("%s %s %-36s %-24s %7s  turn %-3d %9s %6s", p.c(colour, "●"), p.c(sgrBold, fmt.Sprintf("%-10s", r.Identifier)),
			clip(redactLine(cmpStr(r.Title, r.State)), 36), clip(laneWho(r), 24), elapsed, r.TurnCount, tokens, cost)
		b.WriteString(strings.TrimRight(lane, " ") + "\n")
		if a := w.activity[r.Identifier].line; a != "" {
			fmt.Fprintf(&b, "    %s %s\n", p.c(sgrDim, "›"), clip(a, 110))
		}
	}
	if w.opt.issue != "" {
		return b.String()
	}
	w.renderPrompts(&b, prompts, now, live)
	section := func(title string, n int) bool {
		if n == 0 {
			return false
		}
		fmt.Fprintf(&b, "\n%s\n", p.c(sgrBold, title))
		return true
	}
	if section("RETRYING", len(s.Retrying)) {
		for _, r := range s.Retrying {
			in := ""
			if live {
				in = "now"
				if d := r.DueAt.Sub(now); d > 0 {
					in = "in " + shortDuration(d)
				}
			}
			fmt.Fprintf(&b, "  %s attempt %-3d %-9s %s\n", p.c(sgrYellow, fmt.Sprintf("%-10s", r.Identifier)), r.Attempt, in, clip(redactLine(r.Error), 70))
		}
	}
	if section("QUEUED AUTOMATIONS", len(s.AutomationQueue)) {
		for _, q := range s.AutomationQueue {
			fmt.Fprintf(&b, "  %-10s %-24s %s\n", q.Identifier, clip(q.AutomationID, 24), strings.ReplaceAll(q.Reason, "_", " "))
		}
	}
	if section("PAUSED", len(s.Paused)) {
		for _, id := range s.Paused {
			line := "  " + p.c(sgrMagenta, fmt.Sprintf("%-10s", id))
			if reason := s.PauseReasons[id]; reason != "" {
				line += " " + strings.ReplaceAll(reason, "_", " ")
			}
			b.WriteString(strings.TrimRight(line, " ") + "\n")
		}
	}
	if len(s.Running)+len(s.Retrying)+len(s.InputRequired)+len(s.AutomationQueue)+len(s.Paused)+s.DispatchPressure.EligibleWaiting == 0 {
		b.WriteString("\nNothing running or waiting.\n")
	}
	return b.String()
}

// emitText is the stream mode (no terminal, --events-only, --once): the
// status when it changed, with a time stamp, then each event once.
func (w *watcher) emitText(st *watchState, stErr error, events []server.FeedEvent, gap *feedGap, now time.Time) {
	switch {
	case st != nil:
		if key := w.renderStatus(st, now, false); key != w.lastKey || w.opt.once {
			w.lastKey = key
			view := w.renderStatus(st, now, true)
			if w.opt.once {
				_, _ = io.WriteString(w.out, view)
			} else {
				_, _ = fmt.Fprintf(w.out, "--- %s ---\n%s", now.Format(time.RFC3339), view)
			}
		}
	case stErr != nil:
		msg := "itervox watch: " + stErr.Error() + " (retrying)\n"
		if msg != w.lastKey && !w.opt.once {
			w.lastKey = msg
			_, _ = io.WriteString(w.out, msg)
		}
	}
	if len(events) > 0 && st != nil && !w.opt.eventsOnly {
		_, _ = fmt.Fprintln(w.out)
	}
	w.printEvents(events, gap)
}

// drawPanel is the terminal panel: cleared and redrawn in place each tick
// (a plain clear-screen sequence; the terminal's mode is never touched).
func (w *watcher) drawPanel(st *watchState, stErr error, events []server.FeedEvent, gap *feedGap, now time.Time) {
	if gap != nil {
		w.recent = append(w.recent, w.p.c(sgrDim, gapText(gap)))
	}
	for _, ev := range events {
		if w.wantEvent(ev) {
			line, _ := w.eventText(ev)
			w.recent = append(w.recent, line)
		}
	}
	if n := len(w.recent) - watchRecentEvents; n > 0 {
		w.recent = append([]string(nil), w.recent[n:]...)
	}
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	cursor := ""
	if w.cursor >= 0 && !w.feedOff {
		cursor = fmt.Sprintf(" · feed #%d", w.cursor)
	}
	b.WriteString(w.p.c(sgrDim, now.Format("15:04:05")+"  itervox watch · Ctrl-C to quit"+cursor) + "\n")
	switch {
	case st != nil:
		b.WriteString(w.renderStatus(st, now, true))
	case stErr != nil:
		b.WriteString(w.p.c(sgrRed, "itervox watch: "+stErr.Error()+" (retrying)") + "\n")
	}
	if len(w.recent) > 0 {
		fmt.Fprintf(&b, "\n%s\n", w.p.c(sgrBold, "EVENTS"))
		for _, l := range w.recent {
			b.WriteString("  " + l + "\n")
		}
	}
	_, _ = io.WriteString(w.out, b.String())
}
