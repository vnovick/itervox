package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/prdetector"
)

// prRepoTimeout bounds one git or gh read of the project's repository.
const prRepoTimeout = 10 * time.Second

// prRepoRetryGap is how long after a failed read prRepo answers "" without
// reading again, so a repository that cannot be read does not run git and
// gh for every issue.
const prRepoRetryGap = time.Minute

// prRepo is the "owner/repo" on github.com this project's pull requests
// live in (#398), read from the repository itself: workspace.clone_url,
// else the origin remote of the repository at workspace.root or beside
// WORKFLOW.md, else the URL gh reports for that repository. "" when it is
// not known (yet): the PR detector then follows no pull request link from
// the issue's text (fail closed).
//
// Only a found repository is kept. A failed read is retried on a later
// call once prRepoRetryGap has passed, and logged (redacted) once per run
// of failures. The read uses its own timeout, never the caller's context,
// whose end would otherwise end the read; a caller whose context is
// already done gets "" without a read. Safe from any goroutine; load-time
// config, no cfgMu.
func (o *Orchestrator) prRepo(ctx context.Context) string {
	o.prRepoMu.Lock()
	if o.prRepoValue != "" {
		v := o.prRepoValue
		o.prRepoMu.Unlock()
		return v
	}
	now := time.Now()
	if ctx.Err() != nil || o.prRepoResolving || now.Before(o.prRepoNextTry) {
		o.prRepoMu.Unlock()
		return ""
	}
	o.prRepoResolving = true
	o.prRepoMu.Unlock()

	repo, err := resolvePRRepo(context.Background(), o.cfg, o.prRepoGH)

	o.prRepoMu.Lock()
	defer o.prRepoMu.Unlock()
	o.prRepoResolving = false
	if repo != "" {
		o.prRepoValue, o.prRepoFailLogged = repo, false
		return repo
	}
	o.prRepoNextTry = time.Now().Add(prRepoRetryGap)
	if !o.prRepoFailLogged {
		o.prRepoFailLogged = true
		msg := "no repository named"
		if err != nil {
			msg = logging.RedactString(err.Error())
		}
		slog.Warn("orchestrator: the project's GitHub repository could not be read; pull request links in issues are not followed until it can",
			"error", msg, "retry_after", prRepoRetryGap)
	}
	return ""
}

// resolvePRRepo is prRepo's read, with why it found nothing. gh, when set,
// stands in for `gh repo view --json url --jq .url` run in a directory.
func resolvePRRepo(ctx context.Context, cfg *config.Config, gh func(ctx context.Context, dir string) (string, error)) (string, error) {
	if cfg == nil {
		return "", errors.New("no configuration")
	}
	if r := prdetector.RepoFromRemote(cfg.Workspace.CloneURL); r != "" {
		return r, nil
	}
	var dirs []string
	if root := strings.TrimSpace(cfg.Workspace.Root); root != "" {
		dirs = append(dirs, root)
	}
	if wf := strings.TrimSpace(cfg.WorkflowPath); wf != "" {
		dirs = append(dirs, filepath.Dir(wf))
	}
	if len(dirs) == 0 {
		return "", errors.New("no workspace.clone_url on github.com, workspace.root or WORKFLOW.md directory to read")
	}
	var errs []error
	for _, dir := range dirs {
		rctx, cancel := context.WithTimeout(ctx, prRepoTimeout)
		out, err := gitexec.Command(rctx, dir, "remote", "get-url", "origin").Output()
		cancel()
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("git remote get-url origin in %s: %s", dir, boundedStderr(err)))
		default:
			if r := prdetector.RepoFromRemote(string(out)); r != "" {
				return r, nil
			}
			errs = append(errs, fmt.Errorf("the origin remote in %s is not a github.com repository", dir))
		}
	}
	if gh == nil {
		gh = ghRepoURL
	}
	for _, dir := range dirs {
		u, err := gh(ctx, dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("gh repo view in %s: %w", dir, err))
			continue
		}
		// The URL as gh gives it: a repository on any other host (GitHub
		// Enterprise) names no github.com repository.
		if r := prdetector.RepoFromRemote(u); r != "" {
			return r, nil
		}
		errs = append(errs, fmt.Errorf("gh reports %s in %s, not a github.com repository", strings.TrimSpace(u), dir))
	}
	return "", errors.Join(errs...)
}

// ghRepoURL asks gh for the URL of the repository dir is in.
func ghRepoURL(ctx context.Context, dir string) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, prRepoTimeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, "gh", "repo", "view", "--json", "url", "--jq", ".url")
	cmd.Dir = dir
	cmd.Env = gitexec.Environ()
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New(boundedStderr(err))
	}
	return string(out), nil
}

// maxStderrInReason bounds the stderr a git or gh failure carries into
// prRepo's warning.
const maxStderrInReason = 300

// boundedStderr is gitStderr (err with the command's redacted stderr)
// cut to at most maxStderrInReason bytes, on a rune boundary so the
// warning never carries a split UTF-8 character (git's stderr is localized).
func boundedStderr(err error) string {
	s := gitStderr(err)
	if len(s) > maxStderrInReason {
		cut := maxStderrInReason
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}
