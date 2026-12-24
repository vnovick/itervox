package orchestrator

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/prdetector"
)

// prRepoTimeout bounds one git or gh read of the project's repository.
const prRepoTimeout = 10 * time.Second

// prRepo is the "owner/repo" on github.com this project's pull requests
// live in (#398), read from the repository itself: workspace.clone_url,
// else the origin remote of the repository at workspace.root or beside
// WORKFLOW.md, else what gh reports for that repository. "" when none of
// them names one: the PR detector then follows no pull request link from
// the issue's text (fail closed). Read once per orchestrator, on a worker
// goroutine; load-time config, no cfgMu.
func (o *Orchestrator) prRepo(ctx context.Context) string {
	o.prRepoOnce.Do(func() { o.prRepoValue = resolvePRRepo(ctx, o.cfg, o.prRepoGH) })
	return o.prRepoValue
}

// resolvePRRepo is prRepo's read. gh, when set, stands in for `gh repo
// view --json nameWithOwner --jq .nameWithOwner` run in a directory.
func resolvePRRepo(ctx context.Context, cfg *config.Config, gh func(ctx context.Context, dir string) string) string {
	if cfg == nil {
		return ""
	}
	if r := prdetector.RepoFromRemote(cfg.Workspace.CloneURL); r != "" {
		return r
	}
	var dirs []string
	if root := strings.TrimSpace(cfg.Workspace.Root); root != "" {
		dirs = append(dirs, root)
	}
	if wf := strings.TrimSpace(cfg.WorkflowPath); wf != "" {
		dirs = append(dirs, filepath.Dir(wf))
	}
	for _, dir := range dirs {
		rctx, cancel := context.WithTimeout(ctx, prRepoTimeout)
		out, err := gitexec.Command(rctx, dir, "remote", "get-url", "origin").Output()
		cancel()
		if err == nil {
			if r := prdetector.RepoFromRemote(string(out)); r != "" {
				return r
			}
		}
	}
	if gh == nil {
		gh = ghRepoView
	}
	for _, dir := range dirs {
		if r := prdetector.RepoFromRemote("https://github.com/" + strings.TrimSpace(gh(ctx, dir))); r != "" {
			return r
		}
	}
	return ""
}

// ghRepoView asks gh which repository dir is ("owner/repo"), "" on any
// failure.
func ghRepoView(ctx context.Context, dir string) string {
	rctx, cancel := context.WithTimeout(ctx, prRepoTimeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, "gh", "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner")
	cmd.Dir = dir
	cmd.Env = gitexec.Environ()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}
