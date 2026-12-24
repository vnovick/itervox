package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runContextScript prints every run context variable, unset ones as "-".
func runContextScript(out string) string {
	return `printf '%s|%s|%s|%s|%s|%s|%s' "${ITERVOX_ISSUE_IDENTIFIER--}" "${ITERVOX_ISSUE_ID--}" ` +
		`"${ITERVOX_ISSUE_URL--}" "${ITERVOX_BRANCH--}" "${ITERVOX_RUN_ID--}" "${ITERVOX_PROFILE--}" ` +
		`"${ITERVOX_RUN_OUTCOME--}" > '` + out + `'`
}

func readHookOutput(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// TestHookRunContextWinsOverInheritedValues (#377): a hook reads the run
// context the daemon sets, never a stale value exported in the daemon's
// own environment — one the daemon sets is replaced, one it does not set
// is dropped.
func TestHookRunContextWinsOverInheritedValues(t *testing.T) {
	for _, k := range hookRunContextKeys {
		t.Setenv(k, "stale-"+k)
	}
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "env.txt")
	ctx := WithHookEnv(context.Background(), IssueHookEnv("ENG-1", "id-1", "https://linear.app/x/issue/ENG-1", "itervox/eng-1")...)
	ctx = WithHookEnv(ctx, RunHookEnv("run-7", "implementer")...)
	require.NoError(t, RunHook(ctx, runContextScript(out), dir, 5000))
	assert.Equal(t, "ENG-1|id-1|https://linear.app/x/issue/ENG-1|itervox/eng-1|run-7|implementer|-", readHookOutput(t, out),
		"set values win; the outcome the daemon did not set is not inherited")

	require.NoError(t, RunHook(context.Background(), runContextScript(out), dir, 5000))
	assert.Equal(t, "-|-|-|-|-|-|-", readHookOutput(t, out), "no run context: nothing inherited")
}

// TestHookVarsLeaveOutEmptyAndUnusableValues (#377): an empty value is left
// out, and so is one a process environment cannot carry (a NUL byte).
func TestHookVarsLeaveOutEmptyAndUnusableValues(t *testing.T) {
	assert.Equal(t, []string{"ITERVOX_ISSUE_IDENTIFIER=ENG-1"}, IssueHookEnv("ENG-1", "", "", ""))
	assert.Empty(t, RunHookEnv("", ""))
	assert.Equal(t, []string{"ITERVOX_ISSUE_IDENTIFIER=ENG-1", "ITERVOX_BRANCH=b"}, IssueHookEnv("ENG-1", "id\x00x", "", "b"))
	assert.Equal(t, []string{"ITERVOX_RUN_OUTCOME=failed"}, OutcomeHookEnv(OutcomeFailed))
}

// TestBeforeRemoveKnowsItsIssueAndBranch (#377): the workspace manager's
// before_remove hook reads the issue and branch it removes, over a run
// context the caller's ctx carries.
func TestBeforeRemoveKnowsItsIssueAndBranch(t *testing.T) {
	root := t.TempDir()
	mgr := portTestManager(t, root, 41000, 41003)
	stubPortFree(t)
	ctx := context.Background()
	_, err := mgr.EnsureWorkspace(ctx, "ENG-1", "")
	require.NoError(t, err)
	out := filepath.Join(t.TempDir(), "env.txt")
	mgr.cfg.Hooks.BeforeRemove = runContextScript(out)
	caller := WithHookEnv(ctx, IssueHookEnv("ENG-1", "id-1", "", "")...)
	caller = WithHookEnv(caller, RunHookEnv("run-3", "")...)
	require.NoError(t, mgr.RemoveWorkspace(caller, "ENG-1", "itervox/eng-1"))
	got := readHookOutput(t, out)
	assert.True(t, strings.HasPrefix(got, "ENG-1|id-1|-|itervox/eng-1|run-3|"), got)

	_, err = mgr.EnsureWorkspace(ctx, "ENG-2", "")
	require.NoError(t, err)
	require.NoError(t, mgr.RemoveWorkspace(ctx, "ENG-2", ""))
	assert.Equal(t, "ENG-2|-|-|-|-|-|-", readHookOutput(t, out), "cleanup outside a run: the issue only")
}

// TestNeedsPersonHookEnv (#387): an after_run hook reads the needs-person
// item its turn raised, kind and text (multi-line text intact); an
// inherited value never reaches a hook whose turn raised none; an item
// missing its kind or text sets nothing.
func TestNeedsPersonHookEnv(t *testing.T) {
	t.Setenv(HookEnvNeedsPersonKind, "stale-kind")
	t.Setenv(HookEnvNeedsPersonText, "stale-text")
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "env.txt")
	script := `printf '%s|%s' "${ITERVOX_NEEDS_PERSON_KIND--}" "${ITERVOX_NEEDS_PERSON_TEXT--}" > '` + out + `'`

	ctx := WithHookEnv(context.Background(), NeedsPersonHookEnv("product", "Keep the old default?\nOr change it?")...)
	require.NoError(t, RunHook(ctx, script, dir, 5000))
	assert.Equal(t, "product|Keep the old default?\nOr change it?", readHookOutput(t, out))

	require.NoError(t, RunHook(context.Background(), script, dir, 5000))
	assert.Equal(t, "-|-", readHookOutput(t, out), "no item: nothing inherited")

	assert.Empty(t, NeedsPersonHookEnv("", "text"))
	assert.Empty(t, NeedsPersonHookEnv("product", ""))
	assert.Equal(t, []string{"ITERVOX_NEEDS_PERSON_KIND=owner", "ITERVOX_NEEDS_PERSON_TEXT=t"}, NeedsPersonHookEnv("owner", "t"))
}

// TestHookSlackThreadIsReadAsTheHookStarts (#376): a lazy hook entry (the
// issue's Slack thread) is read when each hook starts, so a thread that
// began during the run reaches a later hook; one copied with HookEnvFrom
// keeps the value read then; an inherited ITERVOX_SLACK_* is dropped.
func TestHookSlackThreadIsReadAsTheHookStarts(t *testing.T) {
	t.Setenv(HookEnvSlackChannel, "C0STALE")
	t.Setenv(HookEnvSlackThreadTS, "1.1")
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "env.txt")
	script := `printf '%s|%s' "${ITERVOX_SLACK_CHANNEL--}" "${ITERVOX_SLACK_THREAD_TS--}" > '` + out + `'`
	channel, ts := "", ""
	ctx := WithHookEnv(context.Background(), IssueHookEnv("ENG-1", "", "", "")...)
	ctx = WithLazyHookEnv(ctx, func() []string { return SlackThreadHookEnv(channel, ts) })
	ctx = WithHookEnv(ctx, OutcomeHookEnv(OutcomeSucceeded)...) // later fixed entries keep the lazy one

	require.NoError(t, RunHook(ctx, script, dir, 5000))
	assert.Equal(t, "-|-", readHookOutput(t, out), "no thread yet: unset, never the inherited value")

	channel, ts = "C0ALPHA", "1700000000.000001"
	require.NoError(t, RunHook(ctx, script, dir, 5000))
	assert.Equal(t, "C0ALPHA|1700000000.000001", readHookOutput(t, out), "read as the hook starts")

	copied := WithHookEnv(context.Background(), HookEnvFrom(ctx)...)
	channel, ts = "C0OTHER", "1700000000.000009"
	require.NoError(t, RunHook(copied, script, dir, 5000))
	assert.Equal(t, "C0ALPHA|1700000000.000001", readHookOutput(t, out), "a copy keeps what it read")
	assert.Empty(t, SlackThreadHookEnv("C0ALPHA", ""))
	assert.Nil(t, HookEnvFrom(WithLazyHookEnv(context.Background(), nil)))
}
