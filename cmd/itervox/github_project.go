package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/tracker/github"
)

// githubProjectConfig is tracker.github_project for the GitHub client: nil
// in label mode (no project number).
func githubProjectConfig(cfg *config.Config) *github.ProjectConfig {
	p := cfg.Tracker.GitHubProject
	if p == nil || p.Number <= 0 {
		return nil
	}
	return &github.ProjectConfig{Owner: p.Owner, Number: p.Number, StatusField: p.StatusField, Query: p.Query}
}

// GitHubProjectCheck is `itervox doctor`'s check of a GitHub project board
// (tracker.github_project): that the board and its status field can be read,
// and which configured states it has no option for (no issue can ever be
// in one, so it is never dispatched or never moved there).
type GitHubProjectCheck struct {
	Ran        bool
	Project    string // owner/number as configured
	SkipReason string
	Check      github.ProjectCheck
	// APIError is a redacted error from reading the board. Reported, never
	// fatal.
	APIError string
}

// projectChecker is the GitHub client's board check.
type projectChecker interface {
	CheckProject(ctx context.Context, extra ...string) (github.ProjectCheck, error)
}

// newProjectChecker is the client the daemon builds (buildTracker), as its
// board check; a variable so a test can stand in for it.
var newProjectChecker = func(cfg *config.Config) (projectChecker, error) {
	tr, err := buildTracker(cfg)
	if err != nil {
		return nil, err
	}
	pc, ok := tr.(projectChecker)
	if !ok {
		return nil, fmt.Errorf("the %T tracker cannot check a project board", tr)
	}
	return pc, nil
}

// checkGitHubProject reads the board's status field when the GitHub tracker
// is in project mode.
func checkGitHubProject(ctx context.Context, cfg *config.Config) GitHubProjectCheck {
	if cfg == nil || cfg.Tracker.Kind != "github" || githubProjectConfig(cfg) == nil {
		return GitHubProjectCheck{}
	}
	p := cfg.Tracker.GitHubProject
	owner := p.Owner
	if owner == "" {
		owner, _, _ = strings.Cut(cfg.Tracker.ProjectSlug, "/")
	}
	pc := GitHubProjectCheck{Project: fmt.Sprintf("%s/%d", owner, p.Number)}
	if strings.TrimSpace(cfg.Tracker.APIKey) == "" {
		pc.SkipReason = "tracker.api_key is empty (set GITHUB_TOKEN, or run `itervox doctor --deploy`, which loads .itervox/.env)"
		return pc
	}
	checker, err := newProjectChecker(cfg)
	if err != nil {
		pc.APIError = logging.RedactString(err.Error())
		return pc
	}
	check, err := checker.CheckProject(ctx, cfg.Tracker.WorkingState, cfg.Tracker.FailedState)
	if err != nil {
		pc.APIError = logging.RedactString(err.Error())
		return pc
	}
	pc.Ran, pc.Check = true, check
	return pc
}

func renderGitHubProjectCheck(b *strings.Builder, pc GitHubProjectCheck) {
	switch {
	case pc.Project == "":
		return
	case pc.SkipReason != "":
		fmt.Fprintf(b, "GitHub project %s: not checked — %s\n", pc.Project, pc.SkipReason)
	case pc.APIError != "":
		fmt.Fprintf(b, "WARNING: GitHub project %s could not be read: %s — the token needs access to the project (a classic token needs the project scope)\n",
			pc.Project, pc.APIError)
	case len(pc.Check.Missing) > 0:
		fmt.Fprintf(b, "WARNING: GitHub project %s: %q has no option for %s (its options: %s) — add the options on the board, or rename the states\n",
			pc.Project, pc.Check.Field, strings.Join(pc.Check.Missing, ", "), strings.Join(pc.Check.Options, ", "))
	default:
		fmt.Fprintf(b, "GitHub project %s: states are its %q field (%s)\n", pc.Project, pc.Check.Field, strings.Join(pc.Check.Options, ", "))
	}
}
