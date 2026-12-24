package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/procgroup"
)

// ErrNoHookShell is why every hook fails on a Windows host without bash:
// hooks are bash scripts, and procgroup.Shell found neither $ITERVOX_SHELL,
// Git for Windows' bash nor a bash on PATH.
var ErrNoHookShell = errors.New("no bash to run hooks with: install Git for Windows (Git Bash) or set ITERVOX_SHELL to a bash.exe")

const defaultHookTimeoutMs = 60000
const maxHookOutputBytes = 256 * 1024

// itervoxEnvAllowlist lists env vars the daemon explicitly threads into hook
// subprocesses on top of the inherited environment. ITERVOX_BIN is critical
// (P0-F) — without it, hooks that call `itervox action ...` resolve to whatever
// `which itervox` finds on the hook PATH, which is typically the system-
// installed binary, not the running daemon's binary. The other ITERVOX_* vars
// are surfaced for completeness so hooks can address the running daemon
// without scraping arguments.
var itervoxEnvAllowlist = []string{
	"ITERVOX_BIN",
	"ITERVOX_API_TOKEN",
	"ITERVOX_DAEMON_URL",
	"ITERVOX_ACTION_TOKEN",
}

// RunHook runs a shell script in the given workspacePath directory using
// `bash -lc <script>` (on Windows, procgroup.Shell's bash; with none it
// fails with ErrNoHookShell). An empty script is a no-op. timeoutMs <= 0 falls
// back to the default of 60000ms.
//
// The optional logFn, if provided, is called once per output line after the
// hook completes (or fails), so callers can forward hook stdout/stderr to a
// per-issue log buffer.
//
// Returns an error tagged "hook_timeout" on deadline exceeded, or
// "hook_failed" on non-zero exit. The parent ctx is also respected.
func RunHook(ctx context.Context, script, workspacePath string, timeoutMs int, logFn ...func(string)) error {
	if strings.TrimSpace(script) == "" {
		return nil
	}
	if timeoutMs <= 0 {
		timeoutMs = defaultHookTimeoutMs
	}

	deadline := time.Duration(timeoutMs) * time.Millisecond
	hookCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	shell := procgroup.Shell("bash")
	if shell == "" {
		return fmt.Errorf("hook_failed: %w", ErrNoHookShell)
	}
	out := &cappedOutput{max: maxHookOutputBytes}
	cmd := exec.CommandContext(hookCtx, shell, "-lc", script)
	cmd.Dir = workspacePath
	cmd.Stdout = out
	cmd.Stderr = out
	// Scrubbed: a hook script that runs git must act on this workspace,
	// not on a repository named by an inherited GIT_DIR.
	cmd.Env = append(hookEnv(gitexec.Environ()), HookEnvFrom(ctx)...)
	setHookProcessGroup(cmd)

	// Start + Track + Wait rather than Run so the hook's group is in the
	// CORE-042 orphan ledger while it runs.
	runErr := procgroup.Start(cmd)
	if runErr == nil {
		untrack := procgroup.Track(ctx, cmd)
		runErr = cmd.Wait()
		untrack()
	}

	// Forward hook output to caller's log function, if provided.
	if len(logFn) > 0 && logFn[0] != nil {
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.TrimSpace(line) != "" {
				logFn[0](line)
			}
		}
	}

	if runErr != nil {
		if hookCtx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("hook_timeout: script exceeded %dms", timeoutMs)
		}
		output := strings.TrimSpace(out.String())
		if output != "" {
			return fmt.Errorf("hook_failed: %w\n%s", runErr, output)
		}
		return fmt.Errorf("hook_failed: %w", runErr)
	}
	return nil
}

type hookEnvKey struct{}

// hookEnvValue is the extra hook environment a context carries: fixed
// entries, and funcs read when a hook starts (WithLazyHookEnv).
type hookEnvValue struct {
	vars []string
	lazy []func() []string
}

func hookEnvOf(ctx context.Context) hookEnvValue {
	v, _ := ctx.Value(hookEnvKey{}).(hookEnvValue)
	return v
}

// WithHookEnv returns ctx carrying extra NAME=value entries for every hook
// RunHook starts with it (#250: ITERVOX_PORT). They are applied after the
// inherited environment, so they win over an inherited value.
func WithHookEnv(ctx context.Context, vars ...string) context.Context {
	if len(vars) == 0 {
		return ctx
	}
	v := hookEnvOf(ctx)
	v.vars = append(slices.Clone(v.vars), vars...)
	return context.WithValue(ctx, hookEnvKey{}, v)
}

// WithLazyHookEnv returns ctx carrying fn, which every hook RunHook starts
// with it calls as it starts, for entries whose value can change during a
// run (#376: the issue's Slack thread). They are applied after the fixed
// entries.
func WithLazyHookEnv(ctx context.Context, fn func() []string) context.Context {
	if fn == nil {
		return ctx
	}
	v := hookEnvOf(ctx)
	v.lazy = append(slices.Clone(v.lazy), fn)
	return context.WithValue(ctx, hookEnvKey{}, v)
}

// HookEnvFrom returns the extra hook environment ctx carries (nil when
// none), the lazy entries read now. A copy, so a caller may append to it.
func HookEnvFrom(ctx context.Context) []string {
	v := hookEnvOf(ctx)
	out := slices.Clone(v.vars)
	for _, fn := range v.lazy {
		out = append(out, fn()...)
	}
	return out
}

// PortEnv is the ITERVOX_PORT entry for port, or nil when port is 0.
func PortEnv(port int) []string {
	if port <= 0 {
		return nil
	}
	return []string{PortEnvVar + "=" + strconv.Itoa(port)}
}

// PortEnvVar is the variable agents and hooks find their workspace port in.
const PortEnvVar = "ITERVOX_PORT"

// The run context a hook reads (#377). The daemon sets each one it knows
// over any inherited value, and strips an inherited one it does not set
// (hookEnv), so a stale export in its own environment never reaches a
// hook. ITERVOX_ISSUE_IDENTIFIER and ITERVOX_RUN_ID carry the same values
// an agent with allowed_actions gets under those names.
const (
	HookEnvIssueIdentifier = "ITERVOX_ISSUE_IDENTIFIER"
	HookEnvIssueID         = "ITERVOX_ISSUE_ID"
	HookEnvIssueURL        = "ITERVOX_ISSUE_URL"
	HookEnvBranch          = "ITERVOX_BRANCH"
	HookEnvRunID           = "ITERVOX_RUN_ID"
	HookEnvProfile         = "ITERVOX_PROFILE"
	HookEnvRunOutcome      = "ITERVOX_RUN_OUTCOME"
	// HookEnvNeedsPersonKind / HookEnvNeedsPersonText are the first
	// needs-person item (#387) the turn before an after_run hook raised:
	// its kind and its text. Unset when the turn raised none.
	HookEnvNeedsPersonKind = "ITERVOX_NEEDS_PERSON_KIND"
	HookEnvNeedsPersonText = "ITERVOX_NEEDS_PERSON_TEXT"
	// HookEnvSlackChannel / HookEnvSlackThreadTS are the issue's Slack
	// thread (#376, hub.slack.thread_per_issue): the conversation and the
	// parent message's ts, read as each hook starts. Unset when the issue
	// has none yet.
	HookEnvSlackChannel  = "ITERVOX_SLACK_CHANNEL"
	HookEnvSlackThreadTS = "ITERVOX_SLACK_THREAD_TS"
)

// hookRunContextKeys are the run context variables above.
var hookRunContextKeys = []string{
	HookEnvIssueIdentifier, HookEnvIssueID, HookEnvIssueURL, HookEnvBranch,
	HookEnvRunID, HookEnvProfile, HookEnvRunOutcome,
	HookEnvNeedsPersonKind, HookEnvNeedsPersonText,
	HookEnvSlackChannel, HookEnvSlackThreadTS,
}

// How the turn before an after_run hook ended (ITERVOX_RUN_OUTCOME).
const (
	OutcomeSucceeded     = "succeeded"
	OutcomeFailed        = "failed"
	OutcomeInputRequired = "input_required"
	OutcomeCancelled     = "cancelled"
	OutcomeTimedOut      = "timed_out"
)

// IssueHookEnv is the issue's part of a hook's run context (#377): its
// identifier, tracker id and URL, and the workspace branch. Empty values
// are left out.
func IssueHookEnv(identifier, id, url, branch string) []string {
	return hookVars(HookEnvIssueIdentifier, identifier, HookEnvIssueID, id, HookEnvIssueURL, url, HookEnvBranch, branch)
}

// RunHookEnv is a run's part (#377): its id and the profile it runs.
func RunHookEnv(runID, profile string) []string {
	return hookVars(HookEnvRunID, runID, HookEnvProfile, profile)
}

// OutcomeHookEnv is how the turn before an after_run hook ended (#377).
func OutcomeHookEnv(outcome string) []string {
	return hookVars(HookEnvRunOutcome, outcome)
}

// NeedsPersonHookEnv is the needs-person item (#387) the turn before an
// after_run hook raised: its kind and text, or nil when kind or text is
// empty.
func NeedsPersonHookEnv(kind, text string) []string {
	if kind == "" || text == "" {
		return nil
	}
	return hookVars(HookEnvNeedsPersonKind, kind, HookEnvNeedsPersonText, text)
}

// SlackThreadHookEnv is an issue's Slack thread (#376): its conversation
// and parent ts, or nil when either is empty.
func SlackThreadHookEnv(channel, threadTS string) []string {
	if channel == "" || threadTS == "" {
		return nil
	}
	return hookVars(HookEnvSlackChannel, channel, HookEnvSlackThreadTS, threadTS)
}

// hookVars turns name, value pairs into NAME=value entries, leaving out an
// empty value and one a process environment cannot hold (a NUL byte).
func hookVars(pairs ...string) []string {
	var out []string
	for i := 0; i+1 < len(pairs); i += 2 {
		if v := pairs[i+1]; v != "" && !strings.ContainsRune(v, 0) {
			out = append(out, pairs[i]+"="+v)
		}
	}
	return out
}

type cappedOutput struct {
	max       int
	buf       []byte
	truncated bool
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		b.truncated = true
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.max {
		drop := len(b.buf) + len(p) - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *cappedOutput) String() string {
	if !b.truncated {
		return string(b.buf)
	}
	return "[hook output truncated]\n" + string(b.buf)
}

// hookEnv assembles the env slice for a hook subprocess. It starts from the
// inherited base (typically os.Environ() — the daemon's env), guarantees that
// every variable in itervoxEnvAllowlist whose process-level value is non-empty
// is present, and overwrites any inherited duplicates so the daemon's view
// wins over any pre-existing stale value (e.g. an operator who exported
// ITERVOX_BIN in their shell rc). An inherited run context variable (#377)
// is dropped: only the daemon's own value, from WithHookEnv, reaches a hook.
func hookEnv(base []string) []string {
	out := make([]string, 0, len(base)+len(itervoxEnvAllowlist))
	for _, v := range base {
		if isItervoxAllowlistKey(v) || hasEnvKey(v, hookRunContextKeys) {
			continue
		}
		out = append(out, v)
	}
	for _, key := range itervoxEnvAllowlist {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			out = append(out, key+"="+val)
		}
	}
	return out
}

func isItervoxAllowlistKey(kv string) bool {
	return hasEnvKey(kv, itervoxEnvAllowlist)
}

// hasEnvKey reports whether the NAME=value entry kv names one of keys.
func hasEnvKey(kv string, keys []string) bool {
	for _, key := range keys {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}

// setHookProcessGroup runs the hook in its own process group and kills the
// whole group on cancellation. procgroup.Configure (CORE-150) re-sends
// SIGKILL until the group is empty, so a child the hook's shell was forking
// at the instant of the first kill cannot escape it — the same fix the
// agent runners use, from the same shared helper.
func setHookProcessGroup(cmd *exec.Cmd) {
	procgroup.Configure(cmd, 5*time.Second)
}
