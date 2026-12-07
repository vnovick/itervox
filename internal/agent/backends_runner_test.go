//go:build unix

package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fake-CLI end-to-end tests for the OpenCode, Cursor, omp and custom runners.
// No real agent CLI runs: each fake is a shell script that records its
// argv, environment and prompt and prints a scripted event stream.

// fakeBackendCLI is a fake agent CLI and where it records what it got.
type fakeBackendCLI struct {
	exe, out string
}

func (f fakeBackendCLI) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.out, name))
	require.NoError(t, err, "the fake CLI recorded no %s", name)
	return string(data)
}

// argv is the recorded argv, one argument per element.
func (f fakeBackendCLI) argv(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(f.read(t, "argv"), "\n"), "\n")
}

// writeFakeBackendCLI writes a fake CLI that records its argv, environment
// and prompt (its last argument when promptArg, else its stdin), prints
// stream to stdout, and exits with exit.
func writeFakeBackendCLI(t *testing.T, stream string, exit int, promptArg bool) fakeBackendCLI {
	t.Helper()
	dir, out := t.TempDir(), t.TempDir()
	streamFile := filepath.Join(dir, "stream.jsonl")
	require.NoError(t, os.WriteFile(streamFile, []byte(stream), 0o644))
	readPrompt := "cat > " + ShellQuote(filepath.Join(out, "prompt"))
	if promptArg {
		readPrompt = `for a in "$@"; do last=$a; done; printf %s "$last" > ` + ShellQuote(filepath.Join(out, "prompt"))
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\nenv > %s\n%s\ncat %s\nexit %d\n",
		ShellQuote(filepath.Join(out, "argv")), ShellQuote(filepath.Join(out, "env")), readPrompt, ShellQuote(streamFile), exit)
	exe := filepath.Join(dir, "fake-cli")
	require.NoError(t, os.WriteFile(exe, []byte(script), 0o755))
	return fakeBackendCLI{exe: exe, out: out}
}

// backendScenario is one scripted turn of one backend.
type backendScenario struct {
	stream string
	exit   int
	check  func(t *testing.T, res TurnResult, err error)
}

// backendRunnerCase is one backend with its scenarios.
type backendRunnerCase struct {
	name      string
	runner    func() Runner
	promptArg bool
	// resumeCheck asserts how a continuation passed the session id.
	resumeCheck func(t *testing.T, f fakeBackendCLI)
	scenarios   map[string]backendScenario
}

func assertSucceeded(t *testing.T, res TurnResult, err error) {
	t.Helper()
	require.NoError(t, err)
	assert.False(t, res.Failed, res.FailureText)
}

func assertFailedWith(text string) func(t *testing.T, res TurnResult, err error) {
	return func(t *testing.T, res TurnResult, err error) {
		t.Helper()
		require.NoError(t, err, "a failed turn is a result, not a runner error")
		assert.True(t, res.Failed)
		assert.Contains(t, res.FailureText, text)
	}
}

func assertQuotaLimited(t *testing.T, res TurnResult, err error) {
	t.Helper()
	require.NoError(t, err)
	assert.True(t, res.Failed)
	require.NotNil(t, res.LastLimit, "the limit must reach TurnResult.LastLimit")
	assert.True(t, res.LastLimit.Terminal(), "a usage limit is a quota (terminal) signal")
}

func assertInputRequired(t *testing.T, res TurnResult, err error) {
	t.Helper()
	require.NoError(t, err)
	assert.False(t, res.Failed)
	assert.True(t, res.InputRequired)
}

func backendRunnerCases() []backendRunnerCase {
	const usageLimit = "You've hit your usage limit. Try again later."
	return []backendRunnerCase{
		{
			name: "opencode", runner: func() Runner { return NewOpenCodeRunner() },
			resumeCheck: func(t *testing.T, f fakeBackendCLI) {
				assert.Equal(t, []string{"run", "--format", "json", "--session", "ses_prev", "--auto"}, f.argv(t))
			},
			scenarios: map[string]backendScenario{
				"success": {stream: `{"type":"step_start","sessionID":"ses_1"}
{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"all done"}}
{"type":"step_finish","sessionID":"ses_1","part":{"type":"step-finish","cost":0.5,"tokens":{"input":10,"output":5,"cache":{"read":2}}}}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertSucceeded(t, res, err)
					assert.Equal(t, "ses_1", res.SessionID)
					assert.Equal(t, "all done", res.LastText)
					assert.Equal(t, 15, res.TotalTokens)
					require.NotNil(t, res.CostUSD)
					assert.InDelta(t, 0.5, *res.CostUSD, 1e-9)
				}},
				"question": {stream: `{"type":"step_start","sessionID":"ses_1"}
{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"Which port?\n` + `<!-- itervox:needs-input -->"}}
`, check: assertInputRequired},
				"failure": {stream: `{"type":"error","sessionID":"ses_1","error":{"type":"unknown","message":"provider exploded"}}
`, exit: 1, check: assertFailedWith("provider exploded")},
				"rate_limit": {stream: `{"type":"error","sessionID":"ses_1","error":{"name":"APIError","data":{"message":"` + usageLimit + `","statusCode":429}}}
`, exit: 1, check: assertQuotaLimited},
			},
		},
		{
			name: "cursor", runner: func() Runner { return NewCursorRunner() }, promptArg: true,
			resumeCheck: func(t *testing.T, f fakeBackendCLI) {
				assert.Equal(t, []string{"-p", "--output-format", "stream-json", "--resume", "ses_prev", "--force", "--trust", "--", "fix it"}, f.argv(t))
			},
			scenarios: map[string]backendScenario{
				"success": {stream: `{"type":"system","subtype":"init","session_id":"cur-1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"all done"}]},"session_id":"cur-1"}
{"type":"result","subtype":"success","is_error":false,"result":"all done","session_id":"cur-1"}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertSucceeded(t, res, err)
					assert.Equal(t, "cur-1", res.SessionID)
					assert.Equal(t, "all done", res.ResultText)
				}},
				"question": {stream: `{"type":"system","subtype":"init","session_id":"cur-1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Which port?\n` + `<!-- itervox:needs-input -->"}]},"session_id":"cur-1"}
{"type":"result","subtype":"success","is_error":false,"result":"Which port?","session_id":"cur-1"}
`, check: assertInputRequired},
				"failure": {stream: `{"type":"result","subtype":"error","is_error":true,"result":"workspace is not trusted","session_id":"cur-1"}
`, exit: 1, check: assertFailedWith("workspace is not trusted")},
				"rate_limit": {stream: `{"type":"result","subtype":"error","is_error":true,"result":"` + usageLimit + `","session_id":"cur-1"}
`, exit: 1, check: assertQuotaLimited},
			},
		},
		{
			name: "omp", runner: func() Runner { return NewOMPRunner() },
			resumeCheck: func(t *testing.T, f fakeBackendCLI) {
				assert.Equal(t, []string{"-p", "--mode", "json", "--no-title", "--session-id", "ses_prev", "--approval-mode", "yolo"}, f.argv(t))
			},
			scenarios: map[string]backendScenario{
				"success": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"all done"}],"usage":{"input":10,"output":5,"cacheRead":2,"cost":{"total":0.5}},"stopReason":"stop"}}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertSucceeded(t, res, err)
					assert.Equal(t, "omp-1", res.SessionID)
					assert.Equal(t, "all done", res.LastText)
					assert.Equal(t, "all done", res.ResultText)
					assert.Equal(t, 15, res.TotalTokens)
					require.NotNil(t, res.CostUSD)
					assert.InDelta(t, 0.5, *res.CostUSD, 1e-9)
				}},
				"question": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Which port?\n` + `<!-- itervox:needs-input -->"}],"stopReason":"stop"}}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, check: assertInputRequired},
				"failure": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"provider exploded"}}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, exit: 1, check: assertFailedWith("provider exploded")},
				"failure_without_end": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"provider exploded"}}
`, exit: 1, check: assertFailedWith("provider exploded")},
				"rate_limit": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"` + usageLimit + `","errorStatus":429}}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, exit: 1, check: assertQuotaLimited},
				"rate_limit_without_end": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"` + usageLimit + `","errorStatus":429}}
`, exit: 1, check: assertQuotaLimited},
				"cost_cap": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"notice","level":"error","message":"Session spend $1.02 reached the $1.00 cap","source":"cost-gate"}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, exit: 3, check: func(t *testing.T, res TurnResult, err error) {
					assertFailedWith("reached the $1.00 cap")(t, res, err)
					assert.Nil(t, res.LastLimit, "the operator's own cap is not a vendor limit")
				}},
				"retried_error_recovers": {stream: `{"type":"session","version":3,"id":"omp-1"}
{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"overloaded"}}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":10,"errorMessage":"overloaded"}
{"type":"agent_end","messages":[],"isTerminal":false,"yielded":false}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"recovered"}],"stopReason":"stop"}}
{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertSucceeded(t, res, err)
					assert.Equal(t, "recovered", res.ResultText)
				}},
			},
		},
		{
			name: "custom", runner: func() Runner { return NewCustomRunner() },
			resumeCheck: func(t *testing.T, f fakeBackendCLI) {
				env := f.read(t, "env")
				assert.Contains(t, env, "ITERVOX_SESSION_ID=ses_prev\n")
				assert.Contains(t, env, "ITERVOX_AGENT_PROTOCOL=1\n")
				assert.Contains(t, env, "ITERVOX_PERMISSION_MODE=bypass\n")
			},
			scenarios: map[string]backendScenario{
				"success": {stream: `{"type":"session","session_id":"cus-1"}
{"type":"text","text":"all done"}
{"type":"usage","input_tokens":10,"output_tokens":5,"cost_usd":0.5}
{"type":"done","result":"summary"}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertSucceeded(t, res, err)
					assert.Equal(t, "cus-1", res.SessionID)
					assert.Equal(t, "summary", res.ResultText)
					require.NotNil(t, res.CostUSD)
					assert.InDelta(t, 0.5, *res.CostUSD, 1e-9)
				}},
				"question": {stream: `{"type":"session","session_id":"cus-1"}
{"type":"input_required","question":"Which port?"}
{"type":"done"}
`, check: func(t *testing.T, res TurnResult, err error) {
					assertInputRequired(t, res, err)
					assert.Equal(t, "Which port?", res.LastText, "the question is the input-required context")
				}},
				"failure": {stream: `{"type":"failed","reason":"wrapper gave up"}
`, exit: 1, check: assertFailedWith("wrapper gave up")},
				"rate_limit": {stream: `{"type":"rate_limit","kind":"quota","message":"monthly cap reached"}
{"type":"failed","reason":"monthly cap reached"}
`, exit: 1, check: assertQuotaLimited},
				"exit_75": {stream: `{"type":"text","text":"stopping"}
`, exit: 75, check: assertQuotaLimited},
			},
		},
	}
}

// TestBackendRunnersFakeCLIScenarios runs every scenario of every new
// backend through its runner, on the direct path and the login-shell path:
// success, a question, a failure and a rate limit, with the prompt reaching
// the CLI (stdin, or the last argument for Cursor).
func TestBackendRunnersFakeCLIScenarios(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no real login profile runs
	for _, bc := range backendRunnerCases() {
		for name, sc := range bc.scenarios {
			for _, path := range []string{"direct", "login_shell"} {
				t.Run(bc.name+"/"+name+"/"+path, func(t *testing.T) {
					f := writeFakeBackendCLI(t, sc.stream, sc.exit, bc.promptArg)
					command := f.exe
					if path == "login_shell" {
						t.Setenv("SHELL", "/bin/sh")
						command = "ITERVOX_TEST=1 " + f.exe
					}
					res, err := bc.runner().RunTurn(context.Background(), slog.Default(), nil, nil,
						"fix it", t.TempDir(), command, "", "", 10000, 30000, PermissionBypass)
					sc.check(t, res, err)
					assert.Equal(t, "fix it", f.read(t, "prompt"), "the prompt must reach the CLI")
					assert.Contains(t, f.read(t, "env"), "ITERVOX_AGENT=1\n")
				})
			}
		}
	}
}

// TestBackendRunnersResumeWithSessionID: a continuation passes the stored
// session id the way each CLI resumes (OpenCode --session, Cursor --resume,
// omp --session-id, custom ITERVOX_SESSION_ID), and the result keeps that id when the stream
// does not repeat it.
func TestBackendRunnersResumeWithSessionID(t *testing.T) {
	for _, bc := range backendRunnerCases() {
		t.Run(bc.name, func(t *testing.T) {
			f := writeFakeBackendCLI(t, "", 0, bc.promptArg)
			sid := "ses_prev"
			res, err := bc.runner().RunTurn(context.Background(), slog.Default(), nil, &sid,
				"fix it", t.TempDir(), f.exe, "", "", 10000, 30000, PermissionBypass)
			assertSucceeded(t, res, err)
			bc.resumeCheck(t, f)
			assert.Equal(t, "ses_prev", res.SessionID)
		})
	}
}

// TestOpenCodeCommandFlagsBelongToRun: flags in the configured command are
// `opencode run` flags — "run" goes right after the program on both paths,
// and sandbox mode drops --auto.
func TestOpenCodeCommandFlagsBelongToRun(t *testing.T) {
	assert.Equal(t, "FOO=1 opencode run --model a/b --format json",
		openCodeTurn("FOO=1 opencode --model a/b", nil, PermissionSandbox, &openCodeStream{}).shellCmd(""))
	assert.Equal(t, "env -i opencode run --format json --auto",
		openCodeTurn("env -i opencode", nil, PermissionBypass, &openCodeStream{}).shellCmd(""))
	assert.Equal(t, "opencode run --format json --session 'a b' --auto",
		openCodeTurn("", ptr("a b"), PermissionBypass, &openCodeStream{}).shellCmd(""))

	f := writeFakeBackendCLI(t, "", 0, false)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("HOME", t.TempDir())
	_, err := NewOpenCodeRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"p", t.TempDir(), f.exe+" --model prov/m", "", "", 10000, 30000, PermissionSandbox)
	require.NoError(t, err)
	assert.Equal(t, []string{"run", "--model", "prov/m", "--format", "json"}, f.argv(t))
}

// TestOMPCommandFlags: flags in the configured command (--model) stay
// where the operator put them and the turn's own flags follow; sandbox
// mode is --approval-mode write.
func TestOMPCommandFlags(t *testing.T) {
	assert.Equal(t, "FOO=1 omp --model a/b -p --mode json --no-title --approval-mode write",
		ompTurn("FOO=1 omp --model a/b", nil, PermissionSandbox, &ompStream{}).shellCmd(""))
	assert.Equal(t, "omp -p --mode json --no-title --session-id 'a b' --approval-mode yolo",
		ompTurn("", ptr("a b"), PermissionBypass, &ompStream{}).shellCmd(""))

	f := writeFakeBackendCLI(t, "", 0, false)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("HOME", t.TempDir())
	_, err := NewOMPRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"p", t.TempDir(), f.exe+" --model @slow", "", "", 10000, 30000, PermissionSandbox)
	require.NoError(t, err)
	assert.Equal(t, []string{"--model", "@slow", "-p", "--mode", "json", "--no-title", "--approval-mode", "write"}, f.argv(t))
}

// TestCustomRunnerNeedsACommand: a custom backend with no command fails
// the turn before anything starts.
func TestCustomRunnerNeedsACommand(t *testing.T) {
	res, err := NewCustomRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"p", t.TempDir(), "  ", "", "", 1000, 1000, PermissionBypass)
	require.ErrorIs(t, err, errCustomNoCommand)
	assert.True(t, res.Failed)
}

// TestCustomRunnerSandboxModeReachesTheAgent: the profile's permission mode
// is the agent's ITERVOX_PERMISSION_MODE, and a fresh turn has no
// ITERVOX_SESSION_ID.
func TestCustomRunnerSandboxModeReachesTheAgent(t *testing.T) {
	f := writeFakeBackendCLI(t, `{"type":"done"}`+"\n", 0, false)
	_, err := NewCustomRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"p", t.TempDir(), f.exe, "", "", 10000, 30000, PermissionSandbox)
	require.NoError(t, err)
	env := f.read(t, "env")
	assert.Contains(t, env, "ITERVOX_PERMISSION_MODE=sandbox\n")
	assert.NotContains(t, env, "ITERVOX_SESSION_ID=")
}

// TestBackendCostIsCumulativePerSession: two turns of one session report
// the session's running cost, as Claude's total_cost_usd does (CORE-091).
func TestBackendCostIsCumulativePerSession(t *testing.T) {
	f := writeFakeBackendCLI(t, `{"type":"session","session_id":"s"}
{"type":"usage","cost_usd":0.25}
{"type":"done"}
`, 0, false)
	r := NewCustomRunner()
	var last float64
	for range 2 {
		res, err := r.RunTurn(context.Background(), slog.Default(), nil, nil,
			"p", t.TempDir(), f.exe, "", "", 10000, 30000, PermissionBypass)
		assertSucceeded(t, res, err)
		require.NotNil(t, res.CostUSD)
		last = *res.CostUSD
	}
	assert.InDelta(t, 0.5, last, 1e-9)
}

// TestOMPRunTurnCountsSubagentCost: an omp turn's TurnResult carries its
// subagents' spend (testdata/backends/omp.jsonl: 0.02 main agent + 0.036
// subagents) in the session's cumulative cost, and their tokens. No session
// file exists, so the stream's sum stands.
func TestOMPRunTurnCountsSubagentCost(t *testing.T) {
	ompIsolateEnv(t)
	data, err := os.ReadFile(filepath.Join("testdata", "backends", "omp.jsonl"))
	require.NoError(t, err)
	f := writeFakeBackendCLI(t, string(data), 0, false)
	r := NewOMPRunner()
	var res TurnResult
	for range 2 {
		res, err = r.RunTurn(context.Background(), slog.Default(), nil, nil,
			"p", t.TempDir(), f.exe, "", "", 10000, 30000, PermissionBypass)
		assertSucceeded(t, res, err)
	}
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 2*0.056, *res.CostUSD, 1e-9, "cumulative per session, each turn's subagents once")
	assert.Equal(t, 3300, res.InputTokens)
	assert.Equal(t, 160, res.OutputTokens)
}

// TestOMPRunTurnCountsSessionFileSpend: a local turn's spend is what omp
// recorded in the session tree when that is more than the stream's: the
// side call, the advisor and the background subagent's tokens are added,
// and nothing the stream already counted is added twice (0.062, not
// 0.056 + 0.062).
func TestOMPRunTurnCountsSessionFileSpend(t *testing.T) {
	home := ompIsolateEnv(t)
	writeOMPSessionTree(t, home)
	data, err := os.ReadFile(filepath.Join("testdata", "backends", "omp.jsonl"))
	require.NoError(t, err)
	f := writeFakeBackendCLI(t, string(data), 0, false)
	res, err := NewOMPRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"p", t.TempDir(), f.exe, "", "", 10000, 30000, PermissionBypass)
	assertSucceeded(t, res, err)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.062, *res.CostUSD, 1e-9)
	assert.Equal(t, 4800, res.InputTokens)
	assert.Equal(t, 290, res.OutputTokens)
	assert.Equal(t, 1600, res.CachedInputTokens)
	assert.Equal(t, 5090, res.TotalTokens)
}

// TestCursorShellPromptArgHasLeadingDash: a prompt that starts with "-"
// reaches the Cursor CLI as the operand after "--", on both paths.
func TestCursorShellPromptArgHasLeadingDash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/sh")
	for _, command := range []func(string) string{
		func(exe string) string { return exe },
		func(exe string) string { return "ITERVOX_TEST=1 " + exe },
	} {
		f := writeFakeBackendCLI(t, `{"type":"result","is_error":false,"result":"ok","session_id":"c"}`+"\n", 0, true)
		res, err := NewCursorRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
			"--help me", t.TempDir(), command(f.exe), "", "", 10000, 30000, PermissionBypass)
		assertSucceeded(t, res, err)
		argv := f.argv(t)
		assert.Equal(t, []string{"--", "--help me"}, argv[len(argv)-2:])
	}
}

// TestMultiRunnerRoutesNewBackends: a backend hint or the CLI's binary
// name routes to the right runner, and an unknown backend falls back to the
// default.
func TestMultiRunnerRoutesNewBackends(t *testing.T) {
	rec := map[string]*recordingRunner{}
	runners := map[string]Runner{}
	for _, b := range []string{"codex", "opencode", "cursor", "omp", "custom"} {
		rec[b] = &recordingRunner{}
		runners[b] = rec[b]
	}
	def := &recordingRunner{}
	m := NewMultiRunner(def, runners)
	cases := []struct{ command, want, gotCommand string }{
		{"opencode --model a/b", "opencode", "opencode --model a/b"},
		{"/usr/local/bin/cursor-agent", "cursor", "/usr/local/bin/cursor-agent"},
		{"omp --model anthropic/m", "omp", "omp --model anthropic/m"},
		{"@@itervox-backend=custom ./my-agent.sh --x", "custom", "./my-agent.sh --x"},
		{"@@itervox-backend=cursor agent", "cursor", "agent"},
		{"@@itervox-backend=nope ./x", "default", "./x"},
		{"claude", "default", "claude"},
	}
	for _, tc := range cases {
		_, _ = m.RunTurn(context.Background(), slog.Default(), nil, nil, "p", "", tc.command, "", "", 1, 1, PermissionBypass)
		got := "default"
		r := def
		for b, rr := range rec {
			if rr.command != "" {
				got, r = b, rr
			}
		}
		assert.Equal(t, tc.want, got, tc.command)
		assert.Equal(t, tc.gotCommand, r.command, tc.command)
		for _, rr := range rec {
			rr.command = ""
		}
		def.command = ""
	}
	assert.Len(t, BackendRunners(), 5, "every backend but claude has a runner")
}

type recordingRunner struct{ command string }

func (r *recordingRunner) RunTurn(_ context.Context, _ Logger, _ func(TurnResult), _ *string, _, _, command, _, _ string, _, _ int, _ PermissionMode) (TurnResult, error) {
	r.command = command
	return TurnResult{}, nil
}

func ptr(s string) *string { return &s }

// TestCustomExampleWrapperSpeaksProtocol runs the documented example
// wrapper (docs/examples/custom-agent.sh) through the custom runner with a
// stand-in tool: its events parse, a continuation keeps the session id, and
// a failing tool fails the turn.
func TestCustomExampleWrapperSpeaksProtocol(t *testing.T) {
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "docs", "examples", "custom-agent.sh"))
	require.NoError(t, err)
	t.Setenv("CUSTOM_AGENT_TOOL", "tr a-z A-Z")
	res, err := NewCustomRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"say \"hi\"\tthere\nline two", t.TempDir(), wrapper, "", "", 10000, 30000, PermissionBypass)
	assertSucceeded(t, res, err)
	assert.Equal(t, []string{"SAY \"HI\"\tTHERE", "LINE TWO"}, res.AllTextBlocks)
	assert.Equal(t, 1, res.ToolCalls)
	assert.NotEmpty(t, res.SessionID)

	sid := res.SessionID
	res, err = NewCustomRunner().RunTurn(context.Background(), slog.Default(), nil, &sid,
		"again", t.TempDir(), wrapper, "", "", 10000, 30000, PermissionBypass)
	assertSucceeded(t, res, err)
	assert.Equal(t, sid, res.SessionID, "a continuation keeps the session")

	t.Setenv("CUSTOM_AGENT_TOOL", "exit 3")
	res, err = NewCustomRunner().RunTurn(context.Background(), slog.Default(), nil, nil,
		"x", t.TempDir(), wrapper, "", "", 10000, 30000, PermissionBypass)
	require.NoError(t, err)
	assert.True(t, res.Failed)
	assert.Contains(t, res.FailureText, "exit 3 exited 3")
}

// TestListOMPModelsFromCLI: `omp models --json` rows become the model list
// by their provider/id selector, named by their name, sorted and
// de-duplicated; a missing or failing CLI, or output that is not the
// listing, gives none.
func TestListOMPModelsFromCLI(t *testing.T) {
	dir := t.TempDir()
	listing := `{"models":[{"provider":"openai","id":"gpt-5","selector":"openai/gpt-5","name":"GPT-5"},` +
		`{"provider":"anthropic","id":"m","selector":"anthropic/m","name":""},` +
		`{"provider":"x","id":"bad","selector":"no-slash"},` +
		`{"provider":"openai","id":"gpt-5","selector":"openai/gpt-5","name":"GPT-5"}]}`
	script := "#!/bin/sh\n[ \"$1 $2\" = 'models --json' ] || exit 2\ncat <<'EOF'\n" + listing + "\nEOF\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	assert.Equal(t, []ModelOption{
		{ID: "anthropic/m", Label: "anthropic/m"},
		{ID: "openai/gpt-5", Label: "GPT-5"},
	}, ListOMPModels())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "omp"), []byte("#!/bin/sh\necho 'not json'\n"), 0o755))
	assert.Nil(t, ListOMPModels())
	// A failing CLI: a valid listing on stdout, then a nonzero exit.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "omp"), []byte("#!/bin/sh\ncat <<'EOF'\n"+listing+"\nEOF\nexit 1\n"), 0o755))
	assert.Nil(t, ListOMPModels(), "a CLI that exits nonzero publishes nothing")
	t.Setenv("PATH", t.TempDir())
	assert.Nil(t, ListOMPModels())
}

// TestListOpenCodeModelsFromCLI: `opencode models` output (provider/model
// per line) becomes the model list, sorted and de-duplicated; a missing or
// failing CLI gives none.
func TestListOpenCodeModelsFromCLI(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = models ] || exit 2\nprintf 'openai/gpt-5\\nanthropic/claude-sonnet-4-5\\n\\nWarning: banner line\\nopenai/gpt-5\\n'\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	assert.Equal(t, []ModelOption{
		{ID: "anthropic/claude-sonnet-4-5", Label: "anthropic/claude-sonnet-4-5"},
		{ID: "openai/gpt-5", Label: "openai/gpt-5"},
	}, ListOpenCodeModels())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode"), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	assert.Nil(t, ListOpenCodeModels())
	t.Setenv("PATH", t.TempDir())
	assert.Nil(t, ListOpenCodeModels())
}
