package agent_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vnovick/itervox/internal/agent"
)

// writeBackendProbe writes a fake agent CLI for the SSH tests: it records
// its working directory, environment, argv and prompt (its last argument
// when promptArg, else its stdin) into outDir and prints stream.
func writeBackendProbe(t *testing.T, dir, outDir, stream string, promptArg bool) string {
	t.Helper()
	exe := filepath.Join(dir, "backend-probe")
	readPrompt := fmt.Sprintf("cat > %s/prompt", outDir)
	if promptArg {
		readPrompt = fmt.Sprintf(`for a in "$@"; do last=$a; done; printf %%s "$last" > %s/prompt`, outDir)
	}
	script := fmt.Sprintf("#!/bin/sh\npwd -P > %[1]s/pwd\nenv > %[1]s/env\nprintf '%%s\\n' \"$@\" > %[1]s/argv\n%[2]s\ncat <<'EOF'\n%[3]s\nEOF\n",
		outDir, readPrompt, stream)
	require.NoError(t, os.WriteFile(exe, []byte(script), 0o755))
	return exe
}

// TestBackendRunnersSSHLaunchPath: an OpenCode, Cursor, omp or custom turn on an
// SSH worker runs through the same remote wrapper as claude/codex: in the
// workspace, with the ITERVOX_AGENT marker (and the custom protocol's
// variables) exported, the prompt delivered (stdin, or Cursor's last
// argument), and a continuation's session id passed.
func TestBackendRunnersSSHLaunchPath(t *testing.T) {
	cases := []struct {
		name      string
		runner    agent.Runner
		promptArg bool
		stream    string
		wantArgv  []string
		wantEnv   []string
	}{
		{"opencode", agent.NewOpenCodeRunner(), false,
			`{"type":"step_start","sessionID":"ses_r"}` + "\n" + `{"type":"text","sessionID":"ses_r","part":{"text":"remote ok"}}`,
			[]string{"run", "--format", "json", "--session", "sid-1", "--auto"}, nil},
		{"cursor", agent.NewCursorRunner(), true,
			`{"type":"result","is_error":false,"result":"remote ok","session_id":"cur_r"}`,
			[]string{"-p", "--output-format", "stream-json", "--resume", "sid-1", "--force", "--trust", "--", "it's a \"prompt\"\nline 2"}, nil},
		{"omp", agent.NewOMPRunner(), false,
			`{"type":"session","version":3,"id":"sid-1"}` + "\n" + `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"remote ok"}],"stopReason":"stop"}}`,
			[]string{"-p", "--mode", "json", "--no-title", "--session-id", "sid-1", "--approval-mode", "yolo"}, nil},
		{"custom", agent.NewCustomRunner(), false,
			`{"type":"session","session_id":"cus_r"}` + "\n" + `{"type":"done","result":"remote ok"}`,
			nil, []string{"ITERVOX_AGENT_PROTOCOL=1", "ITERVOX_SESSION_ID=sid-1", "ITERVOX_PERMISSION_MODE=bypass"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installFaithfulFakeSSH(t, "/bin/bash")
			bin, out, ws := t.TempDir(), t.TempDir(), t.TempDir()
			exe := writeBackendProbe(t, bin, out, tc.stream, tc.promptArg)
			sid := "sid-1"
			prompt := "it's a \"prompt\"\nline 2"

			res, err := tc.runner.RunTurn(context.Background(), slog.Default(), nil, &sid, prompt, ws, exe,
				"worker.example.test", "", 30000, 60000, agent.PermissionBypass)
			require.NoError(t, err)
			require.False(t, res.Failed, res.FailureText)

			read := func(name string) string {
				data, err := os.ReadFile(filepath.Join(out, name))
				require.NoError(t, err, "the remote agent never started")
				return string(data)
			}
			wantWs, _ := filepath.EvalSymlinks(ws)
			assert.Equal(t, wantWs, strings.TrimSpace(read("pwd")), "the remote agent runs in the workspace")
			assert.Equal(t, prompt, read("prompt"), "the prompt reaches the remote agent byte-exact")
			env := read("env")
			assert.Contains(t, env, "ITERVOX_AGENT=1\n")
			for _, kv := range tc.wantEnv {
				assert.Contains(t, env, kv+"\n")
			}
			if tc.wantArgv != nil {
				assert.Equal(t, strings.Join(tc.wantArgv, "\n")+"\n", read("argv"))
			}
			assert.Contains(t, res.LastText+res.ResultText, "remote ok")
		})
	}
}

// ompSSHEntry is a billed assistant entry of an omp session file
// (docs/session.md "File Format" of oh-my-pi 19.4.2).
func ompSSHEntry(id string, in, out int, cost float64) string {
	return fmt.Sprintf(`{"type":"message","id":%q,"parentId":null,"timestamp":"2026-11-30T10:20:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"x"}],"usage":{"input":%d,"output":%d,"cacheRead":0,"cacheWrite":0,"totalTokens":%d,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":%g}},"stopReason":"stop"}}`+"\n",
		id, in, out, in+out, cost)
}

// TestOMPSSHCountsRemoteSessionFileSpend: on an SSH worker the session
// tree's totals are read on that host through the same ssh transport,
// before and after a resumed turn; the turn's spend is the larger of that
// delta and the stream's sum. The remote omp records an advisor call the
// stream does not carry. When the files cannot be found on the worker the
// stream's figure stands. Live steering is not used on SSH: the turn stays
// in print mode.
func TestOMPSSHCountsRemoteSessionFileSpend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh runs a unix bash")
	}
	installFaithfulFakeSSH(t, "/bin/bash")
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"OMP_PROFILE", "PI_PROFILE", "PI_CODING_AGENT_DIR", "PI_CONFIG_DIR", "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	sid := "019c625b-b900-7000-8000-0000000055a1"
	main := filepath.Join(home, ".omp", "agent", "sessions", "-ws", "2026_"+sid+".jsonl")
	advisor := filepath.Join(strings.TrimSuffix(main, ".jsonl"), "__advisor.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(advisor), 0o755))
	// Earlier turns: 1.0 in the session, 0.5 by the advisor.
	require.NoError(t, os.WriteFile(main, []byte(`{"type":"session","version":3,"id":"`+sid+`"}`+"\n"+ompSSHEntry("a0000001", 1000, 100, 1.0)), 0o644))
	require.NoError(t, os.WriteFile(advisor, []byte(ompSSHEntry("v0000001", 500, 50, 0.5)), 0o644))

	// The remote omp's turn: one request the stream reports (0.01) and an
	// advisor call (0.004) only the files hold.
	bin, out, ws := t.TempDir(), t.TempDir(), t.TempDir()
	stream := `{"type":"session","version":3,"id":"` + sid + `"}` + "\n" +
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"remote ok"}],"usage":{"input":40,"output":4,"cacheRead":0,"cost":{"total":0.01}},"stopReason":"stop"}}` + "\n" +
		`{"type":"agent_end","messages":[],"isTerminal":true}`
	exe := writeBackendProbe(t, bin, out, stream, false)
	// Each turn's wrapper appends entries with new ids (an entry is counted
	// once by its id).
	turnScript := func(n int) string {
		turn := filepath.Join(bin, fmt.Sprintf("omp-turn-%d", n))
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' %s >> %s\nprintf '%%s' %s >> %s\nexec %s \"$@\"\n",
			agent.ShellQuote(ompSSHEntry(fmt.Sprintf("a000000%d", n+1), 40, 4, 0.01)), agent.ShellQuote(main),
			agent.ShellQuote(ompSSHEntry(fmt.Sprintf("v000000%d", n+1), 20, 2, 0.004)), agent.ShellQuote(advisor), exe)
		require.NoError(t, os.WriteFile(turn, []byte(script), 0o755))
		return turn
	}
	turn := turnScript(1)

	inbox := make(chan agent.SteerMessage, 1)
	ctx := agent.WithSteering(context.Background(), agent.NewSteering(inbox, true, nil))
	res, err := agent.NewOMPRunner().RunTurn(ctx, slog.Default(), nil, &sid, "p", ws, turn,
		"worker.example.test", "", 30000, 60000, agent.PermissionBypass)
	require.NoError(t, err)
	require.False(t, res.Failed, res.FailureText)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.014, *res.CostUSD, 1e-9, "the remote files' delta: the request and the advisor call")
	assert.Equal(t, 60, res.InputTokens)
	assert.Equal(t, 6, res.OutputTokens)
	argv, err := os.ReadFile(filepath.Join(out, "argv"))
	require.NoError(t, err)
	assert.Equal(t, "-p\n--mode\njson\n--no-title\n--session-id\n"+sid+"\n--approval-mode\nyolo\n", string(argv),
		"print mode on SSH, live steering or not")

	// --no-session: omp writes no session file, so the files are not read
	// even though they are there and grow during the turn.
	res, err = agent.NewOMPRunner().RunTurn(context.Background(), slog.Default(), nil, &sid, "p", ws, turnScript(2)+" --no-session",
		"worker.example.test", "", 30000, 60000, agent.PermissionBypass)
	require.NoError(t, err)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.01, *res.CostUSD, 1e-9, "the stream's figure: the files are not read")

	// The files cannot be found on the worker: the stream's figure stands.
	// The turn still grows the files at their old path, so a reader that
	// found them anyway would report their delta (0.014), not the stream's.
	t.Setenv("HOME", t.TempDir())
	res, err = agent.NewOMPRunner().RunTurn(context.Background(), slog.Default(), nil, &sid, "p", ws, turnScript(3),
		"worker.example.test", "", 30000, 60000, agent.PermissionBypass)
	require.NoError(t, err)
	require.NotNil(t, res.CostUSD)
	assert.InDelta(t, 0.01, *res.CostUSD, 1e-9)
}
