package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// MCP delivery (docs/design/packs.md §5.3): how a run offers MCP servers it
// was given (a pack's) to each backend's CLI. These builders are pure; the
// worker writes the files they return and removes them after the run. A
// server's environment variables are passed by name only: every shape
// below makes the CLI read the value from its own environment (which the
// agent inherits from the daemon), so no value is written into a file or
// onto a command line.

// MCPServer is one MCP server to offer a run's agent. Name is already
// namespaced and unique; Env are variable names present in the daemon's
// environment.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     []string
}

// MCP delivery route kinds.
const (
	// MCPRouteConfigFile: a generated config file outside the worktree,
	// named by a flag (claude --mcp-config).
	MCPRouteConfigFile = "config_file"
	// MCPRouteFlags: command-line config overrides (codex -c).
	MCPRouteFlags = "flags"
	// MCPRouteEnv: an inline config in an environment variable (opencode
	// OPENCODE_CONFIG_CONTENT).
	MCPRouteEnv = "env"
	// MCPRouteWorktreeFile: the CLI's project file in the worktree,
	// written for the run and removed (or restored) after it (cursor
	// .cursor/mcp.json with --approve-mcps; omp .omp/mcp.json).
	MCPRouteWorktreeFile = "worktree_file"
)

// MCPRoute is how one backend receives a run's MCP servers. Kind "" means
// none: Note says why, and a run that needs MCP servers there is refused.
type MCPRoute struct {
	Kind string
	Note string
}

// mcpRoutes is the delivery route of every backend (design §5.3). custom
// runs an unknown CLI.
var mcpRoutes = map[string]MCPRoute{
	"claude":   {Kind: MCPRouteConfigFile},
	"codex":    {Kind: MCPRouteFlags},
	"opencode": {Kind: MCPRouteEnv},
	"cursor":   {Kind: MCPRouteWorktreeFile},
	"omp":      {Kind: MCPRouteWorktreeFile},
	"custom":   {Note: "a custom backend's CLI has no known way to receive MCP servers"},
}

// MCPRouteFor returns backend's MCP delivery route ("" backend is claude,
// the default runner). An unknown backend has none.
func MCPRouteFor(backend string) MCPRoute {
	if backend == "" {
		backend = "claude"
	}
	r, ok := mcpRoutes[backend]
	if !ok {
		return MCPRoute{Note: fmt.Sprintf("backend %q has no MCP delivery route", backend)}
	}
	return r
}

// marshalJSON encodes v without HTML escaping.
func marshalJSON(v any, indent bool) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// mcpServersObject is the "mcpServers" object Claude Code, Cursor and omp read:
// stdio servers with env values written as references in the CLI's own
// expansion syntax (ref formats NAME).
func mcpServersObject(servers []MCPServer, ref func(string) string) map[string]any {
	out := make(map[string]any, len(servers))
	for _, s := range servers {
		srv := map[string]any{"type": "stdio", "command": s.Command, "args": nonNilStrings(s.Args)}
		if len(s.Env) > 0 {
			env := make(map[string]string, len(s.Env))
			for _, name := range s.Env {
				env[name] = ref(name)
			}
			srv["env"] = env
		}
		out[s.Name] = srv
	}
	return out
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ClaudeMCPConfig is the --mcp-config file for Claude Code: {"mcpServers":
// {...}} with env values as ${NAME}, which Claude Code expands from its
// environment.
func ClaudeMCPConfig(servers []MCPServer) ([]byte, error) {
	return marshalJSON(map[string]any{"mcpServers": mcpServersObject(servers, func(n string) string { return "${" + n + "}" })}, true)
}

// ClaudeMCPArgs are the flags that make Claude Code load the config file at
// path, alongside the project's own servers.
func ClaudeMCPArgs(path string) []string { return []string{"--mcp-config", path} }

// CodexMCPArgs are Codex's -c overrides for servers:
// mcp_servers.<name>.command / .args / .env_vars (variables forwarded by
// name from Codex's environment). Codex reads the key as a dotted path, so
// a name must not contain a dot; the value is TOML (a JSON string or array
// of strings is a valid TOML one).
func CodexMCPArgs(servers []MCPServer) ([]string, error) {
	var out []string
	for _, s := range servers {
		if strings.ContainsAny(s.Name, ".= \t") {
			return nil, fmt.Errorf("agent: codex: MCP server name %q may not contain '.', '=' or spaces", s.Name)
		}
		key := "mcp_servers." + s.Name + "."
		cmd, err := marshalJSON(s.Command, false)
		if err != nil {
			return nil, err
		}
		args, err := marshalJSON(nonNilStrings(s.Args), false)
		if err != nil {
			return nil, err
		}
		out = append(out, "-c", key+"command="+strings.TrimSpace(string(cmd)), "-c", key+"args="+strings.TrimSpace(string(args)))
		if len(s.Env) > 0 {
			names, err := marshalJSON(s.Env, false)
			if err != nil {
				return nil, err
			}
			out = append(out, "-c", key+"env_vars="+strings.TrimSpace(string(names)))
		}
	}
	return out, nil
}

// OpenCodeConfigEnv is the environment variable OpenCode reads an inline
// config from, merged above the project's opencode.json.
const OpenCodeConfigEnv = "OPENCODE_CONFIG_CONTENT"

// OpenCodeMCPConfig is the OPENCODE_CONFIG_CONTENT value carrying servers
// in OpenCode's current (V2) shape, mcp.servers.<name> = {type: local,
// command: [command, args...], environment: {NAME: "{env:NAME}"}}
// (docs/design/packs.md §5.3; OpenCode still reads the older V1 shape,
// mcp.<name>, which `pack import` reads too). existing is the value the
// daemon's environment already sets ("" for none): its settings are kept
// and the servers added; a server it defines under the same name, in
// either shape, is an error, and so is an mcp or mcp.servers that is not an
// object (never overwritten).
func OpenCodeMCPConfig(servers []MCPServer, existing string) (string, error) {
	cfg := map[string]any{}
	if strings.TrimSpace(existing) != "" {
		if err := json.Unmarshal([]byte(existing), &cfg); err != nil {
			return "", fmt.Errorf("agent: opencode: %s in the daemon's environment is not a JSON object: %w", OpenCodeConfigEnv, err)
		}
	}
	mcp, _ := cfg["mcp"].(map[string]any)
	if mcp == nil {
		if _, set := cfg["mcp"]; set {
			return "", fmt.Errorf("agent: opencode: %s sets mcp to something other than an object", OpenCodeConfigEnv)
		}
		mcp = map[string]any{}
	}
	list, _ := mcp["servers"].(map[string]any)
	if list == nil {
		if _, set := mcp["servers"]; set {
			return "", fmt.Errorf("agent: opencode: %s sets mcp.servers to something other than an object", OpenCodeConfigEnv)
		}
		list = map[string]any{}
	}
	for _, s := range servers {
		_, dupV2 := list[s.Name]
		_, dupV1 := mcp[s.Name]
		if dupV2 || dupV1 {
			return "", fmt.Errorf("agent: opencode: %s already defines an MCP server %q", OpenCodeConfigEnv, s.Name)
		}
		srv := map[string]any{"type": "local", "command": append([]string{s.Command}, s.Args...)}
		if len(s.Env) > 0 {
			env := make(map[string]string, len(s.Env))
			for _, name := range s.Env {
				env[name] = "{env:" + name + "}"
			}
			srv["environment"] = env
		}
		list[s.Name] = srv
	}
	mcp["servers"] = list
	cfg["mcp"] = mcp
	b, err := marshalJSON(cfg, false)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// CursorApproveMCPsFlag approves every server in .cursor/mcp.json for a
// non-interactive Cursor CLI run (it cannot name servers).
const CursorApproveMCPsFlag = "--approve-mcps"

// CursorMCPFile is the Cursor CLI's project MCP file, relative to the
// worktree.
const CursorMCPFile = ".cursor/mcp.json"

// CursorMCPConfig is the .cursor/mcp.json content for servers, env values
// as ${env:NAME}. existing is the repository's own file (nil for none): its
// content is kept and the servers added; a server it already defines
// under the same name is an error.
func CursorMCPConfig(servers []MCPServer, existing []byte) ([]byte, error) {
	return mergeMCPServersFile("cursor", CursorMCPFile, servers, existing, func(n string) string { return "${env:" + n + "}" })
}

// OmpMCPFile is omp's project MCP file, relative to the worktree. omp
// reads <cwd>/.omp/mcp.json (and .omp/.mcp.json) as project MCP config
// (omp packages/coding-agent/src/discovery/builtin.ts:249-250; the project
// dir is SOURCE_PATHS.native.projectDir, discovery/helpers.ts:45, which is
// CONFIG_DIR_NAME ".omp", packages/utils/src/dirs.ts:29) with
// no approval step: project MCP config is on unless the operator turned
// off mcp.enableProjectConfig (packages/coding-agent/src/mcp/settings.ts:8-12,
// default true), so no flag is passed.
const OmpMCPFile = ".omp/mcp.json"

// OmpMCPConfig is the .omp/mcp.json content for servers: {"mcpServers":
// {name: {type: "stdio", command, args, env}}} (the keys omp reads,
// builtin.ts:132-238), env values as ${NAME}, which omp expands from its
// own environment (expandEnvVarsDeep, discovery/helpers.ts:502-512; an
// unset name stays literal). existing is the repository's own file (nil
// for none): its content is kept and the servers added; a server it
// already defines under the same name is an error.
func OmpMCPConfig(servers []MCPServer, existing []byte) ([]byte, error) {
	return mergeMCPServersFile("omp", OmpMCPFile, servers, existing, func(n string) string { return "${" + n + "}" })
}

// mergeMCPServersFile adds servers to the "mcpServers" object of a CLI's
// project MCP file (existing, nil for none), env values written by ref.
func mergeMCPServersFile(cli, file string, servers []MCPServer, existing []byte, ref func(string) string) ([]byte, error) {
	cfg := map[string]any{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &cfg); err != nil {
			return nil, fmt.Errorf("agent: %s: the repository's %s is not a JSON object: %w", cli, file, err)
		}
	}
	list, _ := cfg["mcpServers"].(map[string]any)
	if list == nil {
		if _, set := cfg["mcpServers"]; set {
			return nil, fmt.Errorf("agent: %s: the repository's %s sets mcpServers to something other than an object", cli, file)
		}
		list = map[string]any{}
	}
	for name, srv := range mcpServersObject(servers, ref) {
		if _, dup := list[name]; dup {
			return nil, fmt.Errorf("agent: %s: the repository's %s already defines an MCP server %q", cli, file, name)
		}
		list[name] = srv
	}
	cfg["mcpServers"] = list
	return marshalJSON(cfg, true)
}

// ErrNoMCPRoute marks a run refused because its backend cannot receive the
// MCP servers its profile needs.
var ErrNoMCPRoute = errors.New("no MCP delivery route")

// AppendCommandArgs appends args to a configured agent command line the
// way the local runners will start it: each quoted for the login shell
// only when it needs to be, or — where there is no shell (Windows without
// bash: directInvocation splits the command on whitespace) — as is, and
// an argument holding whitespace is an error there. The runners put their
// own flags after the command (Codex and Cursor too), so flags added here
// are the CLI's own options.
func AppendCommandArgs(command string, args []string) (string, error) {
	return appendCommandArgs(command, args, loginShell())
}

func appendCommandArgs(command string, args []string, shell string) (string, error) {
	if len(args) == 0 {
		return command, nil
	}
	parts := slices.Grow([]string{strings.TrimSpace(command)}, len(args))
	for _, a := range args {
		if shell != "" {
			parts = append(parts, shellWord(a))
			continue
		}
		if a == "" || strings.ContainsFunc(a, unicode.IsSpace) {
			return "", fmt.Errorf("agent: %q cannot be passed to the agent without a shell (the command is split on whitespace); install Git for Windows' bash", a)
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " "), nil
}
