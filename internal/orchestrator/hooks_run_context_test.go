package orchestrator_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/tracker"
)

// runContextHook appends one line per run of a hook:
// kind|issue|id|url|branch|run|profile|outcome, an unset value as "-".
func runContextHook(kind, out string) string {
	return `printf '%s|%s|%s|%s|%s|%s|%s|%s\n' ` + kind +
		` "${ITERVOX_ISSUE_IDENTIFIER--}" "${ITERVOX_ISSUE_ID--}" "${ITERVOX_ISSUE_URL--}" "${ITERVOX_BRANCH--}"` +
		` "${ITERVOX_RUN_ID--}" "${ITERVOX_PROFILE--}" "${ITERVOX_RUN_OUTCOME--}" >> '` + out + `'`
}

// outcomeRunner ends every turn with result and err.
type outcomeRunner struct {
	result agent.TurnResult
	err    error
}

func (r outcomeRunner) RunTurn(context.Context, agent.Logger, func(agent.TurnResult), *string, string, string, string, string, string, int, int, agent.PermissionMode) (agent.TurnResult, error) {
	return r.result, r.err
}

// hookLines runs ENG-1 once under the profile impl with every run hook
// writing its run context, and returns the first run's lines by hook kind.
func hookLines(t *testing.T, runner agent.Runner, kinds ...string) map[string][]string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "hooks.txt")
	cfg := baseConfig()
	cfg.Polling.IntervalMs = 20
	cfg.Agent.MaxTurns = 1
	cfg.Agent.MaxRetries = 0
	cfg.Workspace.Worktree = true
	cfg.Agent.Profiles = map[string]config.AgentProfile{"impl": {Command: "claude"}}
	cfg.Hooks.AfterCreate = runContextHook("after_create", out)
	cfg.Hooks.BeforeRun = runContextHook("before_run", out)
	cfg.Hooks.AfterRun = runContextHook("after_run", out)
	issue := makeIssue("id1", "ENG-1", "Todo", nil, nil)
	url := "https://tracker.example/issue/ENG-1"
	issue.URL = &url
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	orch := orchestrator.New(cfg, mt, runner, &portProvider{dir: t.TempDir()})
	orch.SetIssueProfile("ENG-1", "impl")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	go orch.Run(ctx) //nolint:errcheck

	got := map[string][]string{}
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(out)
		if err != nil {
			return false
		}
		got = map[string][]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			kind, rest, _ := strings.Cut(line, "|")
			if len(got[kind]) == 0 { // the first run's
				got[kind] = strings.Split(rest, "|")
			}
		}
		for _, k := range kinds {
			if len(got[k]) == 0 {
				return false
			}
		}
		return true
	}, 8*time.Second, 20*time.Millisecond)
	return got
}

// TestHooksKnowTheirIssueAndRun (#377): after_create, before_run and
// after_run read the issue's identifier, tracker id and URL, the worktree
// branch, the run's id and its profile; only after_run reads an outcome,
// and an outcome exported in the daemon's own environment never leaks.
func TestHooksKnowTheirIssueAndRun(t *testing.T) {
	t.Setenv("ITERVOX_RUN_OUTCOME", "stale")
	t.Setenv("ITERVOX_ISSUE_URL", "stale")
	got := hookLines(t, outcomeRunner{result: agent.TurnResult{SessionID: "s", ResultText: "ok"}},
		"after_create", "before_run", "after_run")
	runID := got["before_run"][4]
	require.NotEqual(t, "-", runID)
	for _, kind := range []string{"after_create", "before_run", "after_run"} {
		outcome := "-"
		if kind == "after_run" {
			outcome = "succeeded"
		}
		assert.Equal(t, []string{"ENG-1", "id1", "https://tracker.example/issue/ENG-1", "itervox/eng-1", runID, "impl", outcome},
			got[kind], kind)
	}
}

// TestAfterRunReadsHowTheTurnEnded (#377): ITERVOX_RUN_OUTCOME is
// succeeded, failed, input_required, cancelled (the turn was interrupted
// while the run went on) or timed_out (the hard turn timeout, or no output
// for read_timeout_ms).
func TestAfterRunReadsHowTheTurnEnded(t *testing.T) {
	for _, tc := range []struct {
		want   string
		runner outcomeRunner
	}{
		{"succeeded", outcomeRunner{result: agent.TurnResult{SessionID: "s", ResultText: "ok"}}},
		{"failed", outcomeRunner{result: agent.TurnResult{SessionID: "s", Failed: true, FailureText: "boom"}}},
		{"input_required", outcomeRunner{result: agent.TurnResult{SessionID: "s", InputRequired: true, ResultText: "Which one?"}}},
		{"cancelled", outcomeRunner{result: agent.TurnResult{SessionID: "s", Failed: true}, err: context.Canceled}},
		{"timed_out", outcomeRunner{result: agent.TurnResult{SessionID: "s", Failed: true}, err: context.DeadlineExceeded}},
		{"timed_out", outcomeRunner{result: agent.TurnResult{SessionID: "s", Failed: true},
			err: fmt.Errorf("%w after 30000ms idle", agent.ErrReadTimeout)}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			got := hookLines(t, tc.runner, "after_run")
			assert.Equal(t, tc.want, got["after_run"][6])
			assert.Equal(t, "ENG-1", got["after_run"][0])
		})
	}
}

// threadStartingRunner is outcomeRunner that marks started during its turn.
type threadStartingRunner struct {
	outcomeRunner
	started *atomic.Bool
}

func (r threadStartingRunner) RunTurn(ctx context.Context, l agent.Logger, f func(agent.TurnResult), s *string, a, b, c, d, e string, x, y int, p agent.PermissionMode) (agent.TurnResult, error) {
	r.started.Store(true)
	return r.outcomeRunner.RunTurn(ctx, l, f, s, a, b, c, d, e, x, y, p)
}

// TestHooksReadTheIssuesSlackThread (#376): every hook of a run reads its
// issue's Slack thread from SetHookThreadEnv as it starts, so a thread the
// hub started during the turn reaches after_run, not before_run.
func TestHooksReadTheIssuesSlackThread(t *testing.T) {
	out := filepath.Join(t.TempDir(), "hooks.txt")
	cfg := baseConfig()
	cfg.Polling.IntervalMs = 20
	cfg.Agent.MaxTurns = 1
	cfg.Agent.MaxRetries = 0
	hook := func(kind string) string {
		return `printf '%s|%s|%s\n' ` + kind + ` "${ITERVOX_SLACK_CHANNEL--}" "${ITERVOX_SLACK_THREAD_TS--}" >> '` + out + `'`
	}
	cfg.Hooks.BeforeRun, cfg.Hooks.AfterRun = hook("before_run"), hook("after_run")
	mt := tracker.NewMemoryTracker([]domain.Issue{makeIssue("id1", "ENG-1", "Todo", nil, nil)}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	started := &atomic.Bool{}
	orch := orchestrator.New(cfg, mt, threadStartingRunner{outcomeRunner{result: agent.TurnResult{SessionID: "s", ResultText: "ok"}}, started},
		&portProvider{dir: t.TempDir()})
	var asked atomic.Value
	orch.SetHookThreadEnv(func(identifier string) []string {
		asked.Store(identifier)
		if !started.Load() {
			return nil
		}
		return []string{"ITERVOX_SLACK_CHANNEL=C0ALPHA", "ITERVOX_SLACK_THREAD_TS=1700000000.000001"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	go orch.Run(ctx) //nolint:errcheck
	var lines []string
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(out)
		lines = strings.Split(strings.TrimSpace(string(data)), "\n")
		return err == nil && len(lines) >= 2
	}, 8*time.Second, 20*time.Millisecond)
	assert.Equal(t, "before_run|-|-", lines[0], "no thread before the turn")
	assert.Equal(t, "after_run|C0ALPHA|1700000000.000001", lines[1])
	assert.Equal(t, "ENG-1", asked.Load())
}
