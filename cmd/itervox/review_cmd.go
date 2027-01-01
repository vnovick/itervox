package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/prwatch"
	"github.com/vnovick/itervox/internal/tracker"
)

// `itervox review --pr <n>`: the project's reviewers on one pull request,
// then a GitHub review with their verdict, and exit. For CI: the review
// GitHub Action runs it when someone with write access comments
// `/itervox review` on a pull request. It runs the daemon's own
// orchestrator like `itervox run`, but dispatches only the reviewer chain
// (agent.reviewer_profile / reviewer_profiles), in a detached worktree at
// the pull request's head commit, over an in-memory copy of the issue: it
// never runs an implementer, pushes, opens a pull request or writes to
// the tracker. The reviewers never see the GitHub token (it is taken out
// of the environment before any agent starts), and hooks do not run (they
// would run the pull request's code outside any sandbox). Its post is a
// COMMENT unless --request-changes lets a blocking verdict request
// changes; it never approves.

const reviewUsage = `Usage: itervox review --pr <number|url> [flags]

Run the project's reviewers on one pull request and post their verdict as
a GitHub review (for CI: the review Action runs it on a /itervox review
comment). No implementer, push, tracker write, server or dashboard.

Flags:
  --pr N|URL          the pull request (required)
  --repo OWNER/NAME   its repository (default: $GITHUB_REPOSITORY)
  --head-sha SHA      review this commit (default: the pull request's head);
                      it must already be in this checkout (the Action
                      fetches it)
  --issue ID          review against this issue's description instead of
                      the pull request's own (read only)
  --workflow PATH     path to WORKFLOW.md (default: WORKFLOW.md)
  --post              post the review on the pull request (default true;
                      --post=false only prints it)
  --request-changes   post a blocking verdict as "request changes" (default:
                      every verdict is a comment, which never gates a merge)
  --timeout DUR       cap the whole review (e.g. 20m)
  --json              print one JSON object instead of the Markdown summary
  --log-dir DIR       write redacted logs (itervox.log, issues/) here
  --verbose           DEBUG-level logs

The GitHub token comes from GH_TOKEN or GITHUB_TOKEN. Exit codes: 0
reviewed (or nothing to review), 2 failed, 4 budget exceeded, 5
configuration error or refused (a fork's pull request, or a checkout whose
git configuration holds credentials).`

// reviewOptions are the parsed flags of `itervox review`.
type reviewOptions struct {
	pr, repo, headSHA, issue string
	workflow, logDir         string
	post, requestChanges     bool
	asJSON, verbose          bool
	timeout                  time.Duration
}

// reviewDeps are the seams of `itervox review`; tests substitute a fake
// GitHub, a memory tracker and fake runners.
type reviewDeps struct {
	github  func(token string) *prwatch.Client
	tracker func(cfg *config.Config) (tracker.Tracker, error)
	runner  func(cfg *config.Config) agent.Runner
	// validateAgent checks the reviewer's CLI exists.
	validateAgent bool
}

func defaultReviewDeps() reviewDeps {
	return reviewDeps{
		github: func(token string) *prwatch.Client {
			c := &prwatch.Client{Token: func(string) string { return token }}
			if api := strings.TrimRight(os.Getenv("GITHUB_API_URL"), "/"); api != "" && api != "https://api.github.com" {
				c.BaseURL = func(string) string { return api } // GitHub Enterprise Server
			}
			return c
		},
		tracker: buildTracker,
		runner: func(*config.Config) agent.Runner {
			return commandResolverRunner{inner: agent.NewBackendMultiRunner()}
		},
		validateAgent: true,
	}
}

// newReviewDeps is replaced by tests.
var newReviewDeps = defaultReviewDeps

// reviewTokenKeys are the environment variables a GitHub token may be in;
// all are taken out of the environment before any agent starts.
var reviewTokenKeys = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

// runReviewCLI is `itervox review`: it exits with the review's exit code.
func runReviewCLI(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runReviewCommand(ctx, args, os.Stdout, os.Stderr)
	stop()
	fatalExit(code)
}

// runReviewCommand runs `itervox review` and returns its exit code.
func runReviewCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	for _, k := range secretEnvKeys {
		logging.RegisterSecret(os.Getenv(k))
	}
	token := reviewToken()
	defer unsetReviewTokens() // also on an early return: nothing after the review may inherit it
	opts, err := parseReviewFlags(args, stderr)
	if err != nil {
		return runExitConfig
	}
	logFile, restore, err := installRunLogging(runOptions{logDir: opts.logDir, verbose: opts.verbose}, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "itervox review: %v\n", err)
		return runExitConfig
	}
	defer restore()
	if logFile != nil {
		defer func() { _ = logFile.Close() }()
	}
	sum := executeReview(ctx, opts, newReviewDeps(), token)
	writeReviewOutput(sum, opts, stdout, stderr)
	return sum.ExitCode
}

// reviewToken reads the GitHub token and registers every token variable
// with log redaction. The variables stay set until the configuration is
// loaded (a tracker.api_key of $GITHUB_TOKEN resolves as written), then
// unsetReviewTokens removes them, before any reviewer starts.
func reviewToken() string {
	token := ""
	for _, k := range reviewTokenKeys {
		v := strings.TrimSpace(os.Getenv(k))
		logging.RegisterSecret(v)
		if token == "" {
			token = v
		}
	}
	return token
}

// unsetReviewTokens removes every GitHub token variable from the
// environment, so no reviewer (or anything it starts) inherits one: an
// agent's environment is the process's (gitexec.Environ) plus Itervox's
// own run variables, and no configuration value adds to it.
func unsetReviewTokens() {
	for _, k := range reviewTokenKeys {
		_ = os.Unsetenv(k)
	}
}

// parseReviewFlags parses and checks the flags; errors are printed with
// the usage.
func parseReviewFlags(args []string, stderr io.Writer) (reviewOptions, error) {
	opts := reviewOptions{post: true}
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.pr, "pr", "", "")
	fs.StringVar(&opts.repo, "repo", "", "")
	fs.StringVar(&opts.headSHA, "head-sha", "", "")
	fs.StringVar(&opts.issue, "issue", "", "")
	fs.StringVar(&opts.workflow, "workflow", "WORKFLOW.md", "")
	fs.StringVar(&opts.logDir, "log-dir", "", "")
	fs.BoolVar(&opts.post, "post", true, "")
	fs.BoolVar(&opts.requestChanges, "request-changes", false, "")
	fs.BoolVar(&opts.asJSON, "json", false, "")
	fs.BoolVar(&opts.verbose, "verbose", false, "")
	fs.DurationVar(&opts.timeout, "timeout", 0, "")
	fail := func(err error) (reviewOptions, error) {
		_, _ = fmt.Fprintf(stderr, "itervox review: %v\n\n%s\n", err, reviewUsage)
		return opts, err
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(stderr, reviewUsage)
		}
		return fail(err)
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	opts.pr, opts.repo = strings.TrimSpace(opts.pr), strings.TrimSpace(opts.repo)
	opts.headSHA, opts.issue = strings.TrimSpace(opts.headSHA), strings.TrimSpace(opts.issue)
	switch {
	case opts.pr == "":
		return fail(errors.New("--pr is required"))
	case opts.timeout < 0:
		return fail(errors.New("--timeout must not be negative"))
	case opts.headSHA != "" && !isFullSHA(opts.headSHA):
		return fail(errors.New("--head-sha must be a full commit SHA"))
	}
	return opts, nil
}

// isFullSHA reports whether s is a full hexadecimal commit SHA (SHA-1 or
// SHA-256).
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

// reviewSummary is what `itervox review` reports: the Markdown summary
// (and $GITHUB_STEP_SUMMARY), or this object with --json. Free text is
// redacted before it is printed.
type reviewSummary struct {
	PR       string `json:"pr"` // owner/name#number
	URL      string `json:"url,omitempty"`
	Title    string `json:"title,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	Base     string `json:"base,omitempty"`
	Status   string `json:"status"` // reviewed|nothing_to_do|refused|failed|budget_exceeded|config_error
	ExitCode int    `json:"exit_code"`
	Message  string `json:"message,omitempty"`
	// Verdict is the reviewers' combined verdict: "approve" or "block".
	Verdict   string        `json:"verdict,omitempty"`
	Reviewers []runReviewer `json:"reviewers,omitempty"`
	// Comments counts the reviewers' line comments; ReviewURL and
	// ReviewEvent are the posted review's (none with --post=false).
	Comments     int      `json:"comments"`
	ReviewURL    string   `json:"review_url,omitempty"`
	ReviewEvent  string   `json:"review_event,omitempty"`
	InputTokens  int      `json:"input_tokens"`
	OutputTokens int      `json:"output_tokens"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	DurationMs   int64    `json:"duration_ms"`
	Summary      string   `json:"summary,omitempty"`
}

// redacted is sum with every free text redacted.
func (sum reviewSummary) redacted() reviewSummary {
	r := logging.RedactString
	sum.Title, sum.Message = r(sum.Title), r(sum.Message)
	for i := range sum.Warnings {
		sum.Warnings[i] = r(sum.Warnings[i])
	}
	for i := range sum.Reviewers {
		for j := range sum.Reviewers[i].Reasons {
			sum.Reviewers[i].Reasons[j] = r(sum.Reviewers[i].Reasons[j])
		}
	}
	return sum
}

// reviewStatusLabels are the headline of each status.
var reviewStatusLabels = map[string]string{
	"reviewed":        "✅ Reviewed",
	"nothing_to_do":   "➖ Nothing to review",
	"refused":         "⛔ Refused",
	"failed":          "❌ Failed",
	"budget_exceeded": "💸 Budget exceeded",
	"config_error":    "⚙️ Configuration error",
}

// renderReviewMarkdown is the Markdown summary.
func renderReviewMarkdown(sum reviewSummary) string {
	var b strings.Builder
	pr := sum.PR
	if sum.URL != "" {
		pr = "[" + sum.PR + "](" + sum.URL + ")"
	}
	fmt.Fprintf(&b, "## itervox review: %s\n\n", pr)
	if sum.Title != "" {
		fmt.Fprintf(&b, "**%s**\n\n", strings.ReplaceAll(sum.Title, "\n", " "))
	}
	fmt.Fprintf(&b, "**%s** (exit %d)", reviewStatusLabels[sum.Status], sum.ExitCode)
	if sum.Message != "" {
		fmt.Fprintf(&b, " — %s", sum.Message)
	}
	b.WriteString("\n\n| | |\n|---|---|\n")
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "| %s | %s |\n", k, strings.ReplaceAll(v, "|", "\\|"))
		}
	}
	if sum.HeadSHA != "" {
		row("Commit", "`"+sum.HeadSHA+"`")
	}
	if sum.Base != "" {
		row("Base", "`"+sum.Base+"`")
	}
	row("Verdict", sum.Verdict)
	row("Review", sum.ReviewURL)
	row("Tokens", fmt.Sprintf("%d in / %d out", sum.InputTokens, sum.OutputTokens))
	if sum.CostUSD != nil {
		row("Cost", fmt.Sprintf("$%.4f", *sum.CostUSD))
	}
	row("Duration", (time.Duration(sum.DurationMs) * time.Millisecond).Round(time.Second).String())
	if len(sum.Reviewers) > 0 {
		b.WriteString("\n### Reviewer verdicts\n\n")
		for _, r := range sum.Reviewers {
			fmt.Fprintf(&b, "- **%s**: %s", r.Profile, r.Verdict)
			if len(r.Reasons) > 0 {
				fmt.Fprintf(&b, " — %s", strings.Join(r.Reasons, "; "))
			}
			b.WriteString("\n")
		}
	}
	if len(sum.Warnings) > 0 {
		b.WriteString("\n### Warnings\n\n")
		for _, w := range sum.Warnings {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	return b.String()
}

// writeReviewOutput prints the summary (Markdown, or JSON with --json)
// and appends the Markdown to $GITHUB_STEP_SUMMARY when it is set.
func writeReviewOutput(sum reviewSummary, opts reviewOptions, stdout, stderr io.Writer) {
	sum = sum.redacted()
	md := renderReviewMarkdown(sum)
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if err := appendStepSummary(path, md+"\n"); err != nil {
			_, _ = fmt.Fprintf(stderr, "itervox review: writing $GITHUB_STEP_SUMMARY: %v\n", err)
		}
	}
	if opts.asJSON {
		sum.Summary = md
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(sum)
		return
	}
	_, _ = fmt.Fprintln(stdout, md)
}
