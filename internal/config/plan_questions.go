package config

import "fmt"

// agent.plan_max_questions (#411): how many questions the planner asks the
// person per round of a plan.
const (
	// DefaultPlanMaxQuestions is the default, the 0 to 3 questions the
	// planner's prompt asked for before the setting existed.
	DefaultPlanMaxQuestions = 3
	// MaxPlanQuestions is the most questions a plan holds
	// (issueplan.MaxQuestions) and the setting's upper bound.
	MaxPlanQuestions = 6
)

// parsePlanMaxQuestions reads agent.plan_max_questions. A value outside 0
// to MaxPlanQuestions stops the load (and itervox doctor), so a typo never
// plans with a limit nobody chose.
func parsePlanMaxQuestions(agent map[string]any) (int, error) {
	n := intField(agent, "plan_max_questions", DefaultPlanMaxQuestions)
	if n < 0 || n > MaxPlanQuestions {
		return 0, fmt.Errorf("config: agent.plan_max_questions must be 0 to %d, got %d", MaxPlanQuestions, n)
	}
	return n, nil
}
