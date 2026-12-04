package skills

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Oh My Pi (`omp`, https://github.com/can1357/oh-my-pi) support. The layout
// below follows omp's own discovery code; the file references are to that
// repository:
//
//   - project config dir `.omp/`, user config dir `~/.omp/agent/`
//     (packages/utils/src/dirs.ts: CONFIG_DIR_NAME, getAgentDir; a named
//     profile from OMP_PROFILE, else PI_PROFILE, uses
//     `~/.omp/profiles/<name>/agent`; without one, PI_CODING_AGENT_DIR
//     relocates it; PI_CONFIG_DIR renames the `~/.omp` root);
//   - skills `skills/<name>/SKILL.md`, one level, `description` required,
//     `name` defaults to the directory name, `enabled: false` skips it
//     (src/discovery/builtin.ts loadSkills → helpers.ts scanSkillsFromDir);
//   - agents `agents/*.md`, `name` and `description` required, `main` and
//     `sub` reserved (src/task/discovery.ts loadAgentsFromDir,
//     docs/task-agent-discovery.md);
//   - commands `commands/*.md`, named after the file
//     (builtin.ts loadSlashCommands, docs/slash-command-internals.md);
//   - MCP `mcp.json` then `.mcp.json`, Claude-style `{"mcpServers": {...}}`
//     with the transport in `type` (builtin.ts loadMCPServers);
//   - `AGENTS.md`, sticky `RULES.md` and `SYSTEM.md` directly in the config
//     dir (builtin.ts loadContextFiles, loadRules, loadSystemPrompt);
//   - hook modules `hooks/pre/*` and `hooks/post/*`, one per tool, named
//     after the tool (`*` for every tool) (builtin.ts loadHooks).
//
// Read only, like every scanner here: nothing is executed and nothing is
// written. MCP `env` and `headers` values are never read into the inventory.

// providerOmp is the Provider of everything the omp scanner reports.
const providerOmp = "omp"

// Sources of omp entries. They carry the provider (like "user-codex") so the
// dashboard does not label them as Claude's project/user files.
const (
	sourceOmpProject = "project-omp"
	sourceOmpUser    = "user-omp"
)

// ompProfileName is omp's profile name rule (dirs.ts PROFILE_NAME_RE).
var ompProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ompUserAgentDir returns omp's user agent directory for homeDir, resolved
// the way omp's getAgentDir does from the environment. homeDir == ""
// disables the user scan and returns "".
func ompUserAgentDir(homeDir string, lookupEnv func(string) (string, bool)) string {
	if homeDir == "" {
		return ""
	}
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	rootName := ".omp"
	if v, ok := lookupEnv("PI_CONFIG_DIR"); ok && v != "" {
		rootName = v
	}
	root := filepath.Join(homeDir, rootName)

	profile, ok := lookupEnv("OMP_PROFILE")
	if !ok {
		profile, _ = lookupEnv("PI_PROFILE")
	}
	profile = strings.TrimSpace(profile)
	if profile == "default" || profile == "." || profile == ".." || strings.HasSuffix(profile, ".") || !ompProfileName.MatchString(profile) {
		// Empty, the default sentinel, or a name omp itself rejects (it
		// then runs on the default profile).
		profile = ""
	}
	if profile != "" {
		return filepath.Join(root, "profiles", profile, "agent")
	}
	if v, ok := lookupEnv("PI_CODING_AGENT_DIR"); ok && filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return filepath.Join(root, "agent")
}

// ompResult is what scanOmp found.
type ompResult struct {
	Skills       []Skill
	Subagents    []Subagent
	Commands     []SlashCommand
	MCPServers   []MCPServer
	Hooks        []HookEntry
	Instructions []InstructionDoc
	// Watch are the directories and optional files whose mtime gates a
	// rescan (present or not).
	Watch []string
}

// scanOmp reads <projectDir>/.omp and the user agent directory userDir (""
// skips the user scope). A missing directory or file contributes nothing.
//
// homeDir is only compared with projectDir: omp never treats the home
// directory as a project, because `~/.omp` is its user config root.
func scanOmp(projectDir, homeDir, userDir string) (ompResult, error) {
	var res ompResult
	var errs []error
	projectRoot := dirIf(projectDir, ".omp")
	if projectDir != "" && homeDir != "" && filepath.Clean(projectDir) == filepath.Clean(homeDir) {
		projectRoot = ""
	}
	for _, root := range []struct{ dir, source, scope string }{
		{projectRoot, sourceOmpProject, "project"},
		{userDir, sourceOmpUser, "user"},
	} {
		if root.dir == "" {
			continue
		}
		res.Watch = append(res.Watch, root.dir)
		if fi, err := os.Stat(root.dir); err != nil || !fi.IsDir() {
			// Absent (or not a directory): nothing to read, but the
			// watch above notices when it appears.
			continue
		}

		skills, watch, err := walkOmpSkills(filepath.Join(root.dir, "skills"), root.source)
		res.Watch = append(res.Watch, watch...)
		if err != nil {
			errs = append(errs, err)
		}
		res.Skills = append(res.Skills, skills...)

		agentsDir := filepath.Join(root.dir, "agents")
		res.Watch = append(res.Watch, agentsDir)
		agents, err := readOmpAgents(agentsDir, root.source)
		if err != nil {
			errs = append(errs, err)
		}
		res.Subagents = append(res.Subagents, agents...)

		commandsDir := filepath.Join(root.dir, "commands")
		res.Watch = append(res.Watch, commandsDir)
		commands, err := readOmpCommands(commandsDir, root.source)
		if err != nil {
			errs = append(errs, err)
		}
		res.Commands = append(res.Commands, commands...)

		seenMCP := map[string]bool{}
		for _, name := range []string{"mcp.json", ".mcp.json"} {
			path := filepath.Join(root.dir, name)
			res.Watch = append(res.Watch, path)
			servers, err := readMCPServersFromJSON(path, root.source)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, srv := range servers {
				// omp reads mcp.json first; the first definition of a
				// name wins within one scope.
				if seenMCP[srv.Name] {
					continue
				}
				seenMCP[srv.Name] = true
				res.MCPServers = append(res.MCPServers, srv)
			}
		}

		for _, event := range []string{"pre", "post"} {
			dir := filepath.Join(root.dir, "hooks", event)
			res.Watch = append(res.Watch, dir)
			hooks, err := readOmpHooks(dir, event, root.source)
			if err != nil {
				errs = append(errs, err)
			}
			res.Hooks = append(res.Hooks, hooks...)
		}

		for _, name := range []string{"AGENTS.md", "RULES.md", "SYSTEM.md"} {
			path := filepath.Join(root.dir, name)
			res.Watch = append(res.Watch, path)
			if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
				continue // omp ignores a missing or empty file
			}
			if d, ok := readInstructionDoc(path, providerOmp, root.scope); ok {
				res.Instructions = append(res.Instructions, d)
			}
		}
	}
	return res, errors.Join(errs...)
}

func dirIf(base, name string) string {
	if base == "" {
		return ""
	}
	return filepath.Join(base, name)
}

// readDirIfExists lists dir; a missing directory (or a file in its place)
// is empty, not an error.
func readDirIfExists(dir string) ([]os.DirEntry, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !fi.IsDir() {
		return nil, nil
	}
	return os.ReadDir(dir)
}

// ompSkillFrontmatter is the subset of an omp SKILL.md's frontmatter the
// inventory reads (docs/skills.md "SKILL.md frontmatter").
type ompSkillFrontmatter struct {
	Name        string    `yaml:"name"`
	Description string    `yaml:"description"`
	Globs       yaml.Node `yaml:"globs"`
	Enabled     *bool     `yaml:"enabled"`
}

// walkOmpSkills reads <root>/<name>/SKILL.md one level deep (omp does not
// recurse; dot directories are skipped). watch is root plus every skill
// directory, so a SKILL.md added to an existing directory marks the
// inventory stale.
func walkOmpSkills(root, source string) (out []Skill, watch []string, err error) {
	watch = []string{root}
	entries, err := readDirIfExists(root)
	if err != nil {
		return nil, watch, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if fi, statErr := os.Stat(dir); statErr != nil || !fi.IsDir() {
			continue // follows a symlinked skill directory, as omp does
		}
		watch = append(watch, dir)
		if s, ok := parseOmpSkillFile(filepath.Join(dir, "SKILL.md"), e.Name(), source); ok {
			out = append(out, s)
		}
	}
	return out, watch, nil
}

func parseOmpSkillFile(path, dirName, source string) (Skill, bool) {
	body, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("skills: cannot read omp SKILL.md", "path", path, "err", err)
		}
		return Skill{}, false
	}
	front, skillBody, ok := splitFrontmatter(body)
	if !ok {
		// omp requires a description for its own skills, so a file
		// without frontmatter is not loaded.
		return Skill{}, false
	}
	var fm ompSkillFrontmatter
	if err := yaml.Unmarshal(front, &fm); err != nil {
		slog.Warn("skills: malformed omp skill frontmatter", "path", path, "err", err)
		return Skill{}, false
	}
	if fm.Enabled != nil && !*fm.Enabled {
		return Skill{}, false
	}
	if strings.TrimSpace(fm.Description) == "" {
		return Skill{}, false
	}
	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = dirName
	}
	if strings.ContainsAny(name, `/\`) {
		slog.Warn("skills: omp skill name contains a path separator", "path", path)
		return Skill{}, false
	}
	return Skill{
		Name:            name,
		Description:     fm.Description,
		Provider:        providerOmp,
		Source:          source,
		FilePath:        path,
		ApproxTokens:    len(body) / 4,
		TriggerPatterns: parseAgentTools(fm.Globs),
		bodyText:        string(skillBody),
	}, true
}

// ompAgentFrontmatter is the subset of an omp task agent's frontmatter the
// inventory reads. `model` is one selector, a CSV list or a YAML list
// (docs/task-agent-discovery.md "Agent definition shape").
type ompAgentFrontmatter struct {
	Name        string    `yaml:"name"`
	Description string    `yaml:"description"`
	Tools       yaml.Node `yaml:"tools"`
	Model       yaml.Node `yaml:"model"`
}

// readOmpAgents reads the *.md files directly in dir, in file name order.
func readOmpAgents(dir, source string) ([]Subagent, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []Subagent
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		body, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("skills: cannot read omp agent file", "path", path, "err", err)
			continue
		}
		front, _, ok := splitFrontmatter(body)
		if !ok {
			continue
		}
		var fm ompAgentFrontmatter
		if err := yaml.Unmarshal(front, &fm); err != nil {
			slog.Warn("skills: malformed omp agent frontmatter", "path", path, "err", err)
			continue
		}
		name := strings.TrimSpace(fm.Name)
		if name == "" || strings.TrimSpace(fm.Description) == "" {
			continue
		}
		if reserved := strings.ToLower(name); reserved == "main" || reserved == "sub" {
			continue
		}
		out = append(out, Subagent{
			Name:         name,
			Description:  fm.Description,
			Tools:        parseAgentTools(fm.Tools),
			Model:        strings.Join(parseAgentTools(fm.Model), ", "),
			Provider:     providerOmp,
			Source:       source,
			FilePath:     path,
			ApproxTokens: len(body) / 4,
		})
	}
	return out, nil
}

// readOmpCommands reads the *.md files directly in dir. A command's
// description is its frontmatter `description`, else its first non-empty
// body line cut to 60 characters (docs/slash-command-internals.md
// "Materialization to runtime FileSlashCommand").
func readOmpCommands(dir, source string) ([]SlashCommand, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []SlashCommand
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		body, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("skills: cannot read omp command", "path", path, "err", err)
			continue
		}
		cmd := SlashCommand{
			Name:         strings.TrimSuffix(e.Name(), ".md"),
			Provider:     providerOmp,
			Source:       source,
			FilePath:     path,
			ApproxTokens: len(body) / 4,
		}
		text := body
		if front, rest, ok := splitFrontmatter(body); ok {
			text = rest
			var fm struct {
				Description string `yaml:"description"`
			}
			if err := yaml.Unmarshal(front, &fm); err != nil {
				slog.Warn("skills: malformed omp command frontmatter", "path", path, "err", err)
			} else {
				cmd.Description = strings.TrimSpace(fm.Description)
			}
		}
		if cmd.Description == "" {
			cmd.Description = firstLineDescription(string(text))
		}
		out = append(out, cmd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// firstLineDescription is omp's fallback command description: the first
// non-empty line, cut to 60 characters with "...".
func firstLineDescription(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > 60 {
			return string(r[:60]) + "..."
		}
		return line
	}
	return ""
}

// readOmpHooks lists the hook modules in one hooks/<event> directory. The
// module's base name is the tool it applies to (`*` for every tool); the
// module is code, not prompt text, so it costs no context tokens.
func readOmpHooks(dir, event, source string) ([]HookEntry, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []HookEntry
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || (!e.Type().IsRegular() && e.Type()&fs.ModeSymlink == 0) {
			continue
		}
		tool := name
		if i := strings.LastIndex(name, "."); i > 0 {
			tool = name[:i]
		}
		out = append(out, HookEntry{
			Event:    event,
			Matcher:  tool,
			Command:  filepath.Join(dir, name),
			Provider: providerOmp,
			Source:   source,
		})
	}
	return out, nil
}
