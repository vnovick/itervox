package answers

import (
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/memory"
)

// Repeated answers (docs/design/manager.md §5): a question answered the
// same way on RepeatIssues issues proposes a memory entry, so the next
// agent has the answer in its prompt and stops asking. Questions are
// grouped by similarity, but "the same way" is judged on the answers with
// negation kept (memory.Similarity): "Round to the cent" and "Do not round
// to the cent" are opposite answers, never one answer given twice.

// RepeatIssues is how many issues must have had the question answered the
// same way.
const RepeatIssues = 3

// Similarity thresholds: questions are agents' wordings of one question,
// so they need less in common than two answers that count as the same.
const (
	repeatQuestionSimilarity = 0.5
	repeatAnswerSimilarity   = memory.DuplicateSimilarity
)

// ViaAgent is the Via of an answer an agent sent (provide_input): not a
// person's, so it never counts toward a repeat.
const ViaAgent = "agent"

// Repeat is a question answered the same way on several issues.
type Repeat struct {
	// Question and Answer are the latest entry's.
	Question string
	Answer   string
	// Issues are the issues it was answered on, oldest first, one each.
	Issues []string
}

// FindRepeat reports whether latest repeats an answer people gave to the
// same question: entries (the log, latest included or not) whose question
// is like latest's and whose answer is the same as latest's, on at least
// RepeatIssues different issues. Agents' answers never count.
func FindRepeat(entries []Entry, latest Entry) (Repeat, bool) {
	if latest.Via == ViaAgent || strings.TrimSpace(latest.Question) == "" || strings.TrimSpace(latest.Answer) == "" {
		return Repeat{}, false
	}
	issues := []string{}
	for _, e := range entries {
		if e.Via == ViaAgent || slices.Contains(issues, e.Identifier) || e.Identifier == latest.Identifier {
			continue
		}
		if memory.Similarity(e.Question, latest.Question) < repeatQuestionSimilarity ||
			memory.Similarity(e.Answer, latest.Answer) < repeatAnswerSimilarity {
			continue
		}
		issues = append(issues, e.Identifier)
	}
	issues = append(issues, latest.Identifier)
	if len(issues) < RepeatIssues {
		return Repeat{}, false
	}
	return Repeat{Question: latest.Question, Answer: latest.Answer, Issues: issues}, true
}
