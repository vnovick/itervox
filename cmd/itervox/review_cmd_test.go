package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/prwatch"
	"github.com/vnovick/itervox/internal/tracker"
)

// `itervox review` tests: the real orchestrator over a memory copy of the
// pull request, a scripted reviewer, a local git repository holding the
// pull request's head commit, and a fake GitHub. No agent CLI runs and
// nothing reaches GitHub.

const reviewTestToken = "ghs_" + "R3v1ewT0kenR3v1ewT0kenR3v1ew12"

// reviewerProfileYAML is a reviewer profile for the rig's WORKFLOW.md.
const reviewerProfileYAML = `  reviewer_profile: reviewer
  profiles:
    reviewer:
      command: fake-reviewer
      soul_file: .itervox/agents/reviewer/SOUL.md
      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md
`

// reviewHooksYAML are hooks that would mark the worktree if they ran.
const reviewHooksYAML = `hooks:
  after_create: "touch hook-after-create"
  before_run: "touch hook-before-run"
`

// fakeReviewGitHub answers a pull request read and review posts.
type fakeReviewGitHub struct {
	mu      sync.Mutex
	pr      map[string]any
	reviews []map[string]any
	auth    []string
	// refuseComments and refuseRequestChanges answer 422 to a review with
	// line comments, and to a "request changes".
	refuseComments, refuseRequestChanges bool
	srv                                  *httptest.Server
}

func newFakeReviewGitHub(t *testing.T, pr map[string]any) *fakeReviewGitHub {
	f := &fakeReviewGitHub{pr: pr}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = append(f.auth, req.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/repos/acme/widgets/pulls/7":
			_ = json.NewEncoder(w).Encode(f.pr)
		case req.Method == http.MethodPost && req.URL.Path == "/repos/acme/widgets/pulls/7/reviews":
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			comments, _ := body["comments"].([]any)
			if (f.refuseComments && len(comments) > 0) || (f.refuseRequestChanges && body["event"] == "REQUEST_CHANGES") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Unprocessable Entity"}`))
				return
			}
			f.reviews = append(f.reviews, body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1,"html_url":"https://github.com/acme/widgets/pull/7#pullrequestreview-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeReviewGitHub) posted() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.reviews...)
}

// reviewTurnSeen is what the rig's reviewer saw during its turn.
type reviewTurnSeen struct {
	profile, ws, head, prompt string
	tokenVisible              bool
	hooksRan                  bool
	leftover                  bool // an earlier reviewer's verdict was in the worktree
}

// reviewRig is the run rig plus a pull request branch, a fake GitHub and
// a scripted reviewer writing verdict.
type reviewRig struct {
	*runRig
	head    string
	gh      *fakeReviewGitHub
	verdict string // the reviewer's verdict.json ("" writes none)
	second  string // the chain's second reviewer's (reviewerChainYAML)
	// validate turns on the reviewer CLI check (validateReviewerCLIs).
	validate bool

	mu          sync.Mutex
	seen        []reviewTurnSeen
	implementer int
}

func newReviewRig(t *testing.T, agentExtra string) *reviewRig {
	t.Helper()
	rr := &reviewRig{verdict: `{"verdict":"approve","reasons":["tests cover it"]}`}
	rr.runRig = newRunRig(t, agentExtra, reviewHooksYAML, func(rt runTurn) (agent.TurnResult, error) {
		if !strings.Contains(rt.command, "fake-reviewer") {
			rr.mu.Lock()
			rr.implementer++
			rr.mu.Unlock()
			return agent.TurnResult{}, nil
		}
		profile := "reviewer"
		if strings.Contains(rt.command, "fake-reviewer-second") {
			profile = "second"
		}
		head, _ := gitexec.Command(context.Background(), rt.ws, "rev-parse", "HEAD").Output()
		_, afterCreate := os.Stat(filepath.Join(rt.ws, "hook-after-create"))
		_, beforeRun := os.Stat(filepath.Join(rt.ws, "hook-before-run"))
		_, leftover := os.Stat(filepath.Join(rt.ws, filepath.FromSlash(orchestrator.ReviewRelDir("PR-7", "reviewer")), orchestrator.ReviewVerdictFileName))
		rr.mu.Lock()
		rr.seen = append(rr.seen, reviewTurnSeen{profile: profile, ws: rt.ws, head: strings.TrimSpace(string(head)), prompt: rt.prompt,
			tokenVisible: os.Getenv("GH_TOKEN") != "" || os.Getenv("GITHUB_TOKEN") != "",
			hooksRan:     afterCreate == nil || beforeRun == nil, leftover: leftover == nil})
		verdict := rr.verdict
		if profile == "second" {
			verdict = rr.second
		}
		rr.mu.Unlock()
		if verdict != "" {
			dir := filepath.Join(rt.ws, filepath.FromSlash(orchestrator.ReviewRelDir("PR-7", profile)))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return agent.TurnResult{}, err
			}
			if err := os.WriteFile(filepath.Join(dir, orchestrator.ReviewVerdictFileName), []byte(verdict), 0o644); err != nil {
				return agent.TurnResult{}, err
			}
		}
		return agent.TurnResult{InputTokens: 10, OutputTokens: 5, ResultText: "Reviewed.", AllTextBlocks: []string{"Reviewed."}}, nil
	})
	// The pull request: one commit on a feature branch, in the checkout.
	rigGit(t, rr.repo, "checkout", "--quiet", "-b", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(rr.repo, "README.md"), []byte("# widgets\n\nNow with a feature.\n"), 0o644))
	rigGit(t, rr.repo, "commit", "--quiet", "-am", "Add the feature")
	rr.head = rigGit(t, rr.repo, "rev-parse", "HEAD")
	rigGit(t, rr.repo, "checkout", "--quiet", "main")
	rr.gh = newFakeReviewGitHub(t, map[string]any{
		"state": "open", "number": 7, "title": "Add the feature", "body": "Adds the feature.",
		"html_url": "https://github.com/acme/widgets/pull/7",
		"head":     map[string]any{"sha": rr.head, "ref": "feature", "repo": map[string]any{"full_name": "acme/widgets"}},
		"base":     map[string]any{"sha": "base", "ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}},
	})
	t.Setenv("GH_TOKEN", reviewTestToken)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_REPOSITORY", "acme/widgets")
	prevStart := reviewStartWait
	reviewStartWait = 2 * time.Second
	prev := newReviewDeps
	newReviewDeps = func() reviewDeps {
		return reviewDeps{
			github: func(token string) *prwatch.Client {
				return &prwatch.Client{HTTP: rr.gh.srv.Client(), Token: func(string) string { return token },
					BaseURL: func(string) string { return rr.gh.srv.URL }}
			},
			tracker:       func(*config.Config) (tracker.Tracker, error) { return rr.mt, nil },
			runner:        func(*config.Config) agent.Runner { return rr.runner },
			validateAgent: rr.validate,
		}
	}
	t.Cleanup(func() { newReviewDeps, reviewStartWait = prev, prevStart })
	return rr
}

func (r *reviewRig) review(args ...string) (int, string, string) {
	r.t.Helper()
	var out, errOut bytes.Buffer
	code := runReviewCommand(context.Background(), append([]string{"--workflow", filepath.Join(r.repo, "WORKFLOW.md")}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *reviewRig) turns() []reviewTurnSeen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]reviewTurnSeen(nil), r.seen...)
}

// TestReviewPostsTheReviewersVerdictOnThePullRequest: the reviewer runs
// alone (no implementer) in a fresh worktree at the pull request's head,
// without the GitHub token and without hooks; its verdict is posted as one
// COMMENT review on that commit, with its line comments on their lines;
// the checkout's own branch and the tracker are left alone.
func TestReviewPostsTheReviewersVerdictOnThePullRequest(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	r.verdict = `{"verdict":"approve","reasons":["tests cover it"],"comments":[{"path":"README.md","line":3,"body":"Say what it does.","priority":"P2"}]}`

	code, out, errOut := r.review("--pr", "7", "--json")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	var got reviewSummary
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "reviewed", got.Status)
	assert.Equal(t, "acme/widgets#7", got.PR)
	assert.Equal(t, orchestrator.ReviewVerdictApprove, got.Verdict)
	assert.Equal(t, r.head, got.HeadSHA)
	assert.Equal(t, "https://github.com/acme/widgets/pull/7#pullrequestreview-1", got.ReviewURL)
	assert.Equal(t, prwatch.ReviewComment, got.ReviewEvent)
	assert.Equal(t, 1, got.Comments)

	posted := r.gh.posted()
	require.Len(t, posted, 1)
	assert.Equal(t, r.head, posted[0]["commit_id"])
	assert.Equal(t, "COMMENT", posted[0]["event"])
	body, _ := posted[0]["body"].(string)
	for _, want := range []string{"### Itervox review: passed", "**reviewer**: approve — tests cover it", reviewMarker, tracker.ManagedCommentMarker} {
		assert.Contains(t, body, want)
	}
	assert.Equal(t, []any{map[string]any{"path": "README.md", "line": float64(3), "side": "RIGHT", "body": "**P2** Say what it does."}}, posted[0]["comments"])
	assert.Contains(t, r.gh.auth[0], reviewTestToken, "the token reaches GitHub")

	turns := r.turns()
	require.Len(t, turns, 1, "one reviewer turn")
	assert.Zero(t, r.implementer, "no implementer runs")
	assert.Equal(t, r.head, turns[0].head, "the reviewer reads the pull request's head")
	assert.Contains(t, turns[0].ws, filepath.Join(".itervox", "run", "worktrees", "review-"))
	assert.False(t, turns[0].tokenVisible, "the reviewer never sees the GitHub token")
	assert.False(t, turns[0].hooksRan, "hooks would run the pull request's code outside a sandbox")
	assert.Contains(t, turns[0].prompt, "Add the feature")
	assert.Equal(t, "main", rigGit(t, r.repo, "rev-parse", "--abbrev-ref", "HEAD"), "the checkout's own branch is left alone")
	assert.Equal(t, "Todo", r.issue().State, "the tracker is not touched")
	assert.Empty(t, r.issue().Comments)
}

// reviewerChainYAML is a chain of two reviewers under the default
// quorum (any block blocks).
const reviewerChainYAML = `  reviewer_profiles: [reviewer, second]
  profiles:
    reviewer:
      command: fake-reviewer
      soul_file: .itervox/agents/reviewer/SOUL.md
      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md
    second:
      command: fake-reviewer-second
      soul_file: .itervox/agents/reviewer/SOUL.md
      instructions_file: .itervox/agents/reviewer/INSTRUCTIONS.md
`

// TestReviewRunsTheWholeReviewerChain: with agent.reviewer_profiles every
// reviewer runs in turn, each in a fresh worktree at the head (the first
// one's files never reach the second), the review waits for the quorum,
// and the one posted review carries every reviewer's verdict.
func TestReviewRunsTheWholeReviewerChain(t *testing.T) {
	r := newReviewRig(t, reviewerChainYAML)
	r.verdict = `{"verdict":"approve","reasons":["reads well"]}`
	r.second = `{"verdict":"block","reasons":["no test for the new path"]}`

	code, out, errOut := r.review("--pr", "7", "--json")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	var got reviewSummary
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, orchestrator.ReviewVerdictBlock, got.Verdict, "any block blocks")
	require.Len(t, got.Reviewers, 2)

	turns := r.turns()
	require.Len(t, turns, 2, "both reviewers ran")
	assert.Equal(t, []string{"reviewer", "second"}, []string{turns[0].profile, turns[1].profile})
	assert.Equal(t, r.head, turns[1].head)
	assert.False(t, turns[1].leftover, "the second reviewer starts from a fresh worktree")

	posted := r.gh.posted()
	require.Len(t, posted, 1, "one review for the whole chain")
	body, _ := posted[0]["body"].(string)
	assert.Contains(t, body, "### Itervox review: changes requested")
	assert.Contains(t, body, "**reviewer**: approve — reads well")
	assert.Contains(t, body, "**second**: block — no test for the new path")
}

// TestReviewPinsTheFetchedHead: --head-sha (the commit the Action
// fetched) is what the reviewers read and what the review is posted on,
// even after the pull request moved on, and the summary says it moved; a
// short SHA is refused.
func TestReviewPinsTheFetchedHead(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	rigGit(t, r.repo, "checkout", "--quiet", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(r.repo, "README.md"), []byte("# widgets\n\nNow with a feature, twice.\n"), 0o644))
	rigGit(t, r.repo, "commit", "--quiet", "-am", "Push more")
	newer := rigGit(t, r.repo, "rev-parse", "HEAD")
	rigGit(t, r.repo, "checkout", "--quiet", "main")
	r.gh.pr["head"] = map[string]any{"sha": newer, "ref": "feature", "repo": map[string]any{"full_name": "acme/widgets"}}

	code, out, errOut := r.review("--pr", "7", "--head-sha", r.head, "--json")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	var got reviewSummary
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, r.head, got.HeadSHA)
	require.Len(t, got.Warnings, 1)
	assert.Contains(t, got.Warnings[0], "moved to "+newer)
	turns := r.turns()
	require.Len(t, turns, 1)
	assert.Equal(t, r.head, turns[0].head, "the reviewer reads the fetched commit, not the newer head")
	require.Len(t, r.gh.posted(), 1)
	assert.Equal(t, r.head, r.gh.posted()[0]["commit_id"])

	code, _, errOut = r.review("--pr", "7", "--head-sha", r.head[:12])
	assert.Equal(t, runExitConfig, code)
	assert.Contains(t, errOut, "--head-sha")
}

// TestReviewHeadlineFollowsTheQuorum: the review says what the quorum
// decided, not what the strictest reviewer said: under majority one block
// of two passes, and --request-changes then posts a comment.
func TestReviewHeadlineFollowsTheQuorum(t *testing.T) {
	r := newReviewRig(t, reviewerChainYAML+"  review_quorum: majority\n")
	r.verdict = `{"verdict":"approve","reasons":["reads well"]}`
	r.second = `{"verdict":"block","reasons":["no test for the new path"]}`

	code, out, errOut := r.review("--pr", "7", "--request-changes", "--json")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	var got reviewSummary
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, orchestrator.ReviewVerdictApprove, got.Verdict)
	posted := r.gh.posted()
	require.Len(t, posted, 1)
	assert.Equal(t, "COMMENT", posted[0]["event"], "a passed quorum never requests changes")
	body, _ := posted[0]["body"].(string)
	assert.Contains(t, body, "### Itervox review: passed")
	assert.Contains(t, body, "Quorum `majority`: 1 approve, 1 block.")
	assert.Contains(t, body, "**second**: block — no test for the new path")
}

// TestReviewIssueIsHeldInTheCompletionState: the issue the reviewers
// read, the pull request or a linked issue that is active in the tracker,
// is held in the state it is given (the completion state), from which
// nothing dispatches an implementer, and never carries the tracker
// issue's branch (the worktree is the pull request's head).
func TestReviewIssueIsHeldInTheCompletionState(t *testing.T) {
	branch := "eng-1-work"
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "1", Identifier: "ENG-1", Title: "Add the feature", State: "Todo", BranchName: &branch}},
		[]string{"Todo"}, []string{"Done"})
	s := &reviewSession{
		ref:  prwatch.PRRef{Owner: "acme", Repo: "widgets", Number: 7},
		pr:   prwatch.PullRequest{Title: "Add the feature", Body: "Adds it.", HTMLURL: "https://github.com/acme/widgets/pull/7"},
		deps: reviewDeps{tracker: func(*config.Config) (tracker.Tracker, error) { return mt, nil }},
	}
	got, err := s.reviewIssue(context.Background(), "In Review")
	require.NoError(t, err)
	assert.Equal(t, "pr-7", got.ID)
	assert.Equal(t, "PR-7", got.Identifier)
	assert.Equal(t, "In Review", got.State)
	assert.Equal(t, "Add the feature", got.Title)
	require.NotNil(t, got.Description)
	assert.Equal(t, "Adds it.", *got.Description)

	s.opts.issue = "ENG-1"
	got, err = s.reviewIssue(context.Background(), "In Review")
	require.NoError(t, err)
	assert.Equal(t, "ENG-1", got.Identifier)
	assert.Equal(t, "In Review", got.State, "an active issue would start an implementer")
	assert.Nil(t, got.BranchName)
}

// TestReviewDiffIsAgainstThePullRequestsBase: the reviewer's diff is the
// pull request's own change, against origin/<its base>, not against main:
// a commit that is on the base branch but not on main is not in it.
func TestReviewDiffIsAgainstThePullRequestsBase(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	rigGit(t, r.repo, "checkout", "--quiet", "-b", "release", "main")
	require.NoError(t, os.WriteFile(filepath.Join(r.repo, "RELEASE_NOTES.md"), []byte("release only\n"), 0o644))
	rigGit(t, r.repo, "add", "RELEASE_NOTES.md")
	rigGit(t, r.repo, "commit", "--quiet", "-m", "Release notes")
	rigGit(t, r.repo, "push", "--quiet", "origin", "release")
	rigGit(t, r.repo, "checkout", "--quiet", "-b", "hotfix")
	require.NoError(t, os.WriteFile(filepath.Join(r.repo, "HOTFIX.md"), []byte("the hotfix line\n"), 0o644))
	rigGit(t, r.repo, "add", "HOTFIX.md")
	rigGit(t, r.repo, "commit", "--quiet", "-m", "Hotfix")
	head := rigGit(t, r.repo, "rev-parse", "HEAD")
	rigGit(t, r.repo, "checkout", "--quiet", "main")
	r.gh.pr["head"] = map[string]any{"sha": head, "ref": "hotfix", "repo": map[string]any{"full_name": "acme/widgets"}}
	r.gh.pr["base"] = map[string]any{"sha": "base", "ref": "release", "repo": map[string]any{"full_name": "acme/widgets"}}

	code, out, errOut := r.review("--pr", "7")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	turns := r.turns()
	require.Len(t, turns, 1)
	assert.Contains(t, turns[0].prompt, "the hotfix line", "the pull request's change is in the reviewer's diff")
	assert.NotContains(t, turns[0].prompt, "RELEASE_NOTES.md", "the base branch's own commits are not")
	assert.Contains(t, r.gh.posted()[0]["body"], "against `release`")
}

// TestReviewValidatesTheReviewersCLIs: a review checks the CLI of each
// reviewer in the chain, not the implementer's agent.command, and a
// missing one is a configuration error naming the reviewer.
func TestReviewValidatesTheReviewersCLIs(t *testing.T) {
	var checked []string
	prev := validateExtraBackendCLI
	validateExtraBackendCLI = func(backend, command string) error {
		checked = append(checked, backend+" "+command)
		if command == "missing-cli" {
			return errors.New("not found")
		}
		return nil
	}
	t.Cleanup(func() { validateExtraBackendCLI = prev })
	cfg := &config.Config{Agent: config.AgentConfig{
		Command: "not-installed-claude", Backend: config.BackendOMP, ReviewerProfile: "a", ReviewerProfiles: []string{"a", "b", "c"},
		Profiles: map[string]config.AgentProfile{
			"a": {Command: "opencode-wrapper", Backend: config.BackendOpenCode},
			"b": {Command: "opencode-wrapper", Backend: config.BackendOpenCode}, // checked once
			"c": {},                                                             // agent.command with agent.backend
		},
	}}
	require.NoError(t, validateReviewerCLIs(cfg))
	assert.Equal(t, []string{"opencode opencode-wrapper", "omp not-installed-claude"}, checked)

	cfg.Agent.Profiles["b"] = config.AgentProfile{Command: "missing-cli", Backend: config.BackendOpenCode}
	err := validateReviewerCLIs(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reviewer b")

	// End to end: agent.command (fake-agent, the claude backend) is not
	// installed and is not checked; the reviewer's CLI is.
	openCodeReviewer := strings.Replace(reviewerProfileYAML, "      command: fake-reviewer\n", "      command: fake-reviewer\n      backend: opencode\n", 1)
	r := newReviewRig(t, openCodeReviewer)
	r.validate = true
	code, out, errOut := r.review("--pr", "7", "--post=false")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	assert.Contains(t, checked, "opencode fake-reviewer")

	r = newReviewRig(t, strings.Replace(openCodeReviewer, "command: fake-reviewer\n", "command: missing-cli\n", 1))
	r.validate = true
	code, out, _ = r.review("--pr", "7", "--post=false", "--json")
	require.Equal(t, runExitConfig, code, out)
	assert.Contains(t, out, "reviewer reviewer: opencode CLI not found")
	assert.Empty(t, r.turns())
}

// TestReviewResolvesTheTrackerKeyYetHidesTheTokenFromReviewers: a GitHub
// tracker whose api_key is $GITHUB_TOKEN still loads (the token is taken
// out of the environment after the configuration resolved it), and the
// reviewers never see the token.
func TestReviewResolvesTheTrackerKeyYetHidesTheTokenFromReviewers(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	wf := filepath.Join(r.repo, "WORKFLOW.md")
	data, err := os.ReadFile(wf)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(wf, []byte(strings.Replace(string(data), "  kind: memory\n",
		"  kind: github\n  api_key: $GITHUB_TOKEN\n  project_slug: acme/widgets\n", 1)), 0o644))
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", reviewTestToken)

	code, out, errOut := r.review("--pr", "7")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	turns := r.turns()
	require.Len(t, turns, 1)
	assert.False(t, turns[0].tokenVisible, "the reviewer never sees the token")
	assert.Contains(t, r.gh.auth[0], reviewTestToken, "the review was read and posted with it")
	_, set := os.LookupEnv("GITHUB_TOKEN")
	assert.False(t, set, "the token is not left in the environment")
}

// TestReviewRequestsChangesOnlyWhenAskedAndFallsBack: a blocking verdict
// is a COMMENT unless --request-changes; a review GitHub refuses for its
// line comments is posted again with them in the body, and a refused
// "request changes" (the token's own pull request) as a comment.
func TestReviewRequestsChangesOnlyWhenAskedAndFallsBack(t *testing.T) {
	block := `{"verdict":"block","reasons":["the migration is missing"],"comments":[{"path":"README.md","line":3,"body":"Add the migration.","priority":"P1"}]}`

	r := newReviewRig(t, reviewerProfileYAML)
	r.verdict = block
	code, out, errOut := r.review("--pr", "7")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	posted := r.gh.posted()
	require.Len(t, posted, 1)
	assert.Equal(t, "COMMENT", posted[0]["event"], "a blocking verdict never gates the merge by default")
	assert.Contains(t, posted[0]["body"], "### Itervox review: changes requested")

	r = newReviewRig(t, reviewerProfileYAML)
	r.verdict = block
	r.gh.refuseComments, r.gh.refuseRequestChanges = true, true
	code, out, errOut = r.review("--pr", "7", "--request-changes", "--json")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	posted = r.gh.posted()
	require.Len(t, posted, 1)
	assert.Equal(t, "COMMENT", posted[0]["event"], "a refused request-changes falls back to a comment")
	assert.Nil(t, posted[0]["comments"], "a refused line comment is moved into the body")
	assert.Contains(t, posted[0]["body"], "`README.md:3` **P1** Add the migration.")

	r = newReviewRig(t, reviewerProfileYAML)
	r.verdict = block
	code, _, _ = r.review("--pr", "7", "--request-changes")
	require.Equal(t, runExitOK, code)
	assert.Equal(t, "REQUEST_CHANGES", r.gh.posted()[0]["event"])
}

// TestReviewRefusals: a fork's pull request, a closed one, a head commit
// the checkout lacks, no token, and no reviewer: nothing runs and nothing
// is posted.
func TestReviewRefusals(t *testing.T) {
	cases := []struct {
		name, agentExtra string
		edit             func(*reviewRig)
		args             []string
		code             int
		status, message  string
	}{
		{"fork", reviewerProfileYAML, func(r *reviewRig) {
			r.gh.pr["head"] = map[string]any{"sha": r.head, "ref": "feature", "repo": map[string]any{"full_name": "mallory/widgets"}}
		}, nil, runExitConfig, "refused", "mallory/widgets"},
		{"closed", reviewerProfileYAML, func(r *reviewRig) { r.gh.pr["state"] = "closed" }, nil, runExitOK, "nothing_to_do", "closed"},
		{"missing head", reviewerProfileYAML, func(r *reviewRig) {
			r.gh.pr["head"] = map[string]any{"sha": strings.Repeat("ab", 20), "ref": "feature", "repo": map[string]any{"full_name": "acme/widgets"}}
		}, nil, runExitFailed, "failed", "git fetch origin pull/7/head"},
		{"no token", reviewerProfileYAML, func(*reviewRig) { t.Setenv("GH_TOKEN", "") }, nil, runExitConfig, "config_error", "GH_TOKEN"},
		{"no reviewer", "", nil, nil, runExitConfig, "config_error", "agent.reviewer_profile"},
		{"persisted token", reviewerProfileYAML, func(r *reviewRig) {
			rigGit(t, r.repo, "config", "http.https://github.com/.extraheader", "AUTHORIZATION: basic c2VjcmV0LXRva2Vu")
		}, nil, runExitConfig, "refused", "http.https://github.com/.extraheader"},
		{"token in the remote URL", reviewerProfileYAML, func(r *reviewRig) {
			rigGit(t, r.repo, "config", "remote.upstream.url", "https://x-access-token:c2VjcmV0LXRva2Vu@github.com/acme/widgets.git")
		}, nil, runExitConfig, "refused", "remote.upstream.url"},
		{"not posted", reviewerProfileYAML, nil, []string{"--post=false"}, runExitOK, "reviewed", "not posted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReviewRig(t, tc.agentExtra)
			if tc.edit != nil {
				tc.edit(r)
			}
			code, out, errOut := r.review(append([]string{"--pr", "7", "--json"}, tc.args...)...)
			require.Equal(t, tc.code, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
			var got reviewSummary
			require.NoError(t, json.Unmarshal([]byte(out), &got))
			assert.Equal(t, tc.status, got.Status)
			assert.Contains(t, got.Message, tc.message)
			assert.NotContains(t, out+errOut, "c2VjcmV0LXRva2Vu", "a credential's value is never printed")
			assert.Empty(t, r.gh.posted(), "nothing is posted")
			if tc.status != "reviewed" {
				assert.Empty(t, r.turns(), "no reviewer runs")
			}
		})
	}
}

// TestReviewWithoutAVerdictPostsNothing: a reviewer that leaves no
// verdict fails the review; nothing that reads like a real review is
// posted.
func TestReviewWithoutAVerdictPostsNothing(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	r.verdict = ""
	code, out, errOut := r.review("--pr", "7", "--json")
	require.Equal(t, runExitFailed, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	var got reviewSummary
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Contains(t, got.Message, "recorded no verdict")
	assert.Empty(t, r.gh.posted())
}

// TestReviewAgainstALinkedIssue: --issue reads the issue once (the
// reviewer's prompt names it) and never writes to the tracker.
func TestReviewAgainstALinkedIssue(t *testing.T) {
	r := newReviewRig(t, reviewerProfileYAML)
	r.verdict = `{"verdict":"approve","reasons":["ok"]}`
	// The verdict path names the issue the reviewer reviews.
	prev := r.runner.fn
	r.runner.fn = func(rt runTurn) (agent.TurnResult, error) {
		dir := filepath.Join(rt.ws, filepath.FromSlash(orchestrator.ReviewRelDir("ENG-1", "reviewer")))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return agent.TurnResult{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, orchestrator.ReviewVerdictFileName), []byte(r.verdict), 0o644); err != nil {
			return agent.TurnResult{}, err
		}
		return prev(rt)
	}
	code, out, errOut := r.review("--pr", "7", "--issue", "ENG-1")
	require.Equal(t, runExitOK, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	turns := r.turns()
	require.Len(t, turns, 1)
	assert.Contains(t, turns[0].prompt, "ENG-1")
	assert.Zero(t, r.implementer, "the linked issue is active in the tracker; still no implementer runs")
	assert.Equal(t, "Todo", r.issue().State, "the linked issue stays where it was")
	assert.Empty(t, r.issue().Comments)
	require.Len(t, r.gh.posted(), 1)
}
