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

	"github.com/vnovick/itervox/internal/logging"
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
//     after the tool (`*` for every tool) (builtin.ts loadHooks);
//   - `SYSTEM_TEMPLATE.md` next to SYSTEM.md (builtin.ts loadSystemPrompt;
//     an empty template is ignored);
//   - custom tools `tools/*`, extension modules `extensions/` plus
//     settings.json `extensions`, rule files `rules/*.md|mdc`, prompt
//     templates `prompts/*.md` (builtin.ts loadTools,
//     loadExtensionModules, loadRules, loadPrompts; scan_omp_code.go);
//   - marketplace plugin registries `~/.omp/plugins/installed_plugins.json`
//     and the project's (docs/marketplace.md "On-disk layout").
//
// Which project directories each kind is read from (the cwd's `.omp`, every
// ancestor's, or the nearest one) is in scan_omp_walk.go.
//
// Read only, like every scanner here: nothing is executed or imported and
// nothing is written. MCP `env` and `headers` values are never read into
// the inventory; tools and extensions are listed by name and path only.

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

// ompUser is omp's user scope: Root is the config root (`~/.omp`, renamed by
// PI_CONFIG_DIR; dirs.ts getBaseConfigRoot) that holds `plugins/`, AgentDir
// the active agent directory. Both are "" without a home directory.
type ompUser struct {
	Root     string
	AgentDir string
}

// resolveOmpUser resolves omp's user root and agent directory for homeDir
// from the environment (lookupEnv nil means os.LookupEnv). cwd is the
// working directory a relative PI_CODING_AGENT_DIR resolves against (omp's
// path.resolve, dirs.ts): the project directory, as for extension paths.
func resolveOmpUser(homeDir, cwd string, lookupEnv func(string) (string, bool)) ompUser {
	if homeDir == "" {
		return ompUser{}
	}
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	rootName := ".omp"
	if v, ok := lookupEnv("PI_CONFIG_DIR"); ok && v != "" {
		rootName = v
	}
	root := filepath.Join(homeDir, rootName)
	return ompUser{Root: root, AgentDir: ompAgentDirUnder(root, cwd, lookupEnv)}
}

// ompAgentDirUnder is getAgentDir under the config root root. A relative
// PI_CODING_AGENT_DIR is joined to cwd, the way internal/agent and
// internal/extsessions resolve it; without a cwd it is ignored.
func ompAgentDirUnder(root, cwd string, lookupEnv func(string) (string, bool)) string {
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
	if v, ok := lookupEnv("PI_CODING_AGENT_DIR"); ok && v != "" {
		if filepath.IsAbs(v) {
			return filepath.Clean(v)
		}
		if cwd != "" {
			return filepath.Join(cwd, v)
		}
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
	Rules        []RuleFile
	Prompts      []Prompt
	Tools        []CustomTool
	Extensions   []Extension
	Plugins      []Plugin
	// Watch are the directories and optional files whose mtime gates a
	// rescan (present or not).
	Watch []string
}

// scanOmp reads omp's project config for projectDir (the directories
// resolveOmpWalk picks: the cwd's `.omp`, every ancestor's skills, the
// nearest context files) and the user scope user (an empty AgentDir skips
// it). A missing directory or file contributes nothing.
//
// homeDir bounds the project walk: omp never treats the home directory as
// a project, because `~/.omp` is its user config root.
func scanOmp(projectDir, homeDir string, user ompUser) (ompResult, error) {
	var res ompResult
	var errs []error
	collect := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	walk := resolveOmpWalk(projectDir, homeDir, user)
	res.Watch = append(res.Watch, walk.Watch...)

	// Project skills: every ancestor's .omp/skills, closest first.
	for _, dir := range walk.SkillDirs {
		skills, watch, err := walkOmpSkills(dir, sourceOmpProject)
		res.Watch = append(res.Watch, watch...)
		collect(err)
		res.Skills = append(res.Skills, skills...)
	}
	// Project agents: the nearest .omp/agents.
	if walk.AgentsDir != "" {
		res.Watch = append(res.Watch, walk.AgentsDir)
		agents, err := readOmpAgents(walk.AgentsDir, sourceOmpProject)
		collect(err)
		res.Subagents = append(res.Subagents, agents...)
	}
	// Project context files: the nearest non-empty .omp only.
	if walk.Nearest != "" {
		res.readOmpContextFiles(walk.Nearest, "project")
	}
	// Everything else: the cwd's .omp only.
	if walk.Cwd != "" {
		res.Watch = append(res.Watch, walk.Cwd)
		if isDir(walk.Cwd) {
			collect(res.readOmpConfigDir(walk.Cwd, "project", sourceOmpProject, projectDir, homeDir))
		}
	}

	if user.AgentDir != "" {
		res.Watch = append(res.Watch, user.AgentDir)
		if isDir(user.AgentDir) {
			skills, watch, err := walkOmpSkills(filepath.Join(user.AgentDir, "skills"), sourceOmpUser)
			res.Watch = append(res.Watch, watch...)
			collect(err)
			res.Skills = append(res.Skills, skills...)

			agentsDir := filepath.Join(user.AgentDir, "agents")
			res.Watch = append(res.Watch, agentsDir)
			agents, err := readOmpAgents(agentsDir, sourceOmpUser)
			collect(err)
			res.Subagents = append(res.Subagents, agents...)

			res.readOmpContextFiles(user.AgentDir, "user")
			collect(res.readOmpConfigDir(user.AgentDir, "user", sourceOmpUser, projectDir, homeDir))
		}
	}

	// Marketplace plugin registries: the user's, then the project's.
	userRegistry := ""
	if user.Root != "" {
		userRegistry = ompRegistryIn(user.Root)
		res.Watch = append(res.Watch, userRegistry)
		plugins, err := readOmpPluginRegistry(userRegistry, sourceOmpUser)
		collect(err)
		res.Plugins = append(res.Plugins, plugins...)
	}
	if walk.PluginRegistry != "" && walk.PluginRegistry != userRegistry {
		res.Watch = append(res.Watch, walk.PluginRegistry)
		plugins, err := readOmpPluginRegistry(walk.PluginRegistry, sourceOmpProject)
		collect(err)
		res.Plugins = append(res.Plugins, plugins...)
	}
	return res, errors.Join(errs...)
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
		Description:     ompDescription(fm.Description),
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
			Description:  ompDescription(fm.Description),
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
				cmd.Description = ompDescription(fm.Description)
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

// ompDescription is the description the inventory serves for text taken
// from an omp file's frontmatter: trimmed and passed through
// logging.RedactString, because GET /api/v1/skills/inventory is a
// viewer-scope route and the files are free text a person may have pasted a
// token into.
func ompDescription(s string) string {
	return logging.RedactString(strings.TrimSpace(s))
}

// firstLineDescription is omp's fallback command description: the first
// non-empty line, cut to 60 characters with "...". The line is body text
// (often a command line with a credential in it), so it is redacted before
// it is cut: a secret cut in half no longer matches a redaction pattern.
func firstLineDescription(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = logging.RedactString(line)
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
