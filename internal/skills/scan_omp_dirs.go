package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// The per-directory readers scanOmp runs over the project's and the user's
// omp config directories.

// readOmpContextFiles reads AGENTS.md, the sticky RULES.md, SYSTEM.md and
// SYSTEM_TEMPLATE.md directly in dir. A missing or empty file contributes
// nothing (omp ignores both; a whitespace-only template too).
func (res *ompResult) readOmpContextFiles(dir, scope string) {
	for _, name := range []string{"AGENTS.md", "RULES.md", "SYSTEM.md", "SYSTEM_TEMPLATE.md"} {
		path := filepath.Join(dir, name)
		res.Watch = append(res.Watch, path)
		fi, err := os.Stat(path)
		if err != nil || fi.Size() == 0 {
			continue
		}
		if name == "SYSTEM_TEMPLATE.md" {
			if body, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(body)) == "" {
				continue
			}
		}
		if d, ok := readInstructionDoc(path, providerOmp, scope); ok {
			res.Instructions = append(res.Instructions, d)
		}
	}
}

// readOmpConfigDir reads the kinds omp takes from the cwd's `.omp` and the
// user agent directory only (getConfigDirs): commands, MCP files, hooks,
// rules, prompts, custom tools and extension modules.
func (res *ompResult) readOmpConfigDir(dir, scope, source, projectDir, homeDir string) error {
	var errs []error
	collect := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	commandsDir := filepath.Join(dir, "commands")
	res.Watch = append(res.Watch, commandsDir)
	commands, err := readOmpCommands(commandsDir, source)
	collect(err)
	res.Commands = append(res.Commands, commands...)

	seenMCP := map[string]bool{}
	for _, name := range []string{"mcp.json", ".mcp.json"} {
		path := filepath.Join(dir, name)
		res.Watch = append(res.Watch, path)
		servers, err := readMCPServersFromJSON(path, source)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, srv := range servers {
			// omp reads mcp.json first; the first definition of a name
			// wins within one scope.
			if seenMCP[srv.Name] {
				continue
			}
			seenMCP[srv.Name] = true
			res.MCPServers = append(res.MCPServers, srv)
		}
	}

	for _, event := range []string{"pre", "post"} {
		hooksDir := filepath.Join(dir, "hooks", event)
		res.Watch = append(res.Watch, hooksDir)
		hooks, err := readOmpHooks(hooksDir, event, source)
		collect(err)
		res.Hooks = append(res.Hooks, hooks...)
	}

	rulesDir := filepath.Join(dir, "rules")
	res.Watch = append(res.Watch, rulesDir)
	rules, err := readOmpRules(rulesDir, source)
	collect(err)
	res.Rules = append(res.Rules, rules...)

	promptsDir := filepath.Join(dir, "prompts")
	res.Watch = append(res.Watch, promptsDir)
	prompts, err := readOmpPrompts(promptsDir, source)
	collect(err)
	res.Prompts = append(res.Prompts, prompts...)

	toolsDir := filepath.Join(dir, "tools")
	res.Watch = append(res.Watch, toolsDir)
	tools, err := readOmpTools(toolsDir, source)
	collect(err)
	res.Tools = append(res.Tools, tools...)

	extensions, watch, err := readOmpExtensions(dir, scope, source, projectDir, homeDir)
	res.Watch = append(res.Watch, watch...)
	collect(err)
	res.Extensions = append(res.Extensions, extensions...)
	return errors.Join(errs...)
}
