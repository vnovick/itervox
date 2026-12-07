package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

var testMCPServers = []MCPServer{
	{Name: "secfix_osv", Command: "osv-mcp", Args: []string{"--stdio"}, Env: []string{"OSV_TOKEN"}},
	{Name: "secfix_plain", Command: "/opt/bin/plain mcp"},
}

// TestClaudeMCPConfigShape (packs §5.3): the --mcp-config file is the
// mcpServers shape with env values as ${NAME} references, never values.
func TestClaudeMCPConfigShape(t *testing.T) {
	t.Setenv("OSV_TOKEN", "s3cr3t-value")
	data, err := ClaudeMCPConfig(testMCPServers)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "s3cr3t-value")
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, map[string]any{"mcpServers": map[string]any{
		"secfix_osv":   map[string]any{"type": "stdio", "command": "osv-mcp", "args": []any{"--stdio"}, "env": map[string]any{"OSV_TOKEN": "${OSV_TOKEN}"}},
		"secfix_plain": map[string]any{"type": "stdio", "command": "/opt/bin/plain mcp", "args": []any{}},
	}}, got)
	assert.Equal(t, []string{"--mcp-config", "/tmp/x/mcp.json"}, ClaudeMCPArgs("/tmp/x/mcp.json"))
}

// TestCodexMCPArgsShape: -c mcp_servers.<name>.command/args/env_vars with
// TOML values (JSON strings and arrays are TOML); env forwarded by name.
func TestCodexMCPArgsShape(t *testing.T) {
	args, err := CodexMCPArgs(testMCPServers)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"-c", `mcp_servers.secfix_osv.command="osv-mcp"`,
		"-c", `mcp_servers.secfix_osv.args=["--stdio"]`,
		"-c", `mcp_servers.secfix_osv.env_vars=["OSV_TOKEN"]`,
		"-c", `mcp_servers.secfix_plain.command="/opt/bin/plain mcp"`,
		"-c", `mcp_servers.secfix_plain.args=[]`,
	}, args)
	// Codex splits the key on dots: a dotted name would nest.
	_, err = CodexMCPArgs([]MCPServer{{Name: "secfix.osv", Command: "x"}})
	require.Error(t, err)
	// The full command line the codex runner builds keeps -c at the root.
	cmd := buildCodexShellCmd(mustAppend(t, "codex -m gpt-5-codex", args[:2]), nil, "/ws", "", PermissionSandbox)
	assert.True(t, strings.HasPrefix(cmd, `codex -m gpt-5-codex -c 'mcp_servers.secfix_osv.command="osv-mcp"' -C '/ws' exec --json`), cmd)
}

// TestOpenCodeMCPConfigShape: OPENCODE_CONFIG_CONTENT carries
// mcp.servers.<name> {type: local, command: [...], environment: {env}},
// merged with a value the daemon's environment already sets.
func TestOpenCodeMCPConfigShape(t *testing.T) {
	val, err := OpenCodeMCPConfig(testMCPServers[:1], "")
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(val), &got))
	assert.Equal(t, map[string]any{"mcp": map[string]any{"servers": map[string]any{
		"secfix_osv": map[string]any{"type": "local", "command": []any{"osv-mcp", "--stdio"}, "environment": map[string]any{"OSV_TOKEN": "{env:OSV_TOKEN}"}},
	}}}, got)

	merged, err := OpenCodeMCPConfig(testMCPServers[:1], `{"model":"x/y","mcp":{"servers":{"repo":{"type":"local","command":["r"]}}}}`)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(merged), &got))
	assert.Equal(t, "x/y", got["model"])
	servers := got["mcp"].(map[string]any)["servers"].(map[string]any)
	assert.Contains(t, servers, "repo")
	assert.Contains(t, servers, "secfix_osv")

	_, err = OpenCodeMCPConfig(testMCPServers[:1], `{"mcp":{"servers":{"secfix_osv":{}}}}`)
	require.Error(t, err, "a name the existing config already uses")
	_, err = OpenCodeMCPConfig(testMCPServers[:1], `not json`)
	require.Error(t, err)
}

// TestOpenCodeMCPConfigNeverOverwritesTheOperatorsValue: an existing
// mcp.servers that is not an object is refused, never replaced; a server
// the existing config defines in OpenCode's older V1 shape (mcp.<name>) is
// a clash too; V1 servers are kept beside the V2 servers delivery writes.
func TestOpenCodeMCPConfigNeverOverwritesTheOperatorsValue(t *testing.T) {
	for _, existing := range []string{`{"mcp":{"servers":[]}}`, `{"mcp":{"servers":"x"}}`, `{"mcp":{"servers":null}}`, `{"mcp":[]}`} {
		_, err := OpenCodeMCPConfig(testMCPServers[:1], existing)
		require.Error(t, err, existing)
		assert.Contains(t, err.Error(), "something other than an object", existing)
	}
	_, err := OpenCodeMCPConfig(testMCPServers[:1], `{"mcp":{"secfix_osv":{"type":"local","command":["x"]}}}`)
	require.Error(t, err, "a V1 server of the same name")
	assert.Contains(t, err.Error(), `already defines an MCP server "secfix_osv"`)

	val, err := OpenCodeMCPConfig(testMCPServers[:1], `{"mcp":{"repo":{"type":"local","command":["r"]}}}`)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(val), &got))
	mcp := got["mcp"].(map[string]any)
	assert.Contains(t, mcp, "repo", "the operator's V1 server is kept")
	assert.Contains(t, mcp["servers"], "secfix_osv", "delivery writes V2")
}

// TestCursorMCPConfigMergesRepoServers: .cursor/mcp.json with ${env:NAME}
// values; a repository file's servers are kept, a clash refused.
func TestCursorMCPConfigMergesRepoServers(t *testing.T) {
	data, err := CursorMCPConfig(testMCPServers[:1], nil)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	srv := got["mcpServers"].(map[string]any)["secfix_osv"].(map[string]any)
	assert.Equal(t, map[string]any{"OSV_TOKEN": "${env:OSV_TOKEN}"}, srv["env"])

	data, err = CursorMCPConfig(testMCPServers[:1], []byte(`{"mcpServers":{"repo-db":{"command":"db"}}}`))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Len(t, got["mcpServers"], 2)
	_, err = CursorMCPConfig(testMCPServers[:1], []byte(`{"mcpServers":{"secfix_osv":{}}}`))
	require.Error(t, err)
}

// TestOmpMCPConfig: .omp/mcp.json in the shape omp reads (mcpServers,
// stdio, env values as ${NAME}, which omp expands from its environment);
// a repository file's servers and other keys are kept, a clash refused.
func TestOmpMCPConfig(t *testing.T) {
	assert.Equal(t, ".omp/mcp.json", OmpMCPFile)
	data, err := OmpMCPConfig(testMCPServers[:1], nil)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	srv := got["mcpServers"].(map[string]any)["secfix_osv"].(map[string]any)
	assert.Equal(t, "stdio", srv["type"])
	assert.Equal(t, testMCPServers[0].Command, srv["command"])
	assert.Equal(t, map[string]any{"OSV_TOKEN": "${OSV_TOKEN}"}, srv["env"])
	assert.NotContains(t, string(data), "env:", "omp's syntax is ${NAME}, not Cursor's ${env:NAME}")

	data, err = OmpMCPConfig(testMCPServers[:1], []byte(`{"mcpServers":{"repo-db":{"command":"db"}},"disabledServers":["x"]}`))
	require.NoError(t, err)
	got = nil
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Len(t, got["mcpServers"], 2)
	assert.Equal(t, []any{"x"}, got["disabledServers"], "the repository's other keys are kept")
	_, err = OmpMCPConfig(testMCPServers[:1], []byte(`{"mcpServers":{"secfix_osv":{}}}`))
	require.ErrorContains(t, err, "agent: omp: the repository's .omp/mcp.json already defines an MCP server")
	_, err = OmpMCPConfig(testMCPServers[:1], []byte(`{"mcpServers":[]}`))
	require.Error(t, err)
	_, err = OmpMCPConfig(testMCPServers[:1], []byte(`not json`))
	require.Error(t, err)
}

// TestMCPRoutesCoverEveryBackend: every backend this daemon runs has a
// registered route entry; custom has none (a run that needs MCP servers
// there is refused); omp's is its worktree .omp/mcp.json.
func TestMCPRoutesCoverEveryBackend(t *testing.T) {
	want := map[string]string{
		config.BackendClaude: MCPRouteConfigFile, config.BackendCodex: MCPRouteFlags,
		config.BackendOpenCode: MCPRouteEnv, config.BackendCursor: MCPRouteWorktreeFile,
		config.BackendOMP: MCPRouteWorktreeFile, config.BackendCustom: "",
	}
	require.Len(t, want, len(config.SupportedBackends))
	for _, b := range config.SupportedBackends {
		r, registered := mcpRoutes[b]
		require.True(t, registered, b)
		assert.Equal(t, want[b], r.Kind, b)
		if r.Kind == "" {
			assert.NotEmpty(t, r.Note, b)
		}
	}
	assert.Equal(t, MCPRouteConfigFile, MCPRouteFor("").Kind, "the default runner is claude")
	assert.Empty(t, MCPRouteFor("nope").Kind)
}

func mustAppend(t *testing.T, command string, args []string) string {
	t.Helper()
	out, err := appendCommandArgs(command, args, "/bin/bash")
	require.NoError(t, err)
	return out
}

// TestAppendCommandArgs: arguments are quoted only when the login shell
// would read them otherwise; without a shell (Windows without bash, where
// the command is split on whitespace) they go as is — the TOML quotes of a
// codex override included — and one holding whitespace is refused.
func TestAppendCommandArgs(t *testing.T) {
	assert.Equal(t, "claude --model sonnet", mustAppend(t, "claude --model sonnet", nil))
	assert.Equal(t, "claude --mcp-config /tmp/itervox-mcp-1/mcp.json", mustAppend(t, "claude", []string{"--mcp-config", "/tmp/itervox-mcp-1/mcp.json"}))
	assert.Equal(t, `codex -c 'k=["a b"]'`, mustAppend(t, "codex", []string{"-c", `k=["a b"]`}))

	got, err := appendCommandArgs("codex", []string{"-c", `mcp_servers.p_s.command="osv-mcp"`}, "")
	require.NoError(t, err)
	assert.Equal(t, `codex -c mcp_servers.p_s.command="osv-mcp"`, got)
	assert.Equal(t, []string{"codex", "-c", `mcp_servers.p_s.command="osv-mcp"`}, strings.Fields(got), "what directInvocation hands the CLI")
	_, err = appendCommandArgs("claude", []string{"--mcp-config", `C:\Users\A B\Temp\mcp.json`}, "")
	require.Error(t, err)
	got, err = AppendCommandArgs("claude", []string{"--x"})
	require.NoError(t, err)
	assert.Equal(t, "claude --x", got)
}
