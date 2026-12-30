package issueplan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// DraftInput is one planner turn.
type DraftInput struct {
	Runner  agent.Runner
	Profile config.AgentProfile
	Request Request
	// Dir is the planner's working directory (a Checkout's Dir).
	Dir    string
	LogDir string
	Logger agent.Logger
	// OnProgress, when non-nil, is called after each assistant event.
	OnProgress    func(agent.TurnResult)
	ReadTimeoutMs int
	TurnTimeoutMs int
	// DefaultIsolation is agent.isolation; ProjectDir the WORKFLOW.md
	// directory, whose .itervox secrets the sandbox hides.
	DefaultIsolation string
	ProjectDir       string
	// Egress is the planner's egress (agent.egress), resolved by the
	// caller; nil leaves the sandbox's network open.
	Egress *agent.EgressInputs
	// Env are NAME=value entries for the planner's environment, and
	// PathPrepend a directory put first on its PATH: the read-only research
	// bridge (#412).
	Env         []string
	PathPrepend string
}

// ErrPlannerFailed wraps a failed planner turn.
var ErrPlannerFailed = errors.New("issueplan: the planner turn failed")

// Draft runs one planner turn in in.Dir and returns the plan it wrote and
// what it cost. The turn uses the sandbox permission mode whatever the
// profile says: planning reads, it does not change anything.
func Draft(ctx context.Context, in DraftInput) (Content, Tokens, error) {
	if in.Runner == nil {
		return Content{}, Tokens{}, errors.New("issueplan: runner is nil")
	}
	if in.Profile.Command == "" {
		return Content{}, Tokens{}, ErrNoPlanner
	}
	mode := config.ResolveIsolation(in.Profile.Isolation, in.DefaultIsolation)
	iin := agent.RunIsolationInputs("", in.Dir, in.ProjectDir, in.Profile)
	if mode == config.IsolationProcess {
		iin.Egress = in.Egress
	}
	iso, err := agent.PrepareIsolation(mode, iin, nil)
	if err != nil {
		return Content{}, Tokens{}, fmt.Errorf("%w: %v", ErrPlannerFailed, err)
	}
	defer iso.Close()
	ctx = agent.WithIsolation(ctx, iso)
	backend := config.ProfileRunsBackend(in.Profile, "")
	ctx = agent.WithSetEnv(ctx, config.ProfileModelServerEnv(in.Profile, backend, ""))
	for _, kv := range in.Env {
		ctx = agent.WithSetEnv(ctx, kv)
	}
	if in.PathPrepend != "" {
		env := agent.RunEnvFrom(ctx)
		env.PathPrepend = in.PathPrepend
		ctx = agent.WithRunEnv(ctx, env)
	}
	timeouts := config.ProfileTimeouts(in.Profile, backend, "", config.RunTimeouts{ReadMs: in.ReadTimeoutMs, TurnMs: in.TurnTimeoutMs})

	var sessionID string
	res, err := in.Runner.RunTurn(ctx, in.Logger, in.OnProgress, &sessionID, BuildPrompt(in.Request),
		in.Dir, in.Profile.Command, "", in.LogDir, timeouts.ReadMs, timeouts.TurnMs, agent.PermissionSandbox)
	tokens := Tokens{Input: res.InputTokens, Output: res.OutputTokens}
	if err != nil {
		return Content{}, tokens, fmt.Errorf("%w: %v", ErrPlannerFailed, err)
	}
	if res.Failed {
		return Content{}, tokens, fmt.Errorf("%w: %s", ErrPlannerFailed, Cut(strings.TrimSpace(firstNonEmpty(res.FailureText, res.ResultText)), 300))
	}
	parts := append(append([]string{}, res.AllTextBlocks...), res.LastText, res.ResultText)
	limit := func(c Content) Content {
		if in.Request.QuestionLimit == nil {
			return c
		}
		return LimitQuestions(c, in.Request.questionLimit())
	}
	// The reply is usually the last block: try it first.
	for i := len(parts) - 1; i >= 0; i-- {
		if c, err := ParseOutput(parts[i]); err == nil {
			return limit(c), tokens, nil
		}
	}
	c, err := ParseOutput(strings.Join(parts, "\n"))
	if err != nil {
		return c, tokens, err
	}
	return limit(c), tokens, nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
