// Package planreply renders a plan's open questions for a person outside
// the dashboard, in a tracker comment or a Slack thread, and reads their
// reply back into answers and a message for the planner (#409). It is
// stdlib only, so the daemon and the hub's Slack channel share it (the hub
// imports no daemon package).
//
// A reply answers a question per line, or several on one line separated by
// ";" (a Slack reply box has one line): "Q1: B" picks option B of the
// first question (a number or the option's own text works too), and
// "Q2: other — <text>" (or "Q2: <text>") answers in the person's own
// words. Every other line goes to the planner as a message. A reply never
// approves a plan: approving stays on the plan's own surfaces.
package planreply

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Question is an open question as the plan holds it.
type Question struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Options     []string `json:"options,omitempty"`
	Recommended *int     `json:"recommended,omitempty"`
}

// Marker ends every message that asks a plan's questions, so the daemon
// can leave its own question comments out of what the planner reads.
const Marker = "<!-- itervox:plan-questions -->"

// HowToReply says how to answer, for the line under the questions.
const HowToReply = "Reply with a line per question, or separate them with `;`: `Q1: B; Q2: other — your own words`. Anything else goes to the planner as a message. Approving the plan stays on its Plan tab."

// Letter is the label of option i: A, B, C, …
func Letter(i int) string {
	if i < 0 || i >= 26 {
		return strconv.Itoa(i + 1)
	}
	return string(rune('A' + i))
}

// Style is how bold text is written: Markdown (a tracker comment) or
// Slack's mrkdwn.
type Style int

const (
	Markdown Style = iota
	Slack
)

func bold(s string, st Style) string {
	if st == Slack {
		return "*" + s + "*"
	}
	return "**" + s + "**"
}

// Render is the questions numbered Q1, Q2, … with their options lettered
// and the planner's pick marked, then how to reply. title heads it, when
// there is one.
func Render(title string, qs []Question, st Style) string {
	var b strings.Builder
	if title != "" {
		b.WriteString(title + "\n\n")
	}
	for i, q := range qs {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%s %s\n", bold(fmt.Sprintf("Q%d.", i+1), st), oneLine(q.Text))
		for j, opt := range q.Options {
			fmt.Fprintf(&b, "- %s. %s", Letter(j), oneLine(opt))
			if q.Recommended != nil && *q.Recommended == j {
				b.WriteString(" (recommended)")
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\n" + HowToReply + "\n")
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// answerLine is "Q<n>" (or a question id such as "q2") then ":", ".", ")"
// or a dash, then the answer.
var answerLine = regexp.MustCompile(`^\s*(?i:q)(\d{1,2})\s*[:.)\x{2013}\x{2014}-]\s*(.*?)\s*$`)

// otherAnswer is "other" then a separator and the person's own words.
var otherAnswer = regexp.MustCompile(`^(?i:other)\s*[:\x{2013}\x{2014}-]\s*(.+)$`)

// The bounds of what Parse returns, in bytes: the plan's own
// (issueplan.MaxAnswerBytes and MaxNoteBytes), so the daemon takes every
// reply Parse reads.
const (
	MaxAnswerBytes  = 4 << 10
	MaxMessageBytes = 16 << 10
)

// Parse reads a reply to qs: the answers by question id (an option's text,
// or the person's own words) and the message (every other line), each cut
// to its bound. A line naming a question qs does not have is part of the
// message.
func Parse(qs []Question, text string) (answers map[string]string, message string) {
	answers = map[string]string{}
	var rest []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if !answerLine.MatchString(line) {
			rest = append(rest, line) // a message line is kept as written
			continue
		}
		for _, seg := range strings.Split(line, ";") {
			if strings.TrimSpace(seg) == "" {
				continue
			}
			m := answerLine.FindStringSubmatch(seg)
			n := 0
			if m != nil {
				n, _ = strconv.Atoi(m[1])
			}
			if n < 1 || n > len(qs) || m[2] == "" {
				rest = append(rest, strings.TrimSpace(seg))
				continue
			}
			answers[qs[n-1].ID] = cut(answerFor(qs[n-1], m[2]), MaxAnswerBytes)
		}
	}
	if len(answers) == 0 {
		answers = nil
	}
	return answers, cut(strings.TrimSpace(strings.Join(rest, "\n")), MaxMessageBytes)
}

// cut cuts s to at most n bytes at a character boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// answerFor is what a reply's answer says for q: an option by its letter,
// number or text, else the person's own words.
func answerFor(q Question, s string) string {
	if m := otherAnswer.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1])
	}
	label := strings.TrimRight(s, ".)")
	if len(label) == 1 {
		if c := strings.ToUpper(label)[0]; c >= 'A' && int(c-'A') < len(q.Options) {
			return q.Options[c-'A']
		}
	}
	if n, err := strconv.Atoi(label); err == nil && n >= 1 && n <= len(q.Options) {
		return q.Options[n-1]
	}
	for _, opt := range q.Options {
		if strings.EqualFold(strings.TrimSpace(opt), strings.TrimSpace(s)) {
			return opt
		}
	}
	return s
}
