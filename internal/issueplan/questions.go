package issueplan

import (
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// questionLimit is how many questions the planner may ask in r: the
// caller's QuestionLimit (agent.plan_max_questions), within 0 and
// MaxQuestions, else the setting's default.
func (r Request) questionLimit() int {
	if r.QuestionLimit == nil {
		return config.DefaultPlanMaxQuestions
	}
	return min(max(*r.QuestionLimit, 0), MaxQuestions)
}

// LimitQuestions keeps the first limit questions of c and lists the rest
// first under its assumptions, each with the option the planner
// recommended, so a question limit holds whatever the planner wrote. With
// limit 0 the plan asks nothing and can be approved without a round of
// questions. A negative limit keeps every question.
func LimitQuestions(c Content, limit int) Content {
	if limit < 0 || len(c.Questions) <= limit {
		return c
	}
	moved := make([]string, 0, len(c.Questions)-limit)
	for _, q := range c.Questions[limit:] {
		moved = append(moved, notAsked(q))
	}
	c.Questions = append([]Question{}, c.Questions[:limit]...)
	c.Assumptions = append(moved, c.Assumptions...)
	return c
}

// notAsked is a question past the limit, as an assumption.
func notAsked(q Question) string {
	s := "Not asked (question limit): " + strings.TrimSpace(q.Text)
	switch {
	case q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(q.Options):
		s += " Assumed: " + q.Options[*q.Recommended] + "."
	case len(q.Options) > 0:
		s += " Options: " + strings.Join(q.Options, "; ") + "."
	}
	return Cut(s, maxTextBytes)
}
