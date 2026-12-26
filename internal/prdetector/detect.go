package prdetector

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
)

// ReviewComment is a single PR review comment.
type ReviewComment struct {
	Body   string
	Author string
}

// maxFullDiffLines is the maximum number of diff lines to include in the full
// diff section of the prompt. Larger diffs are omitted to keep the prompt within
// context-window limits.
const maxFullDiffLines = 150

// PRContext holds the context of an open pull request for prompt injection.
type PRContext struct {
	URL         string
	Branch      string
	Description string
	// Title is the PR title; with Branch and Description it decides whether
	// the PR is the issue's own (OwnedByIssue, #193).
	Title          string
	ReviewComments []ReviewComment
	DiffStat       string // always: git diff --stat <base>
	FullDiff       string // non-empty only if total diff < maxFullDiffLines lines
}

// detectDefaultBranch resolves the remote HEAD branch for wsPath using the
// local ref cache (no network call). Returns e.g. "origin/main". Returns ""
// when the ref cannot be resolved (e.g. origin/HEAD was never fetched).
func detectDefaultBranch(ctx context.Context, wsPath string) string {
	cmd := gitexec.Command(ctx, wsPath, "symbolic-ref", "refs/remotes/origin/HEAD")
	cmd.Env = append(cmd.Env, "LANG=C", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	// Output is "refs/remotes/origin/main\n"; strip prefix to get "origin/main".
	ref := strings.TrimSpace(string(out))
	ref = strings.TrimPrefix(ref, "refs/remotes/")
	return ref
}

var prURLRegex = regexp.MustCompile(`https://github\.com/[^/\s]+/[^/\s]+/pull/\d+\b`)

// ParsePRURLs returns all unique GitHub PR URLs found in text, in order of
// first appearance.
func ParsePRURLs(text string) []string {
	matches := prURLRegex.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			out = append(out, m)
		}
	}
	return out
}

// prNumberInURL reads the number off a GitHub pull or GitLab merge request
// URL.
var prNumberInURL = regexp.MustCompile(`/(?:pull|pulls|merge_requests)/(\d+)(?:[/?#]|$)`)

// PRNumber is the PR number in a PR URL; 0 when there is none. Shared by
// Repo Analysis hotspots (#201) and reverted-PR lessons (#217).
func PRNumber(url string) int {
	m := prNumberInURL.FindStringSubmatch(url)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// prViewJSON is the JSON shape returned by `gh pr view --json state,headRefName,body,isDraft,title`.
// Note: `gh pr view --json state` returns "OPEN" for both open and draft PRs;
// draft status is exposed as a separate isDraft boolean field.
type prViewJSON struct {
	State string `json:"state"`
	// IsCrossRepository: the head is in a fork (#398: never the issue's).
	IsCrossRepository bool   `json:"isCrossRepository"`
	HeadRefName       string `json:"headRefName"`
	Body              string `json:"body"`
	IsDraft           bool   `json:"isDraft"`
	Title             string `json:"title"`
}

// CheckPR calls `gh pr view <url> --json state,headRefName,body,isDraft,title`.
// Returns nil, nil if the PR is merged, closed, or gh fails for any reason.
// Returns a PRContext with URL, Branch, and Description set if the PR is OPEN
// (including draft PRs, which also report state "OPEN" with isDraft=true).
func CheckPR(ctx context.Context, url string) (*PRContext, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", url,
		"--json", "state,headRefName,body,isDraft,title,isCrossRepository")
	out, err := cmd.Output()
	if err != nil {
		return nil, nil //nolint:nilerr // gh failure is non-fatal — fall through to normal flow
	}
	var v prViewJSON
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, nil //nolint:nilerr
	}
	if v.State != "OPEN" {
		return nil, nil
	}
	if v.IsCrossRepository {
		// A fork's head is never the issue's working branch (#398).
		return nil, nil
	}
	return &PRContext{
		URL:         url,
		Branch:      v.HeadRefName,
		Description: v.Body,
		Title:       v.Title,
	}, nil
}

// prReviewsJSON is the shape of one entry from `gh pr view --json reviews`.
type prReviewsJSON struct {
	Reviews []struct {
		Body   string `json:"body"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		State string `json:"state"`
	} `json:"reviews"`
}

// FetchPRContext enriches a PRContext (already confirmed OPEN) with review
// comments and a diff. Failures are non-fatal — the PRContext is returned
// partially filled if gh or git commands fail.
//
// baseBranch is the remote branch used as the diff base (e.g. "origin/main").
// When empty, FetchPRContext auto-detects via `git symbolic-ref
// refs/remotes/origin/HEAD`, falling back to "origin/main" if detection fails.
//
// Note: `--json reviews` returns only formal review-level comments (submitted
// via "Submit review"). Inline thread comments (line-level comments) and
// general PR comments (issue-level comments) are NOT included. Callers should
// therefore expect ReviewComments to be empty unless a reviewer explicitly
// submitted a formal review with a non-empty top-level body.
func FetchPRContext(ctx context.Context, pr *PRContext, wsPath, baseBranch string) {
	// Fetch review comments.
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", pr.URL,
		"--json", "reviews")
	if out, err := cmd.Output(); err == nil {
		var v prReviewsJSON
		if err := json.Unmarshal(out, &v); err != nil {
			slog.Debug("prdetector: failed to parse gh pr view reviews JSON", "url", pr.URL, "error", err)
		} else {
			for _, r := range v.Reviews {
				if strings.TrimSpace(r.Body) == "" {
					continue
				}
				pr.ReviewComments = append(pr.ReviewComments, ReviewComment{
					Body:   r.Body,
					Author: r.Author.Login,
				})
			}
		}
	}

	// Fetch diff stat (always).
	if wsPath != "" {
		base := baseBranch
		if base == "" {
			base = detectDefaultBranch(ctx, wsPath)
		}
		if base == "" {
			base = "origin/main"
		}

		statCmd := gitexec.Command(ctx, wsPath, "diff", "--stat", base)
		if out, err := statCmd.Output(); err == nil {
			pr.DiffStat = strings.TrimSpace(string(out))
		}

		// Fetch full diff only if small.
		diffCmd := gitexec.Command(ctx, wsPath, "diff", base)
		if out, err := diffCmd.Output(); err == nil {
			lines := strings.Count(string(out), "\n")
			if lines <= maxFullDiffLines {
				pr.FullDiff = strings.TrimSpace(string(out))
			}
		}
	}
}

// prEntry tracks a PR URL and its last-seen position in the scan order.
// Package-level so sortEntriesByPos can reference it by name.
type prEntry struct {
	url string
	pos int
}

// collectPRURLs extracts all PR URLs from an issue's description and comments.
// Returns unique URLs in "most-recently-sourced" order: URLs from later comments
// appear later in the slice. If a URL appears in multiple places, the latest
// occurrence wins (last-write-wins dedup, not first-occurrence dedup).
func collectPRURLs(issue domain.Issue) []string {
	seen := make(map[string]*prEntry)
	pos := 0

	record := func(urls []string) {
		for _, u := range urls {
			if e, ok := seen[u]; ok {
				e.pos = pos // update to latest position
			} else {
				seen[u] = &prEntry{url: u, pos: pos}
			}
			pos++
		}
	}

	if issue.Description != nil {
		record(ParsePRURLs(*issue.Description))
	}
	// Sort comments oldest-to-newest so later comments overwrite earlier ones.
	comments := make([]domain.Comment, len(issue.Comments))
	copy(comments, issue.Comments)
	sortCommentsByTime(comments)
	for _, c := range comments {
		record(ParsePRURLs(c.Body))
	}

	// Build output sorted by last-seen pos ascending (oldest-to-newest source).
	entries := make([]*prEntry, 0, len(seen))
	for _, e := range seen {
		entries = append(entries, e)
	}
	sortEntriesByPos(entries)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.url
	}
	return out
}

func sortCommentsByTime(comments []domain.Comment) {
	slices.SortStableFunc(comments, func(a, b domain.Comment) int {
		if a.CreatedAt == nil && b.CreatedAt == nil {
			return 0
		}
		if a.CreatedAt == nil {
			return 1 // nil sorts last
		}
		if b.CreatedAt == nil {
			return -1
		}
		return a.CreatedAt.Compare(*b.CreatedAt)
	})
}

func sortEntriesByPos(entries []*prEntry) {
	slices.SortStableFunc(entries, func(a, b *prEntry) int {
		return cmp.Compare(a.pos, b.pos)
	})
}

// RepoFromRemote is the lower-cased "owner/repo" of a git remote on
// github.com, "" for any other host or a remote that does not name exactly
// an owner and a repository. It reads URL forms (https, ssh, git; with
// userinfo and a port) and the SCP form (user@host:owner/repo), ignoring
// host case, a trailing slash and a .git suffix.
func RepoFromRemote(remote string) string {
	remote = strings.TrimSpace(remote)
	var host, path string
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
			return ""
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return ""
		}
		host, path = u.Hostname(), u.Path
	} else {
		m := scpRemote.FindStringSubmatch(remote)
		if m == nil {
			return ""
		}
		host, path = m[1], m[2]
	}
	if !strings.EqualFold(host, "github.com") {
		return ""
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || strings.Contains(repo, "/") || !repoPart.MatchString(owner) || !repoPart.MatchString(repo) ||
		strings.Trim(owner, ".") == "" || strings.Trim(repo, ".") == "" {
		return ""
	}
	return strings.ToLower(owner + "/" + repo)
}

// scpRemote is git's SCP-like remote: [user@]host:path (no "//").
var scpRemote = regexp.MustCompile(`^(?:[^@/:\s]+@)?([^@/:\s]+):([^\s]+)$`)

// repoPart is one segment of a GitHub owner/repo name.
var repoPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// RepoOfPRURL is the lower-cased "owner/repo" of a GitHub pull request
// URL, "" when url is not one.
func RepoOfPRURL(url string) string {
	rest, ok := strings.CutPrefix(url, "https://github.com/")
	if !ok {
		return ""
	}
	owner, rest, _ := strings.Cut(rest, "/")
	repo, rest, _ := strings.Cut(rest, "/")
	if owner == "" || repo == "" || !strings.HasPrefix(rest, "pull/") {
		return ""
	}
	return strings.ToLower(owner + "/" + repo)
}

// DetectInRepo looks for an open PR that belongs to the issue.
// It parses PR URLs from the issue description and all comments, then checks
// each URL (most-recently-sourced first) with CheckPR.
// Returns the first open/draft PRContext the issue owns (OwnedByIssue), or
// nil, nil if none.
//
// #193: an open PR is no longer enough. A URL in an issue's thread may name
// another issue's PR (a related PR, a blocker's PR, or the "Pull request
// created" comment an older worker posted when `gh pr view` resolved a
// stacked worktree's upstream to the blocker's PR); reusing that PR's branch
// made unrelated issues try to check out a branch already held by its owner's
// worktree, and run on it. Only a PR whose branch, title or body names the
// issue is continued.
//
// FetchPRContext is NOT called here — the caller is responsible for enriching
// the PRContext with diffs after setting up the workspace.
//
// skip, when given, passes over every open pull request whose head branch
// it reports, as if it were not linked: a stack split's lower pull request
// (guardrails.lanes.split) names the issue too, yet is never the branch the
// issue's next run continues.
//
// repo ("owner/repo", any case) limits it to that repository's pull
// requests: a link to another repository's pull request in the issue's
// thread is passed over before gh is asked (#398: it is never recorded as
// the issue's managed pull request). An unknown repo ("") fails closed: no
// link is followed and nil is returned. A fork's head is never returned
// (CheckPR).
func DetectInRepo(ctx context.Context, issue domain.Issue, repo string, skip ...func(branch string) bool) (*PRContext, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" {
		slog.Info("prdetector: the project's repository is unknown; not following pull request links in the issue",
			"issue_identifier", issue.Identifier)
		return nil, nil
	}
	skipped := func(branch string) bool {
		for _, fn := range skip {
			if fn != nil && fn(branch) {
				return true
			}
		}
		return false
	}
	urls := collectPRURLs(issue)
	// Iterate in reverse so the most-recently-sourced URL is checked first.
	for i := len(urls) - 1; i >= 0; i-- {
		if RepoOfPRURL(urls[i]) != repo {
			slog.Info("prdetector: passing over a pull request of another repository",
				"issue_identifier", issue.Identifier, "pr_url", urls[i])
			continue
		}
		pr, err := CheckPR(ctx, urls[i])
		if err != nil {
			slog.Debug("prdetector: CheckPR error (best-effort)", "url", urls[i], "error", err)
			return nil, nil //nolint:nilerr // best-effort
		}
		if pr == nil {
			continue
		}
		if skipped(pr.Branch) {
			slog.Info("prdetector: passing over a pull request that is not the issue's working branch",
				"issue_identifier", issue.Identifier, "pr_url", pr.URL, "pr_branch", pr.Branch)
			continue
		}
		if !OwnedByIssue(pr, issue) {
			slog.Info("prdetector: open PR linked from the issue is not the issue's own; ignoring it",
				"issue_identifier", issue.Identifier, "pr_url", pr.URL, "pr_branch", pr.Branch)
			continue
		}
		return pr, nil
	}
	return nil, nil
}

// OwnedByIssue reports whether pr is clearly the issue's own pull request
// (#193), by any one of:
//   - its head branch is the issue's branch: the tracker's branch name, or
//     itervox/<identifier slug> (workspace.ResolveWorktreeBranch);
//   - its head branch names the identifier as a whole token
//     ("vlad/eng-12-fix" for ENG-12, never "eng-123"); identifiers without a
//     letter (GitHub "#12") are too ambiguous inside a branch name and need
//     one of the other signals;
//   - its title or body names the identifier on word boundaries
//     ("Fixes ENG-12", "Closes #12", never "ENG-123" or "#123");
//   - its body links the tracker issue's URL.
func OwnedByIssue(pr *PRContext, issue domain.Issue) bool {
	if pr == nil || strings.TrimSpace(issue.Identifier) == "" {
		return false
	}
	slug := slugify(issue.Identifier)
	if pr.Branch != "" {
		if issue.BranchName != nil && !isDefaultBranchName(*issue.BranchName) && pr.Branch == *issue.BranchName {
			return true
		}
		if slug != "" && pr.Branch == "itervox/"+slug {
			return true
		}
		if strings.IndexFunc(slug, unicode.IsLetter) >= 0 && tokenMatch(strings.ToLower(pr.Branch), slug, true) {
			return true
		}
	}
	if mentionsIdentifier(pr.Title, issue.Identifier) || mentionsIdentifier(pr.Description, issue.Identifier) {
		return true
	}
	if issue.URL != nil && *issue.URL != "" && strings.Contains(pr.Description, *issue.URL) {
		return true
	}
	return false
}

// mentionsIdentifier reports whether text names identifier on word
// boundaries, ignoring case. An identifier that starts with a non-alphanumeric
// character ("#12") has its own left boundary.
func mentionsIdentifier(text, identifier string) bool {
	if text == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(identifier)
	return tokenMatch(strings.ToLower(text), strings.ToLower(identifier), isAlnum(first))
}

// tokenMatch reports whether needle occurs in haystack with no letter or
// digit right after it and, when leftBoundary is set, none right before it.
func tokenMatch(haystack, needle string, leftBoundary bool) bool {
	if needle == "" {
		return false
	}
	for start := 0; ; {
		i := strings.Index(haystack[start:], needle)
		if i < 0 {
			return false
		}
		i += start
		end := i + len(needle)
		before, _ := utf8.DecodeLastRuneInString(haystack[:i])
		after, _ := utf8.DecodeRuneInString(haystack[end:])
		if (!leftBoundary || i == 0 || !isAlnum(before)) && (end == len(haystack) || !isAlnum(after)) {
			return true
		}
		start = i + 1
	}
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// slugify mirrors workspace.SlugifyIdentifier ("ENG-12" → "eng-12",
// "#12" → "12"); prdetector sits below workspace in the package order.
func slugify(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if isAlnum(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	return out
}

// isDefaultBranchName mirrors workspace.IsDefaultBranch: these names never
// identify an issue's own branch.
func isDefaultBranchName(b string) bool {
	switch b {
	case "", "main", "master", "develop", "HEAD":
		return true
	}
	return false
}

// FormatPRContext renders a PRContext as a plain-text block suitable for
// appending to the agent prompt. Returns "" if pr is nil.
func FormatPRContext(pr *PRContext) string {
	if pr == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Open PR Context\n")
	b.WriteString("PR: ")
	b.WriteString(pr.URL)
	b.WriteString(" | Branch: ")
	b.WriteString(pr.Branch)
	b.WriteString("\n")
	if pr.Description != "" {
		b.WriteString("\n### PR Description\n")
		b.WriteString(pr.Description)
		b.WriteString("\n")
	}
	if len(pr.ReviewComments) > 0 {
		b.WriteString("\n### Review Comments\n")
		for _, rc := range pr.ReviewComments {
			b.WriteString("- ")
			b.WriteString(rc.Author)
			b.WriteString(": ")
			b.WriteString(rc.Body)
			b.WriteString("\n")
		}
	}
	if pr.DiffStat != "" {
		b.WriteString("\n### Changes\n```\n")
		b.WriteString(pr.DiffStat)
		b.WriteString("\n```\n")
	}
	if pr.FullDiff != "" {
		b.WriteString("\n### Diff\n```diff\n")
		b.WriteString(pr.FullDiff)
		b.WriteString("\n```\n")
	}
	return b.String()
}
