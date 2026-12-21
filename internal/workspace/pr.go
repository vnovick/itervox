package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logging"
)

// GetCurrentBranch returns the name of the current git branch in wsPath,
// or "" if the workspace is in detached HEAD state, git is unavailable, or
// any other error occurs. Callers should treat "" as "unknown / not on a
// feature branch".
func GetCurrentBranch(ctx context.Context, wsPath string) string {
	if wsPath == "" {
		return ""
	}
	cmd := gitexec.Command(ctx, wsPath, "rev-parse", "--abbrev-ref", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(out))
	if branch == "HEAD" {
		return "" // detached HEAD — not a named branch
	}
	return branch
}

// CheckoutBranch attempts to check out the named branch in wsPath.
// It first does a targeted git fetch for that branch (best-effort, so that
// remote-only branches are available locally), then runs git checkout.
// Returns a wrapped error if checkout fails; callers should log and continue.
func CheckoutBranch(ctx context.Context, wsPath, branch string) error {
	if wsPath == "" || branch == "" {
		return nil
	}
	// Best-effort fetch — makes the branch available if it was pushed to origin.
	fetchCmd := gitexec.Command(ctx, wsPath, "fetch", "origin", branch)
	_ = fetchCmd.Run()

	checkoutCmd := gitexec.Command(ctx, wsPath, "checkout", branch)
	if out, err := checkoutCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("checkout %s: %w: %s", branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RemoteHeadSHA returns the commit the remote-tracking ref of branch in
// wsPath points at (refs/remotes/origin/<branch>) — what the last push left
// on the remote, not unpushed local commits — or "" when it cannot be read.
// #173 records it as a managed PR's head.
func RemoteHeadSHA(ctx context.Context, wsPath, branch string) string {
	if wsPath == "" || branch == "" {
		return ""
	}
	out, err := gitexec.Command(ctx, wsPath, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch+"^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// LocalHeadSHA returns the commit HEAD points at in wsPath, or "" when it
// cannot be read. A PR lane (#389) reads it before a run's first turn, so
// the run's exit can list the commits the run made (CommitsSince).
func LocalHeadSHA(ctx context.Context, wsPath string) string {
	if wsPath == "" {
		return ""
	}
	out, err := gitexec.Command(ctx, wsPath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}").Output()
	if err != nil {
		return ""
	}
	if sha := strings.TrimSpace(string(out)); isFullSHA(sha) {
		return sha
	}
	return ""
}

// CommitsSince returns the commits on HEAD's first-parent line in wsPath
// since the commit since (since..HEAD), newest first and at most limit; nil
// when since is not a full commit id or git cannot list them. A PR lane
// (#389) reads it at a run's exit: the commits the run made, each of which
// may have been a head of its pull request. First parent only, so a merge
// of the base branch does not fill the list with the base's commits.
func CommitsSince(ctx context.Context, wsPath, since string, limit int) []string {
	if wsPath == "" || limit <= 0 || !isFullSHA(since) {
		return nil
	}
	out, err := gitexec.Command(ctx, wsPath, "rev-list", "--first-parent", "--max-count="+strconv.Itoa(limit), since+"..HEAD").Output()
	if err != nil {
		return nil
	}
	var shas []string
	for line := range strings.Lines(string(out)) {
		if sha := strings.TrimSpace(line); isFullSHA(sha) {
			shas = append(shas, sha)
		}
	}
	return shas
}

// isFullSHA reports whether s is a whole commit id: 40 (SHA-1) or 64
// (SHA-256) lowercase hex digits.
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return !strings.ContainsFunc(s, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') })
}

// FindOpenPRURL returns the URL of the open pull request for the current git
// branch in wsPath, or "" if no open PR is found (or on any error, including
// gh not installed, not a git repository, or a detached HEAD).
//
// The branch is passed to gh explicitly (#193). Without an argument gh picks
// the PR through the branch's upstream (branch.<name>.merge), and a worktree
// branch made from another branch of the shared bare clone tracked that
// branch: before #195 the bare clone's fetch refspec mapped origin's branches
// onto refs/heads/*, so git set up tracking for any of them (new branches
// are now created with --no-track, and #195's migration repairs old ones;
// the explicit argument stays as the guard). A worktree stacked
// on a blocker's branch therefore "found" the blocker's PR, the worker
// commented it on the dependent as its own, and the dependent's next run
// tried to check out the blocker's branch.
func FindOpenPRURL(ctx context.Context, wsPath string) string {
	if wsPath == "" {
		return ""
	}
	// Without a branch (not a git checkout, or a detached HEAD) there is no
	// upstream for gh to follow; its own resolution is used as before.
	return findOpenPRURL(ctx, wsPath, GetCurrentBranch(ctx, wsPath))
}

// FindOpenPRURLForBranch is the URL of the open pull request whose head is
// branch, asked from wsPath's repository, or "" (none, no branch, or any
// error).
func FindOpenPRURLForBranch(ctx context.Context, wsPath, branch string) string {
	if wsPath == "" || branch == "" {
		return ""
	}
	return findOpenPRURL(ctx, wsPath, branch)
}

func findOpenPRURL(ctx context.Context, wsPath, branch string) string {
	args := []string{"pr", "view"}
	if branch != "" {
		args = append(args, branch)
	}
	args = append(args, "--json", "url,state", "--jq", `select(.state=="OPEN").url`)
	// gh resolves the repository by running git itself, so in an agent's
	// worktree it gets the repository named for it (gitexec.EnvironFor).
	env, err := gitexec.EnvironFor(wsPath)
	if err != nil {
		slog.Warn("workspace: not asking gh for the pull request", "dir", wsPath, "error", err)
		return ""
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = wsPath
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// SetPRBase points the pull request at prURL to base (#73) and reports
// whether it changed anything. It reads the current base first so an already
// correct PR is left alone (no edit, no notification), then runs
// `gh pr edit <url> --base <base>`. GitHub refuses a base branch that does
// not exist on the remote; that error is returned for the caller to log.
func SetPRBase(ctx context.Context, prURL, base string) (bool, error) {
	if prURL == "" || base == "" {
		return false, nil
	}
	view := exec.CommandContext(ctx, "gh", "pr", "view", prURL, "--json", "baseRefName", "--jq", ".baseRefName")
	view.Env = gitexec.Environ()
	out, err := view.Output()
	if err != nil {
		return false, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	if strings.TrimSpace(string(out)) == base {
		return false, nil
	}
	edit := exec.CommandContext(ctx, "gh", "pr", "edit", prURL, "--base", base)
	edit.Env = gitexec.Environ()
	if out, err := edit.CombinedOutput(); err != nil {
		return false, fmt.Errorf("gh pr edit %s --base %s: %w: %s", prURL, base, err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// PRFooterMarker marks the Itervox footer in a pull request body (#81); a body
// that carries it is never edited again.
const PRFooterMarker = "<!-- itervox:shipped -->"

// PRFooterText is the footer EnsurePRFooter appends.
const PRFooterText = "Shipped with [Itervox](https://github.com/vnovick/itervox)"

// EnsurePRFooter appends the Itervox footer to the body of the pull request
// at prURL unless the body already carries PRFooterMarker or PRFooterText,
// and reports
// whether it edited the PR. The body is read and written with `gh pr view`
// and `gh pr edit --body-file -`, so arbitrary body text round-trips.
func EnsurePRFooter(ctx context.Context, prURL string) (bool, error) {
	if prURL == "" {
		return false, nil
	}
	view := exec.CommandContext(ctx, "gh", "pr", "view", prURL, "--json", "body", "--jq", ".body")
	view.Env = gitexec.Environ()
	out, err := view.Output()
	if err != nil {
		return false, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	body := strings.TrimRight(string(out), "\n")
	// The marker is the reliable signal; the visible text also counts, so a
	// body rewritten from a rendered view (HTML comments dropped) does not
	// get a second footer.
	if strings.Contains(body, PRFooterMarker) || strings.Contains(body, PRFooterText) {
		return false, nil
	}
	if body != "" {
		body += "\n\n"
	}
	body += "---\n" + PRFooterMarker + "\n" + PRFooterText + "\n"
	edit := exec.CommandContext(ctx, "gh", "pr", "edit", prURL, "--body-file", "-")
	edit.Env = gitexec.Environ()
	edit.Stdin = strings.NewReader(body)
	if out, err := edit.CombinedOutput(); err != nil {
		return false, fmt.Errorf("gh pr edit %s --body-file -: %w: %s", prURL, err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// PRChecks summarises the CI checks on a pull request (#80).
type PRChecks struct {
	Total, Passed, Pending, Failed int
}

// Green reports whether every check passed (skipped checks count as
// passed) and there is at least one.
func (c PRChecks) Green() bool { return c.Total > 0 && c.Pending == 0 && c.Failed == 0 }

// ReadPRChecks reads the checks on prURL with `gh pr checks --json`. gh
// exits non-zero while checks are pending or failing, so the JSON is parsed
// whenever there is any; an error means it could not be read at all (no
// checks reported, gh missing, not authenticated).
func ReadPRChecks(ctx context.Context, prURL string) (PRChecks, error) {
	var sum PRChecks
	cmd := exec.CommandContext(ctx, "gh", "pr", "checks", prURL, "--json", "name,bucket")
	cmd.Env = gitexec.Environ()
	out, err := cmd.Output()
	var rows []struct {
		Bucket string `json:"bucket"`
	}
	if jsonErr := json.Unmarshal(out, &rows); jsonErr != nil || len(rows) == 0 {
		if err == nil {
			err = errors.New("no checks reported")
		}
		return sum, fmt.Errorf("gh pr checks %s: %w", prURL, err)
	}
	for _, r := range rows {
		sum.Total++
		switch r.Bucket {
		case "pass", "skipping":
			sum.Passed++
		case "pending":
			sum.Pending++
		default: // fail, cancel
			sum.Failed++
		}
	}
	return sum, nil
}

// PushRef pushes rev (a commit or ref) from wsPath to refs/heads/<branch>
// on origin, never forced, with the daemon's credentials (gitexec's
// environment: the guardrail hooks and shims are not in it). The remote's
// output in an error is redacted.
func PushRef(ctx context.Context, wsPath, rev, branch string) error {
	if wsPath == "" || rev == "" || branch == "" {
		return errors.New("workspace: push needs a workspace, a revision and a branch")
	}
	if out, err := gitexec.Command(ctx, wsPath, "push", "origin", rev+":refs/heads/"+branch).CombinedOutput(); err != nil {
		return fmt.Errorf("git push origin %s: %w: %s", branch, err, logging.RedactString(strings.TrimSpace(string(out))))
	}
	return nil
}

// RemoteBranchSHA is the commit refs/heads/<branch> points at on origin, as
// the remote reports it now (git ls-remote), or "" when the branch is not
// there or the remote cannot be asked. A caller that must tell those two
// apart uses LookupRemoteBranch.
func RemoteBranchSHA(ctx context.Context, wsPath, branch string) string {
	sha, _ := LookupRemoteBranch(ctx, wsPath, branch)
	return sha
}

// LookupRemoteBranch is the commit refs/heads/<branch> points at on origin,
// as the remote reports it now (git ls-remote): "" with a nil error when
// the branch is not there, and an error (git's stderr, redacted) when the
// remote could not be asked, so its state is unknown.
func LookupRemoteBranch(ctx context.Context, wsPath, branch string) (string, error) {
	if wsPath == "" || branch == "" {
		return "", errors.New("workspace: ls-remote needs a workspace and a branch")
	}
	out, err := gitexec.Command(ctx, wsPath, "ls-remote", "origin", "refs/heads/"+branch).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
			return "", fmt.Errorf("git ls-remote origin %s: %w: %s", branch, err, logging.RedactString(strings.TrimSpace(string(ee.Stderr))))
		}
		return "", fmt.Errorf("git ls-remote origin %s: %w", branch, err)
	}
	sha, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	return strings.TrimSpace(sha), nil
}

// CreatePR opens a pull request from head to base with `gh pr create` in
// dir and returns its URL (the last https:// word gh prints). An empty base
// leaves the repository's default branch to gh.
func CreatePR(ctx context.Context, dir, head, base, title, body string) (string, error) {
	args := []string{"pr", "create", "--head", head}
	if base != "" {
		args = append(args, "--base", base)
	}
	args = append(args, "--title", title, "--body", body)
	// gh runs git itself in dir (git status included): in an agent's
	// worktree, with the repository named for it (gitexec.EnvironFor).
	env, err := gitexec.EnvironFor(dir)
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w", err)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w: %s", err, logging.RedactString(strings.TrimSpace(string(out))))
	}
	lines := strings.Fields(string(out))
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "https://") {
			return lines[i], nil
		}
	}
	return "", errors.New("gh pr create printed no PR URL")
}

// IssuePRBody is the body of a pull request Itervox opens for an issue: a
// line that links it to the issue (GitHub closes a `#N` issue on merge),
// the issue's URL when known, and openedBy.
func IssuePRBody(identifier, issueURL, trackerKind, openedBy string) string {
	var b strings.Builder
	if trackerKind == "github" && strings.HasPrefix(identifier, "#") {
		b.WriteString("Closes " + identifier + "\n\n")
	} else {
		b.WriteString("Resolves " + identifier + "\n\n")
	}
	if issueURL != "" {
		b.WriteString(issueURL + "\n\n")
	}
	b.WriteString(openedBy + "\n")
	return b.String()
}
