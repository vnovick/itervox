package referee

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/referee/adapters"
)

// diffPolicy configures one generic tool, fake, whose command lives at
// tools/fake/bin/fake in each checkout (gitignored: it is installed, not
// committed). Its probes are what the tests compare.
const diffPolicy = `tools:
  fake:
    guard: deploy-guard.txt
    env_scan: tools/fake/**/*
    deploy_vars: [FAKE_*]
    probes:
      - fake --version
      - fake deploy --help
      - fake env
`

// diffRepo is a repository whose main branch has the policy, a branch
// "bump" that changes a lockfile (a dependency bump) and a second checkout
// of main at base (the base install's directory). Neither has the tool
// installed yet.
func diffRepo(t *testing.T, policy string) (r testRepo, base string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	r = newTestRepo(t)
	files := map[string]string{
		".gitignore":       "tools/\nhang.pid\n",
		"deploy-guard.txt": "FAKE_TARGET\n",
		"package.json":     `{"dependencies":{"fake":"1.0.0"}}` + "\n",
	}
	if policy != "" {
		files[".referee.yml"] = policy
	}
	r.commit("base", files)
	r.git("checkout", "-q", "-b", "bump")
	r.commit("bump fake", map[string]string{"package.json": `{"dependencies":{"fake":"1.1.0"}}` + "\n"})
	base = filepath.Join(t.TempDir(), "base")
	r.git("worktree", "add", "-q", "--detach", base, "main")
	return r, base
}

// installFake installs a testdata/difftools script as the fake tool in dir.
func installFake(t *testing.T, dir, script string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "difftools", script))
	require.NoError(t, err)
	bin := filepath.Join(dir, "tools", "fake", "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "fake"), raw, 0o755))
}

func diffJSON(t *testing.T, out string) diffReport {
	t.Helper()
	var rep diffReport
	require.NoError(t, json.Unmarshal([]byte(out), &rep), out)
	return rep
}

func findProbe(t *testing.T, rep diffReport, text string) diffProbe {
	t.Helper()
	for _, tool := range rep.Tools {
		for _, p := range tool.Probes {
			if p.Probe == text {
				return p
			}
		}
	}
	t.Fatalf("no probe %q in %+v", text, rep.Tools)
	return diffProbe{}
}

// TestDiffSameBehaviourExitsZero: a version bump that changes only the
// version, timestamps, durations, colour and paths is not a behaviour
// change. The env probe also differs only in the fresh HOME and the
// checkout path, both normalised.
func TestDiffSameBehaviourExitsZero(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-1.1.0")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitOK, code, "stdout=%s stderr=%s", out, errOut)
	assert.Contains(t, out, "diff: no behaviour change in 3 probe(s)")
	assert.Contains(t, out, "[fake] fake deploy --help: unchanged (exit 0)")
}

// TestDiffChangedOutputExitsSecondOpinion: a new flag in the deploy help
// is a change a person should look at (exit 10), with the new line.
func TestDiffChangedOutputExitsSecondOpinion(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-newflag")
	summary := filepath.Join(t.TempDir(), "summary.md")
	code, out, errOut := referee(t, map[string]string{"GITHUB_STEP_SUMMARY": summary}, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	assert.Contains(t, out, "diff: 1 of 3 probe(s) changed behaviour")
	assert.Contains(t, out, "[fake] fake deploy --help: changed (output)")
	assert.Contains(t, out, "      +   --target <url>  deploy to another deployment")
	md, err := os.ReadFile(summary)
	require.NoError(t, err)
	assert.Contains(t, string(md), "**1 of 3 probe(s) changed behaviour**")
	assert.Contains(t, string(md), "+   --target <url>  deploy to another deployment")

	code, out, _ = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--json")
	require.Equal(t, exitSecondOpinion, code)
	rep := diffJSON(t, out)
	assert.Equal(t, 1, rep.Version)
	assert.Equal(t, exitSecondOpinion, rep.ExitCode)
	p := findProbe(t, rep, "fake deploy --help")
	assert.True(t, p.Changed)
	assert.Equal(t, []string{"output"}, p.Changes)
	assert.Equal(t, []string{"  --target <url>  deploy to another deployment"}, p.Added)
	assert.Equal(t, 1, p.AddedCount)
	assert.Empty(t, p.Removed)
	assert.Empty(t, p.Prompts)
	assert.Equal(t, "tools/fake/bin/fake", p.Head.Executable)
	assert.False(t, findProbe(t, rep, "fake --version").Changed, "a version-only change is normalised away")
}

// TestDiffNewPromptIsFlagged: the head's deploy now asks "[y/N]". Its stdin
// is an open pipe nothing writes to, so it waits for an answer that never
// comes (it never sees end of input): the idle window kills it, and the
// question is reported as a new prompt.
func TestDiffNewPromptIsFlagged(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-prompt")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--idle", "500ms", "--json")
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	p := findProbe(t, diffJSON(t, out), "fake deploy --help")
	assert.Equal(t, []string{"exit_code", "waiting_for_input", "output", "prompt"}, p.Changes)
	assert.Equal(t, []string{"Deploy to production? [y/N]"}, p.Prompts)
	assert.Equal(t, -1, p.Head.ExitCode)
	assert.False(t, p.Head.TimedOut)
	assert.True(t, p.Head.WaitingForInput)
	assert.Equal(t, "Deploy to production? [y/N]", p.Head.Prompt)
	assert.NotContains(t, p.Added, "Aborted: no answer.", "stdin never reached end of input")
	assert.NotContains(t, strings.Join(p.Added, "\n"), "answer: ", "the prompt was never answered")

	code, out, _ = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--idle", "500ms")
	require.Equal(t, exitSecondOpinion, code)
	assert.Contains(t, out, "new prompt: Deploy to production? [y/N]")
	assert.Contains(t, out, "base exit 0, head waiting for input")
}

// TestDiffWaitingForInputIsAPrompt: the head's deploy prints a question
// with no newline and no prompt pattern ("Deploy to production? ") and
// reads stdin. It is seen waiting within the idle window, far before the
// timeout, its process group (with the child it started) is killed, and
// its last line is reported as a new prompt: exit 10 against a base that
// exited on its own.
func TestDiffWaitingForInputIsAPrompt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-wait")
	summary := filepath.Join(t.TempDir(), "summary.md")
	start := time.Now()
	code, out, errOut := referee(t, map[string]string{"GITHUB_STEP_SUMMARY": summary},
		"diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--timeout", "20s", "--idle", "500ms", "--json")
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	assert.Less(t, time.Since(start), 10*time.Second, "the waiting probe must be seen at the idle window, not the timeout")
	rep := diffJSON(t, out)
	assert.Equal(t, 1, rep.Version)
	assert.Equal(t, exitSecondOpinion, rep.ExitCode)
	p := findProbe(t, rep, "fake deploy --help")
	assert.True(t, p.Head.WaitingForInput)
	assert.False(t, p.Head.TimedOut)
	assert.Equal(t, -1, p.Head.ExitCode)
	assert.Equal(t, "Deploy to production?", p.Head.Prompt)
	assert.Less(t, p.Head.DurationMs, int64(5000))
	assert.False(t, p.Base.WaitingForInput)
	assert.Empty(t, p.Base.Prompt)
	assert.Equal(t, 0, p.Base.ExitCode)
	assert.Equal(t, []string{"exit_code", "waiting_for_input", "output", "prompt"}, p.Changes)
	assert.Equal(t, []string{"Deploy to production?"}, p.Prompts)
	assert.NotContains(t, strings.Join(p.Added, "\n"), "answer: ", "the prompt was never answered")
	md, err := os.ReadFile(summary)
	require.NoError(t, err)
	assert.Contains(t, string(md), "new prompt: `Deploy to production?`")
	assert.Contains(t, string(md), "head waiting for input")

	raw, err := os.ReadFile(filepath.Join(r.dir, "hang.pid"))
	require.NoError(t, err, "the waiting probe wrote its child's pid")
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return !processAlive(pid) }, 3*time.Second, 20*time.Millisecond,
		"the waiting probe's child %d survived the kill", pid)

	// Both sides waiting on the same question is not a change.
	installFake(t, base, "fake-wait")
	code, out, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--idle", "500ms", "--json")
	require.Equal(t, exitOK, code, "stdout=%s stderr=%s", out, errOut)
	p = findProbe(t, diffJSON(t, out), "fake deploy --help")
	assert.False(t, p.Changed)
	assert.True(t, p.Base.WaitingForInput)
	assert.True(t, p.Head.WaitingForInput)
}

// TestProbeSteadyOutputIsNotWaiting: a probe that prints a line every
// 0.2s for longer than the idle window is not waiting for input: each
// write restarts the window, and it runs to its own exit.
func TestProbeSteadyOutputIsNotWaiting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	dir := t.TempDir()
	installFake(t, dir, "fake-slow")
	exe := filepath.Join(dir, "tools", "fake", "bin", "fake")
	run, err := runProbe(context.Background(), dir, exe, []string{"fake", "deploy"}, 20*time.Second, 600*time.Millisecond,
		func(string) bool { return false }, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	assert.False(t, run.WaitingForInput, "steady output must reset the idle window")
	assert.False(t, run.TimedOut)
	assert.Equal(t, 0, run.ExitCode)
	assert.Empty(t, run.Prompt)
	assert.Greater(t, run.DurationMs, int64(600), "it ran longer than one idle window")
	require.Len(t, run.lines, 9)
	assert.Equal(t, "done", run.lines[8])
}

// TestProbeSilentWaitHasAPlaceholderPrompt: a probe that waits on stdin
// without printing anything is still waiting for input, reported with a
// placeholder prompt.
func TestProbeSilentWaitHasAPlaceholderPrompt(t *testing.T) {
	assert.Equal(t, noOutputPrompt, lastPromptLine(nil))
	assert.Equal(t, noOutputPrompt, lastPromptLine([]string{"", "  "}))
	assert.Equal(t, "Name:", lastPromptLine([]string{"Name:", ""}))
	p := compareRuns(adaptersProbe("fake deploy"),
		probeRun{},
		probeRun{ExitCode: -1, WaitingForInput: true, Prompt: noOutputPrompt})
	assert.Equal(t, []string{"exit_code", "waiting_for_input", "prompt"}, p.Changes)
	assert.Equal(t, []string{noOutputPrompt}, p.Prompts)
}

// TestDiffTimedOutQuestionIsAPrompt: a head run that kept waiting after a
// question (not one of the prompt patterns) until the timeout killed it
// was waiting for an answer: reported as a prompt.
func TestDiffTimedOutQuestionIsAPrompt(t *testing.T) {
	p := compareRuns(
		adaptersProbe("fake deploy"),
		probeRun{lines: []string{"Deploying."}},
		probeRun{ExitCode: -1, TimedOut: true, lines: []string{"Deploying.", "Which deployment should receive this?"}},
	)
	assert.Equal(t, []string{"exit_code", "timed_out", "output", "prompt"}, p.Changes)
	assert.Equal(t, []string{"Which deployment should receive this?"}, p.Prompts)

	// Timing out on both sides is not a new prompt.
	p = compareRuns(adaptersProbe("fake deploy"),
		probeRun{ExitCode: -1, TimedOut: true, lines: []string{"Name:"}},
		probeRun{ExitCode: -1, TimedOut: true, lines: []string{"Name:"}})
	assert.False(t, p.Changed)
}

// TestDiffExitCodeChange: the same output with a different exit code.
func TestDiffExitCodeChange(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-exit")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--json")
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	p := findProbe(t, diffJSON(t, out), "fake deploy --help")
	assert.Equal(t, []string{"exit_code"}, p.Changes)
	assert.Equal(t, 0, p.Base.ExitCode)
	assert.Equal(t, 3, p.Head.ExitCode)
}

// TestDiffTimeoutKillsProcessGroup: a probe that hangs is killed at the
// timeout together with the child it started, and reported as timed out.
func TestDiffTimeoutKillsProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-hang")
	start := time.Now()
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--timeout", "1s", "--json")
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	assert.Less(t, time.Since(start), 30*time.Second, "the hanging probe must not run to its own end")
	p := findProbe(t, diffJSON(t, out), "fake deploy --help")
	assert.True(t, p.Head.TimedOut)
	assert.Equal(t, -1, p.Head.ExitCode)
	assert.Contains(t, p.Changes, "timed_out")

	raw, err := os.ReadFile(filepath.Join(r.dir, "hang.pid"))
	require.NoError(t, err, "the hanging probe wrote its child's pid")
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return !processAlive(pid) }, 3*time.Second, 20*time.Millisecond,
		"the probe's child %d survived the timeout", pid)
}

// processAlive reports whether pid is a live (not zombie) process.
func processAlive(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// pid (comm) S …: the state follows the last ')'.
	s := string(stat)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] != 'Z'
}

// TestDiffProbeEnvironmentIsScrubbed: a probe that prints its environment
// shows none of the runner's variables (deploy-target, credentials, CI),
// only the fixed list, with HOME a fresh directory.
func TestDiffProbeEnvironmentIsScrubbed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	t.Setenv("FAKE_DEPLOY_KEY", "deploy-key-value")
	t.Setenv("FAKE_TARGET", "prod")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret-value")
	t.Setenv("GITHUB_TOKEN", "github-token-value")
	t.Setenv("CI", "true")
	dir := t.TempDir()
	installFake(t, dir, "fake-1.0.0")
	exe := filepath.Join(dir, "tools", "fake", "bin", "fake")
	deployVar := func(name string) bool { return strings.HasPrefix(name, "FAKE_") }
	run, err := runProbe(context.Background(), dir, exe, []string{"fake", "env"}, 10*time.Second, defaultProbeIdle, deployVar, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	require.Equal(t, 0, run.ExitCode)
	got := strings.Join(run.lines, "\n")
	for _, leaked := range []string{"FAKE_", "AWS_", "GITHUB_", "CI=", "deploy-key-value", "aws-secret-value", "github-token-value"} {
		assert.NotContains(t, got, leaked)
	}
	assert.Contains(t, run.lines, "HOME=<home>")
	assert.Contains(t, run.lines, "TMPDIR=<home>/tmp")
	assert.Contains(t, run.lines, "LANG=C")
	// The fixed list, written out (not read back from probeEnv), plus what
	// the shell adds.
	allowed := map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}
	for _, n := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR", "LANG", "LC_ALL", "TERM", "NO_COLOR"} {
		allowed[n] = true
	}
	for _, l := range run.lines {
		name, _, _ := strings.Cut(l, "=")
		assert.True(t, allowed[name], "unexpected variable %s in the probe's environment", name)
	}

	// A deploy_vars glob that matches a variable of the fixed list drops it too.
	env := probeEnv("/h", "/bin", func(n string) bool { return n == "HOME" || n == "PATH" })
	assert.NotContains(t, envNames(env), "HOME")
	assert.NotContains(t, envNames(env), "PATH")
}

// TestDiffMissingInstallFailsClosed: no tool in the base checkout (or in
// the head) is an error before anything runs, never a pass.
func TestDiffMissingInstallFailsClosed(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, r.dir, "fake-1.0.0")
	code, _, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "tools.fake: the base install: the install root tools/fake is not a directory")

	r2, base2 := diffRepo(t, diffPolicy)
	installFake(t, base2, "fake-1.0.0")
	code, _, errOut = referee(t, nil, "diff", "--dir", r2.dir, "--base", "main", "--base-dir", base2)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "tools.fake: the head install")

	// An install root without the command is missing too.
	require.NoError(t, os.MkdirAll(filepath.Join(r2.dir, "tools", "fake", "lib"), 0o755))
	code, _, errOut = referee(t, nil, "diff", "--dir", r2.dir, "--base", "main", "--base-dir", base2)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "no executable tools/fake/bin/fake or tools/fake/fake")

	code, _, errOut = referee(t, nil, "diff", "--dir", r2.dir, "--base", "main")
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "--base-dir is required")
}

// TestDiffBaseDirMustBeTheBase: a --base-dir that is the head itself, or a
// checkout of another commit, is an error: it would compare the wrong
// installs and could pass for the wrong reason.
func TestDiffBaseDirMustBeTheBase(t *testing.T) {
	r, _ := diffRepo(t, diffPolicy)
	installFake(t, r.dir, "fake-1.0.0")
	code, _, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", r.dir)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "is the head's own checkout")

	other := filepath.Join(t.TempDir(), "other")
	r.git("worktree", "add", "-q", "--detach", other, "bump")
	installFake(t, other, "fake-1.0.0")
	code, _, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", other)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "not the merge base")

	notGit := t.TempDir()
	code, _, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", notGit)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "is not a git checkout")
}

// TestDiffNoToolsExitsZero: without tools: on the base ref there is nothing
// to compare, and no --base-dir is needed.
func TestDiffNoToolsExitsZero(t *testing.T) {
	for _, policy := range []string{"", "human: [ci/**]\n"} {
		r, _ := diffRepo(t, policy)
		code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main")
		require.Equal(t, exitOK, code, "policy %q: stdout=%s stderr=%s", policy, out, errOut)
		assert.Contains(t, out, "diff: no tools: configured")
	}
}

// TestDiffPolicyComesFromTheBase: tools: added on the head is not used.
func TestDiffPolicyComesFromTheBase(t *testing.T) {
	r, _ := diffRepo(t, "")
	r.commit("add tools on the head", map[string]string{".referee.yml": diffPolicy})
	code, out, _ := referee(t, nil, "diff", "--dir", r.dir, "--base", "main")
	require.Equal(t, exitOK, code)
	assert.Contains(t, out, "no tools: configured (policy: none (.referee.yml not on the base ref))")
}

func TestNormalizeOutput(t *testing.T) {
	raw := "\x1b[32mfake\x1b[0m v2.3.4-beta.1 ready\r\n" +
		"building 10%\rbuilding 100%\n" +
		"at 2026-11-20T10:11:12.345Z (took 1.25s, 300ms) id 0123456789abcdef0123\n" +
		"cache /tmp/fake-abc/x.json and /home/u/repo/src\n\n\n"
	got := normalizeOutput([]byte(raw), []pathPlaceholder{{"/home/u/repo", "<checkout>"}})
	assert.Equal(t, []string{
		"fake <version> ready",
		"building 100%",
		"at <time> (took <duration>, <duration>) id <hex>",
		"cache <tmp> and <checkout>/src",
	}, got)
}

func TestLineDiffAndPrompts(t *testing.T) {
	added, removed := lineDiff([]string{"a", "b", "b", "c"}, []string{"c", "b", "a", "d"})
	assert.Equal(t, []string{"d"}, added)
	assert.Equal(t, []string{"b"}, removed)

	for _, l := range []string{"Continue? [y/N]", "Overwrite (yes/no)", "? Are you sure you want to deploy", "Do you want to continue", "Press Enter to open the browser"} {
		assert.True(t, isPrompt(l), l)
	}
	for _, l := range []string{"  --yes  skip the confirmation", "Usage: fake deploy", "Did you know?"} {
		assert.False(t, isPrompt(l), l)
	}
	assert.Equal(t, []string{"Continue? [y/N]"}, newPrompts([]string{"? Pick one"}, []string{"? Pick one", "Continue? [y/N]"}))
}

func adaptersProbe(text string) adapters.Probe {
	return adapters.Probe{Text: text, Argv: strings.Fields(text)}
}

// TestDiffProbeThatCannotRunIsAnError: a tool whose interpreter is missing
// exits 127 on both sides (env cannot find it). Both sides "exit 127 with
// the same output" must not read as unchanged: it is an error (exit 2)
// that says the base install cannot run the tool. A head-only 127 (a
// native binary an install script did not download) and a #! that cannot
// be executed at all are errors too.
func TestDiffProbeThatCannotRunIsAnError(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-nointerp")
	installFake(t, r.dir, "fake-nointerp")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitError, code, "stdout=%s stderr=%s", out, errOut)
	assert.Contains(t, errOut, "tools.fake: the base install cannot run the tool, so there is nothing to compare")
	assert.Contains(t, errOut, "fake --version could not run (exit 127: a program it needs is not found")
	assert.NotContains(t, out, "unchanged")

	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-127")
	code, out, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitError, code, "stdout=%s stderr=%s", out, errOut)
	assert.Contains(t, errOut, "tools.fake: head install: fake --version could not run (exit 127")
	assert.Contains(t, errOut, "fake: native binary not found at <checkout>/tools/fake/native/fake")

	// A #! naming an interpreter path that does not exist: the exec fails.
	bin := filepath.Join(r.dir, "tools", "fake", "bin", "fake")
	require.NoError(t, os.WriteFile(bin, []byte("#!/nonexistent/referee-test-interp\n"), 0o755))
	code, _, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "tools.fake: head install: start fake --version")

	// 126: found but not executable (a #! naming a directory).
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nexec \"$PWD\"\n"), 0o755))
	code, _, errOut = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "could not run (exit 126: a program it needs is not executable")
}

// TestDiffSlowStartIsNotWaiting: the head's deploy prints nothing for 4s
// (longer than the default 3s idle window) and then the same output as the
// base. The window starts only at the first byte, so it is not waiting for
// input, and the diff is unchanged (exit 0).
func TestDiffSlowStartIsNotWaiting(t *testing.T) {
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-slowstart")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--json")
	require.Equal(t, exitOK, code, "stdout=%s stderr=%s", out, errOut)
	rep := diffJSON(t, out)
	assert.Equal(t, int64(3000), rep.IdleMs, "the default idle window")
	p := findProbe(t, rep, "fake deploy --help")
	assert.False(t, p.Head.WaitingForInput)
	assert.False(t, p.Head.TimedOut)
	assert.Equal(t, 0, p.Head.ExitCode)
	assert.GreaterOrEqual(t, p.Head.DurationMs, int64(4000))
	assert.False(t, p.Changed)
}

// TestProbeSilentUntilTimeoutIsWaiting: a probe that reads stdin without
// printing anything is not killed at the idle window (it never printed a
// first byte), but at the timeout it counts as waiting for input, with
// the placeholder prompt.
func TestProbeSilentUntilTimeoutIsWaiting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	dir := t.TempDir()
	installFake(t, dir, "fake-silent")
	exe := filepath.Join(dir, "tools", "fake", "bin", "fake")
	run, err := runProbe(context.Background(), dir, exe, []string{"fake", "deploy"}, 1500*time.Millisecond, 200*time.Millisecond,
		func(string) bool { return false }, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	assert.True(t, run.TimedOut)
	assert.True(t, run.WaitingForInput)
	assert.Equal(t, noOutputPrompt, run.Prompt)
	assert.GreaterOrEqual(t, run.DurationMs, int64(1500), "not killed at the idle window")
}

// TestDiffLeftRunningIsAChange: the head prints the same and exits 0 but
// leaves (sleep 20) running, holding its output: that is a change
// (left_running), and the process is killed.
func TestDiffLeftRunningIsAChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	r, base := diffRepo(t, diffPolicy)
	installFake(t, base, "fake-1.0.0")
	installFake(t, r.dir, "fake-leftrunning")
	code, out, errOut := referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base, "--json")
	require.Equal(t, exitSecondOpinion, code, "stdout=%s stderr=%s", out, errOut)
	p := findProbe(t, diffJSON(t, out), "fake deploy --help")
	assert.Equal(t, []string{"left_running"}, p.Changes)
	assert.True(t, p.Head.LeftRunning)
	assert.False(t, p.Base.LeftRunning)
	assert.Equal(t, 0, p.Head.ExitCode)

	raw, err := os.ReadFile(filepath.Join(r.dir, "hang.pid"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return !processAlive(pid) }, 3*time.Second, 20*time.Millisecond,
		"the process the probe left running (%d) survived", pid)

	code, out, _ = referee(t, nil, "diff", "--dir", r.dir, "--base", "main", "--base-dir", base)
	require.Equal(t, exitSecondOpinion, code)
	assert.Contains(t, out, "[fake] fake deploy --help: changed (left_running)")
	assert.Contains(t, out, "base exit 0, head exit 0, left a process running")
}

// TestDiffIdleFlagMustBePositive: --idle 0 is a usage error.
func TestDiffIdleFlagMustBePositive(t *testing.T) {
	code, _, errOut := referee(t, nil, "diff", "--base", "main", "--idle", "0s")
	require.Equal(t, exitError, code)
	assert.Contains(t, errOut, "--idle must be positive")
}

// TestIdleKillStaleCallbackDoesNotKill: the race a timer Reset cannot
// close. The window ran out and its callback started, but before it took
// the lock the probe wrote again. The callback carries the generation it
// was scheduled for; the write bumped the generation, so the stale
// callback does nothing. A callback for the current generation kills.
func TestIdleKillStaleCallbackDoesNotKill(t *testing.T) {
	var kills []int
	k := &idleKill{kill: func(pgid int) error { kills = append(kills, pgid); return nil }}
	k.reset() // a write before arm: the window starts at arm
	k.arm(42, time.Hour)
	k.mu.Lock()
	scheduled := k.gen
	k.mu.Unlock()
	require.Equal(t, uint64(1), scheduled)

	k.reset() // the write that lands between the fire and the callback's lock
	k.fire(scheduled)
	assert.Empty(t, kills, "a stale callback must not kill")
	k.mu.Lock()
	fired, current := k.fired, k.gen
	k.mu.Unlock()
	assert.False(t, fired)

	k.fire(current)
	assert.Equal(t, []int{42}, kills)
	assert.True(t, k.stop(), "stop reports the idle kill")
	k.fire(current)
	assert.Equal(t, []int{42}, kills, "it kills once")
}

// TestIdleKillWindowStartsAtFirstWrite: without a write the timer never
// runs; after one it fires once the window passes; after stop it never
// does.
func TestIdleKillWindowStartsAtFirstWrite(t *testing.T) {
	killed := make(chan int, 4)
	newKill := func() *idleKill {
		return &idleKill{kill: func(pgid int) error { killed <- pgid; return nil }}
	}
	silent := newKill()
	silent.arm(1, 20*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.False(t, silent.stop(), "no write, no idle kill")

	wrote := newKill()
	wrote.arm(2, 20*time.Millisecond)
	wrote.reset()
	select {
	case pgid := <-killed:
		assert.Equal(t, 2, pgid)
	case <-time.After(5 * time.Second):
		t.Fatal("the idle window did not fire after a write")
	}
	assert.True(t, wrote.stop())

	stopped := newKill()
	stopped.arm(3, 20*time.Millisecond)
	stopped.reset()
	assert.False(t, stopped.stop())
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, killed)
}

// probeScript installs script as the fake tool in a fresh checkout and
// returns the checkout and the tool's path.
func probeScript(t *testing.T, script string) (dir, exe string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	dir = t.TempDir()
	bin := filepath.Join(dir, "tools", "fake", "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	exe = filepath.Join(bin, "fake")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"+script), 0o755))
	return dir, exe
}

// assertLeftChildKilled: the process a probe left behind (its pid in
// hang.pid) is gone once the run returns.
func assertLeftChildKilled(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hang.pid"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return !processAlive(pid) }, 3*time.Second, 20*time.Millisecond,
		"the process the probe left running (%d) survived", pid)
}

// TestProbeLeftRunningAfterNonZeroExit: a probe that exits non-zero and
// leaves a process holding its output left it running, as one that exits 0
// does.
func TestProbeLeftRunningAfterNonZeroExit(t *testing.T) {
	dir, exe := probeScript(t, "echo usage\n(sleep 20) &\necho $! >\"$PWD/hang.pid\"\nexit 1\n")
	run, err := runProbe(context.Background(), dir, exe, []string{"fake"}, 20*time.Second, 10*time.Second,
		func(string) bool { return false }, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	assert.Equal(t, 1, run.ExitCode)
	assert.True(t, run.LeftRunning, "exit 1 with a process holding the output")
	assert.False(t, run.TimedOut)
	assert.False(t, run.WaitingForInput)
	assertLeftChildKilled(t, dir)
}

// TestProbeLeftRunningAfterIdleWindow: a probe that prints, exits 0 and
// leaves a process holding its output left it running even when the idle
// window runs out after the exit: the window watches only a running tool.
func TestProbeLeftRunningAfterIdleWindow(t *testing.T) {
	dir, exe := probeScript(t, "echo usage\n(sleep 20) &\necho $! >\"$PWD/hang.pid\"\nexit 0\n")
	run, err := runProbe(context.Background(), dir, exe, []string{"fake"}, 20*time.Second, 300*time.Millisecond,
		func(string) bool { return false }, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	assert.Equal(t, 0, run.ExitCode)
	assert.True(t, run.LeftRunning, "the idle window must not hide the process left running")
	assert.False(t, run.WaitingForInput)
	assert.False(t, run.TimedOut)
	assertLeftChildKilled(t, dir)
}

// TestProbeExitBeforeDeadlineIsNotTimedOut: a probe that exits 0 before
// the timeout, leaving a process holding its output past the deadline,
// exited (left running), it did not time out.
func TestProbeExitBeforeDeadlineIsNotTimedOut(t *testing.T) {
	dir, exe := probeScript(t, "echo usage\n(sleep 20) &\necho $! >\"$PWD/hang.pid\"\nsleep 0.3\nexit 0\n")
	run, err := runProbe(context.Background(), dir, exe, []string{"fake"}, 1*time.Second, 10*time.Second,
		func(string) bool { return false }, withRealPath(dir, "<checkout>"))
	require.NoError(t, err)
	assert.Equal(t, 0, run.ExitCode)
	assert.False(t, run.TimedOut, "it exited on its own before the deadline")
	assert.True(t, run.LeftRunning)
	assertLeftChildKilled(t, dir)
}

// TestResolveExecutableKeepsTheStatError: an install root or a command
// that cannot be read (here a symlink loop) is reported with its cause,
// not as a missing install.
func TestResolveExecutableKeepsTheStatError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("referee diff runs on Linux and macOS")
	}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tools"), 0o755))
	require.NoError(t, os.Symlink("fake", filepath.Join(dir, "tools", "fake")))
	_, _, err := resolveExecutable(dir, "tools/fake", "fake")
	require.Error(t, err)
	assert.ErrorIs(t, err, syscall.ELOOP)
	assert.NotContains(t, err.Error(), "install the dependencies")

	dir = t.TempDir()
	bin := filepath.Join(dir, "node_modules", ".bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules", "fake"), 0o755))
	require.NoError(t, os.Symlink("fake", filepath.Join(bin, "fake")))
	_, _, err = resolveExecutable(dir, "node_modules/fake", "fake")
	require.Error(t, err)
	assert.ErrorIs(t, err, syscall.ELOOP)
	assert.NotContains(t, err.Error(), "no executable")

	// Not there at all is still a missing install.
	_, _, err = resolveExecutable(t.TempDir(), "node_modules/fake", "fake")
	assert.ErrorContains(t, err, "install the dependencies there first")
}

// TestDiffLongWaitingPromptIsListedOnce: a waiting question longer than
// the line bound is one prompt, not the raw line plus its bounded copy.
func TestDiffLongWaitingPromptIsListedOnce(t *testing.T) {
	q := "Deploy " + strings.Repeat("x", 230) + " to production? [y/N]"
	head := probeRun{ExitCode: -1, WaitingForInput: true, Prompt: lastPromptLine([]string{"Usage", q}), lines: []string{"Usage", q}}
	p := compareRuns(adaptersProbe("fake deploy"), probeRun{lines: []string{"Usage"}}, head)
	assert.Len(t, p.Prompts, 1, "%q", p.Prompts)
	assert.Contains(t, p.Changes, "prompt")
}
