package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Session files in the shapes of oh-my-pi 19.4.2 (docs/session.md "File
// Format"): a 256-byte title slot, the session header, then entries with
// id/parentId/timestamp — `message` entries holding an AgentMessage and
// `model_usage` entries (docs/session.md "model_usage"; written by
// session-manager.ts appendModelUsage / discardEntryDurably). Subagent
// transcripts are <artifacts>/<id>.jsonl (task/executor.ts:5130), nested
// ones under <artifacts>/<id>/, the advisor's <artifacts>/__advisor.jsonl
// (docs/advisor-watchdog.md "Transcript persistence and observability").

const ompFixtureSessionID = "019c625b-b900-7000-8000-000000000001"

// ompIsolateEnv points omp's directory resolution at a fresh home.
func ompIsolateEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"OMP_PROFILE", "PI_PROFILE", "PI_CODING_AGENT_DIR", "PI_CONFIG_DIR", "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	return home
}

func ompTitleSlot(title string) string {
	line := fmt.Sprintf(`{"type":"title","v":1,"title":%q,"pad":"`, title)
	return line + strings.Repeat(" ", 256-len(line)-3) + `"}` + "\n"
}

func ompAssistantEntry(id string, in, out, cached int, cost float64) string {
	return fmt.Sprintf(`{"type":"message","id":%q,"parentId":null,"timestamp":"2026-11-30T10:20:%s.000Z","message":{"role":"assistant","content":[{"type":"text","text":"x"}],"api":"anthropic-messages","provider":"anthropic","model":"m1","usage":{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":0,"totalTokens":%d,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":%g}},"stopReason":"stop","timestamp":1767000000000}}`+"\n",
		id, id[len(id)-2:], in, out, cached, in+out+cached, cost)
}

func ompModelUsageEntry(id, purpose string, in, out int, cost float64) string {
	return fmt.Sprintf(`{"type":"model_usage","id":%q,"parentId":"m0000001","timestamp":"2026-11-30T10:21:%s.000Z","purpose":%q,"api":"anthropic-messages","provider":"anthropic","model":"m2","usage":{"input":%d,"output":%d,"cacheRead":0,"cacheWrite":0,"totalTokens":%d,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":%g}},"stopReason":"stop","duration":640}`+"\n",
		id, id[len(id)-2:], purpose, in, out, in+out, cost)
}

func ompHeader(id string) string {
	return fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-11-30T10:20:30.000Z","cwd":"/ws"}`+"\n", id)
}

func writeOMPFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644))
}

func appendOMPFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Join(lines, ""))
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// writeOMPSessionTree writes the session the omp.jsonl stream fixture
// describes, as omp records it: the main agent's two requests (0.02, as
// in the stream), a compaction side call (model_usage, 0.001), the inline
// subagent Finder (0.004) and the subagent it spawned (0.002), the
// background subagent Linter with its token breakdown (0.03), and the
// advisor (0.005). Plus a duplicated entry, a malformed and a partial
// line, a rewrite temp and a gc scratch copy, which add nothing.
func writeOMPSessionTree(t *testing.T, home string) string {
	t.Helper()
	main := filepath.Join(home, ".omp", "agent", "sessions", "-ws", "2026-11-30T10-20-30-000Z_"+ompFixtureSessionID+".jsonl")
	art := strings.TrimSuffix(main, ".jsonl")
	writeOMPFile(t, main, ompTitleSlot("Fix the failing test"), ompHeader(ompFixtureSessionID),
		`{"type":"message","id":"u0000001","parentId":null,"timestamp":"2026-11-30T10:20:31.000Z","message":{"role":"user","content":"fix the failing test","timestamp":1767000000000}}`+"\n",
		ompAssistantEntry("a0000001", 1200, 80, 300, 0.0125),
		ompAssistantEntry("a0000002", 1500, 40, 1200, 0.0075),
		ompModelUsageEntry("c0000001", "compaction:soft", 500, 50, 0.001),
		"not json\n",
	)
	writeOMPFile(t, filepath.Join(art, "Finder.jsonl"), ompHeader("019c625b-b900-7000-8000-0000000000f1"),
		ompAssistantEntry("f0000001", 400, 30, 100, 0.004))
	writeOMPFile(t, filepath.Join(art, "Finder", "Finder.Helper.jsonl"), ompHeader("019c625b-b900-7000-8000-0000000000f2"),
		ompAssistantEntry("h0000001", 200, 10, 0, 0.002))
	linter := ompAssistantEntry("l0000001", 700, 60, 0, 0.03)
	writeOMPFile(t, filepath.Join(art, "Linter.jsonl"), ompHeader("019c625b-b900-7000-8000-0000000000f3"),
		linter, linter, `{"type":"message","id":"l0000002","message":{"role":"assistant","usage":{"input":9`)
	writeOMPFile(t, filepath.Join(art, "__advisor.jsonl"), ompHeader("019c625b-b900-7000-8000-0000000000f4"),
		ompAssistantEntry("v0000001", 300, 20, 0, 0.005))
	writeOMPFile(t, filepath.Join(art, ".omp-gc-compress-1", "Linter.jsonl"), linter)
	writeOMPFile(t, filepath.Join(art, ".Linter.jsonl.123.tmp"), linter)
	return main
}

// TestOMPSessionTotalsCountWhatOmpBills: the session tree's totals are
// every assistant message and model_usage entry with an id, in the session
// file, its subagents' (nested too) and the advisor's, each entry once.
func TestOMPSessionTotalsCountWhatOmpBills(t *testing.T) {
	home := ompIsolateEnv(t)
	main := writeOMPSessionTree(t, home)
	loc := newOMPSessionLocator(context.Background(), "omp", "/ws")
	require.Equal(t, main, loc.sessionFile(ompFixtureSessionID))
	tot, ok := readOMPSessionTotals(main)
	require.True(t, ok)
	assert.Equal(t, 5, tot.files, "main, Finder, its helper, Linter, advisor; not the scratch copy or temp")
	assert.True(t, tot.costKnown)
	assert.InDelta(t, 0.062, tot.cost, 1e-12)
	assert.Equal(t, UsageSnapshot{InputTokens: 4800, CachedInputTokens: 1600, OutputTokens: 290}, tot.usage)
}

// TestOMPSessionSpendIsTheTurnsDelta: a resumed turn counts only what the
// session recorded during it (the baseline is read before the turn), the
// larger of that and the stream's sum.
func TestOMPSessionSpendIsTheTurnsDelta(t *testing.T) {
	home := ompIsolateEnv(t)
	main := writeOMPSessionTree(t, home) // the earlier turns: 0.062
	sid := ompFixtureSessionID
	log := slog.Default()

	spend := beginOMPSessionSpend(context.Background(), log, &sid, "omp", "/ws", "")
	require.NotNil(t, spend)
	art := strings.TrimSuffix(main, ".jsonl")
	appendOMPFile(t, main, ompAssistantEntry("a0000003", 100, 10, 0, 0.01), ompModelUsageEntry("t0000001", "title", 50, 5, 0.0005))
	appendOMPFile(t, filepath.Join(art, "__advisor.jsonl"), ompAssistantEntry("v0000002", 30, 3, 0, 0.002))

	// The stream saw the main request only (0.01): the file adds the side
	// call and the advisor.
	res := TurnResult{SessionID: sid, InputTokens: 100, OutputTokens: 10}
	cost, known := spend.apply(log, &res, 0.01, true)
	assert.True(t, known)
	assert.InDelta(t, 0.0125, cost, 1e-12)
	assert.Equal(t, 180, res.InputTokens)
	assert.Equal(t, 18, res.OutputTokens)

	// A stream that reported more than the files (a write the turn's read
	// missed) is kept: the larger, never the sum.
	spend = beginOMPSessionSpend(context.Background(), log, &sid, "omp", "/ws", "")
	res = TurnResult{SessionID: sid, InputTokens: 7}
	cost, known = spend.apply(log, &res, 0.5, true)
	assert.True(t, known)
	assert.InDelta(t, 0.5, cost, 1e-12)
	assert.Equal(t, 7, res.InputTokens)

	// The session moved to a new id during the turn: the stream only. The
	// new id's file starts with a copy of the old session, so its totals
	// less the old baseline are not this turn's spend.
	spend = beginOMPSessionSpend(context.Background(), log, &sid, "omp", "/ws", "")
	moved := "019c625b-b900-7000-8000-0000000000ff"
	writeOMPFile(t, filepath.Join(filepath.Dir(main), "2026-11-30T10-30-00-000Z_"+moved+".jsonl"), ompHeader(moved),
		ompAssistantEntry("a0000001", 1200, 80, 300, 0.0125), ompAssistantEntry("a0000002", 1500, 40, 1200, 0.0075),
		ompAssistantEntry("a0000003", 100, 10, 0, 0.01), ompAssistantEntry("a0000009", 9000, 900, 0, 0.5))
	require.NotEmpty(t, newOMPSessionLocator(context.Background(), "omp", "/ws").sessionFile(moved), "the moved session's file is there to read")
	res = TurnResult{SessionID: moved, InputTokens: 100}
	cost, _ = spend.apply(log, &res, 0.01, true)
	assert.InDelta(t, 0.01, cost, 1e-12, "the stream's figure, not the new file's")
	assert.Equal(t, 100, res.InputTokens)
}

// TestOMPSessionSpendMissingFile: no session file (or --no-session) means
// no extra spend; the stream's sum stands.
func TestOMPSessionSpendMissingFile(t *testing.T) {
	ompIsolateEnv(t)
	log := slog.Default()
	for _, command := range []string{"omp", "omp --no-session"} {
		spend := beginOMPSessionSpend(context.Background(), log, nil, command, "/ws", "")
		require.NotNil(t, spend)
		res := TurnResult{SessionID: ompFixtureSessionID, InputTokens: 3}
		cost, known := spend.apply(log, &res, 0.056, true)
		assert.True(t, known)
		assert.InDelta(t, 0.056, cost, 1e-12)
		assert.Equal(t, 3, res.InputTokens)

		cost, known = spend.apply(log, &TurnResult{SessionID: ompFixtureSessionID}, 0, false)
		assert.False(t, known)
		assert.Zero(t, cost)
	}
	_, ok := readOMPSessionTotals(filepath.Join(t.TempDir(), "nope.jsonl"))
	assert.False(t, ok)
}

// TestOMPSessionSpendNoSessionIgnoresFile: with --no-session omp writes no
// session file, so a file under the same id left by an earlier run is never
// read: neither for a resumed turn nor for a fresh one.
func TestOMPSessionSpendNoSessionIgnoresFile(t *testing.T) {
	home := ompIsolateEnv(t)
	main := writeOMPSessionTree(t, home) // 0.062 from an earlier run
	log := slog.Default()
	sid := ompFixtureSessionID

	spend := beginOMPSessionSpend(context.Background(), log, &sid, "omp --no-session", "/ws", "")
	appendOMPFile(t, main, ompAssistantEntry("a0000009", 9000, 900, 0, 0.5))
	res := TurnResult{SessionID: sid, InputTokens: 3}
	cost, known := spend.apply(log, &res, 0.056, true)
	assert.True(t, known)
	assert.InDelta(t, 0.056, cost, 1e-12, "resumed: the stale file's growth is not counted")
	assert.Equal(t, 3, res.InputTokens)

	spend = beginOMPSessionSpend(context.Background(), log, nil, "omp --no-session", "/ws", "")
	res = TurnResult{SessionID: sid, InputTokens: 3}
	cost, known = spend.apply(log, &res, 0.056, true)
	assert.True(t, known)
	assert.InDelta(t, 0.056, cost, 1e-12, "fresh: the stale file's totals are not counted")
	assert.Equal(t, 3, res.InputTokens)
}

// TestParseOMPCommandAssignments: the command's leading NAME=value
// assignments are read as the shell applies them to omp: directly, after
// an `env [-flags]` prefix, and in the final simple command of a compound
// command (config.FirstCommandToken's rule for the program).
func TestParseOMPCommandAssignments(t *testing.T) {
	for _, tc := range []struct {
		command   string
		assign    [][2]string
		noSession bool
		dir       string
	}{
		{"OMP_PROFILE=work omp --model a/b", [][2]string{{"OMP_PROFILE", "work"}}, false, ""},
		{"env OMP_PROFILE=work omp", [][2]string{{"OMP_PROFILE", "work"}}, false, ""},
		{"/usr/bin/env -i A=1 OMP_PROFILE='w' omp --no-session", [][2]string{{"A", "1"}, {"OMP_PROFILE", "w"}}, true, ""},
		{"X=1 env OMP_PROFILE=work omp", [][2]string{{"X", "1"}, {"OMP_PROFILE", "work"}}, false, ""},
		{"cd sub && OMP_PROFILE=work omp --session-dir sd", [][2]string{{"OMP_PROFILE", "work"}}, false, "sd"},
		{"FOO=1 true; exec env OMP_PROFILE=work omp", [][2]string{{"OMP_PROFILE", "work"}}, false, ""},
		{"omp --no-session", nil, true, ""},
	} {
		c := parseOMPCommand(tc.command)
		assert.Equal(t, tc.assign, c.assign, tc.command)
		assert.Equal(t, tc.noSession, c.noSession, tc.command)
		assert.Equal(t, tc.dir, c.sessionDir, tc.command)
	}
}

// TestOMPRemoteTotalsScriptMatchesLocal: the read-only script an SSH
// worker runs finds the session file the way omp does (here run by a
// local bash in place of the worker's) and its output sums to the same
// totals as the local reader: every billed entry of the tree, each once,
// not the gc scratch copy or a rewrite temp.
func TestOMPRemoteTotalsScriptMatchesLocal(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a unix bash, as on an SSH worker")
	}
	home := ompIsolateEnv(t)
	main := writeOMPSessionTree(t, home)
	want, ok := readOMPSessionTotals(main)
	require.True(t, ok)
	ws := t.TempDir()
	run := func(command string, env ...string) (ompSessionTotals, bool, error) {
		script := ompRemoteTotalsScript(parseOMPCommand(command), ws, ompFixtureSessionID)
		cmd := exec.Command("bash", "-c", "echo 'motd from a login profile'; "+script)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.Output()
		require.NoError(t, err)
		return parseRemoteOMPTotals(strings.NewReader(string(out)))
	}
	got, found, err := run("omp --model a/b")
	require.NoError(t, err)
	require.True(t, found)
	assert.InDelta(t, want.cost, got.cost, 1e-12)
	assert.True(t, got.costKnown)
	assert.Equal(t, want.usage, got.usage)

	// A profile from the command's assignment, PI_CONFIG_DIR from the
	// environment, and --session-dir relative to the workspace.
	prof := filepath.Join(home, ".pi", "profiles", "work", "agent", "sessions", "b", "x_"+ompFixtureSessionID+".jsonl")
	writeOMPFile(t, prof, ompHeader(ompFixtureSessionID), ompAssistantEntry("p0000001", 10, 1, 0, 0.25))
	got, found, err = run("OMP_PROFILE=work omp", "PI_CONFIG_DIR=.pi")
	require.NoError(t, err)
	require.True(t, found)
	assert.InDelta(t, 0.25, got.cost, 1e-12)
	rel := filepath.Join(ws, "sd", "x_"+ompFixtureSessionID+".jsonl")
	writeOMPFile(t, rel, ompHeader(ompFixtureSessionID), ompAssistantEntry("r0000001", 10, 1, 0, 0.5))
	got, found, err = run("omp --session-dir sd")
	require.NoError(t, err)
	require.True(t, found)
	assert.InDelta(t, 0.5, got.cost, 1e-12)

	_, found, err = run("omp", "HOME="+t.TempDir())
	require.NoError(t, err)
	assert.False(t, found, "no session file on the worker")
}

// TestParseRemoteOMPTotalsBounds: output cut before the marker, and
// output over the byte cap, are errors (the stream's figure then stands).
func TestParseRemoteOMPTotalsBounds(t *testing.T) {
	_, _, err := parseRemoteOMPTotals(strings.NewReader("profile noise\n"))
	require.Error(t, err)
	big := ompSSHMarker + "found\n" + strings.Repeat(ompAssistantEntry("a0000001", 1, 1, 0, 0.1), ompSSHMaxBytes/400+1)
	_, _, err = parseRemoteOMPTotals(strings.NewReader(big))
	require.Error(t, err)
	tot, found, err := parseRemoteOMPTotals(strings.NewReader(ompSSHMarker + "found\n" + ompAssistantEntry("a0000001", 1, 1, 0, 0.1)))
	require.NoError(t, err)
	assert.True(t, found)
	assert.InDelta(t, 0.1, tot.cost, 1e-12)
}

// TestOMPSessionLocatorFollowsOmpResolution: the sessions directory comes
// from the agent's environment (RunEnv and the command's assignments
// included) and --session-dir, as omp resolves it.
func TestOMPSessionLocatorFollowsOmpResolution(t *testing.T) {
	home := ompIsolateEnv(t)
	cases := []struct {
		name, command string
		env           RunEnv
		want          string
	}{
		{"default", "omp", RunEnv{}, filepath.Join(home, ".omp", "agent", "sessions", "b")},
		{"profile_assignment", "OMP_PROFILE=work omp --model a/b", RunEnv{}, filepath.Join(home, ".omp", "profiles", "work", "agent", "sessions", "b")},
		{"run_env", "omp", RunEnv{Vars: []string{"PI_CONFIG_DIR=.pi"}}, filepath.Join(home, ".pi", "agent", "sessions", "b")},
		{"session_dir", "omp --session-dir " + filepath.Join(home, "sd"), RunEnv{}, filepath.Join(home, "sd")},
		{"session_dir_eq", "omp --session-dir=" + filepath.Join(home, "sd2"), RunEnv{}, filepath.Join(home, "sd2")},
		{"env_prefix", "env OMP_PROFILE=work omp", RunEnv{}, filepath.Join(home, ".omp", "profiles", "work", "agent", "sessions", "b")},
		{"compound", "cd /ws && OMP_PROFILE=work2 omp", RunEnv{}, filepath.Join(home, ".omp", "profiles", "work2", "agent", "sessions", "b")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(tc.want, "2026_"+ompFixtureSessionID+".jsonl")
			writeOMPFile(t, file, ompHeader(ompFixtureSessionID))
			loc := newOMPSessionLocator(WithRunEnv(context.Background(), tc.env), tc.command, "/ws")
			assert.Equal(t, file, loc.sessionFile(ompFixtureSessionID))
			require.NoError(t, os.Remove(file))
		})
	}
	loc := newOMPSessionLocator(context.Background(), "omp", "/ws")
	assert.Empty(t, loc.sessionFile("../../etc"), "an id is never a path")
	assert.Empty(t, loc.sessionFile("*"))
}

// TestOMPSessionLocatorRelativeAgentDirIsWorkspaceRelative: omp resolves a
// relative PI_CODING_AGENT_DIR in its own working directory, the turn's
// workspace (path.resolve, packages/utils/src/dirs.ts:398), not the
// daemon's.
func TestOMPSessionLocatorRelativeAgentDirIsWorkspaceRelative(t *testing.T) {
	ompIsolateEnv(t)
	ws := t.TempDir()
	file := filepath.Join(ws, "omp-agent", "sessions", "b", "2026_"+ompFixtureSessionID+".jsonl")
	writeOMPFile(t, file, ompHeader(ompFixtureSessionID))
	daemonCwd := t.TempDir()
	t.Chdir(daemonCwd)
	ctx := WithRunEnv(context.Background(), RunEnv{Vars: []string{"PI_CODING_AGENT_DIR=omp-agent"}})
	assert.Equal(t, file, newOMPSessionLocator(ctx, "omp", ws).sessionFile(ompFixtureSessionID))
	assert.Equal(t, file, newOMPSessionLocator(context.Background(), "PI_CODING_AGENT_DIR=./omp-agent omp", ws).sessionFile(ompFixtureSessionID))
	assert.Empty(t, newOMPSessionLocator(ctx, "omp", daemonCwd).sessionFile(ompFixtureSessionID), "not the daemon's directory")
}

// TestOMPSessionLocatorRespectsIsolation: under process isolation the
// session file is read only inside a path the sandbox let the agent write
// and outside every denied path.
func TestOMPSessionLocatorRespectsIsolation(t *testing.T) {
	home := ompIsolateEnv(t)
	main := writeOMPSessionTree(t, home)
	realHome, err := filepath.EvalSymlinks(home)
	require.NoError(t, err)
	omp := filepath.Join(realHome, ".omp")
	for _, tc := range []struct {
		name   string
		policy IsolationPolicy
		want   string
	}{
		{"writable", IsolationPolicy{Write: []string{omp}}, main},
		{"not_writable", IsolationPolicy{Write: []string{filepath.Join(realHome, "ws")}}, ""},
		{"denied", IsolationPolicy{Write: []string{omp}, Deny: []string{filepath.Join(omp, "agent", "sessions")}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithIsolation(context.Background(), &Isolation{Policy: tc.policy})
			loc := newOMPSessionLocator(ctx, "omp", "/ws")
			assert.Equal(t, tc.want, loc.sessionFile(ompFixtureSessionID))
		})
	}
}
