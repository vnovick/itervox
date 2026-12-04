package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// `itervox init --from-omp` reads an Oh My Pi (omp,
// github.com/can1357/oh-my-pi) configuration. Everything here only reads,
// and only the files listed below; omp's sessions, `agent.db`, logins and
// credentials are never opened. The layout follows omp's own docs (paths in
// that repository):
//
//   - project config dir `<project>/.omp/`, user agent dir `~/.omp/agent/`;
//     a named profile (OMP_PROFILE, else PI_PROFILE) uses
//     `~/.omp/profiles/<name>/agent`, PI_CODING_AGENT_DIR relocates the
//     default profile's agent dir, PI_CONFIG_DIR renames `~/.omp`
//     (docs/settings.md "Where settings live", packages/utils/src/dirs.ts);
//   - settings `config.yml` (or an existing `config.yaml`) in either dir;
//     project values win, objects deep-merge and arrays replace
//     (docs/settings.md "Precedence");
//   - task agents `agents/*.md`: frontmatter `name` and `description`
//     required, `main`/`sub` reserved, `model` one selector, a CSV list or a
//     YAML list (docs/task-agent-discovery.md "Agent definition shape");
//     the project definition of a name wins over the user's;
//   - slash commands `commands/*.md`, named after the file, described by
//     frontmatter `description` or else the first body line
//     (docs/slash-command-internals.md);
//   - `modelRoles.<role>` values are model selectors, `@role` references or
//     comma lists (docs/models.md "Role aliases and settings");
//   - `tools.approvalMode` and `tools.restrictedFolders`
//     (docs/approval-mode.md).
//
// The parsing is a small local copy of the shapes the skills inventory reads
// (internal/skills, branch skills/omp-inventory); this command does not
// depend on that package.

// ompAgentDef is one omp task agent file.
type ompAgentDef struct {
	Name        string
	Description string
	Model       string // the first selector of `model`, as written
	Body        string
	Path        string
	// Unmapped are frontmatter keys the import does not carry over.
	Unmapped []string
}

// ompCommandDef is one omp slash-command file.
type ompCommandDef struct {
	Name        string
	Description string
	Body        string
	Path        string
}

// ompSettings is the part of omp's merged config.yml the import reads.
// Nothing else in the file is kept (it may hold credentials).
type ompSettings struct {
	ModelRoles   map[string]string
	ApprovalMode string
	// RestrictedFolders are as written; a relative one resolves against
	// the session's working directory, which for an itervox run is the
	// project.
	RestrictedFolders []string
	// Files are the config files read, lowest layer first.
	Files []string
}

// ompInput is everything read from omp's directories.
type ompInput struct {
	ProjectDir string // <project>/.omp, "" when absent
	UserDir    string // omp's user agent dir with --omp-user, "" otherwise
	Agents     []ompAgentDef
	Commands   []ompCommandDef
	Settings   ompSettings
	// HasMCP / HasSkills: omp has MCP servers or skills configured in a
	// directory that was read (reported, never copied).
	HasMCP    bool
	HasSkills bool
	Warnings  []string
}

// ompProfileNameRe is omp's profile name rule (dirs.ts PROFILE_NAME_RE).
var ompProfileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ompUserAgentDir returns omp's user agent directory for homeDir, resolved
// from the environment the way omp's getAgentDir does.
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
	if profile == "default" || profile == "." || profile == ".." || strings.HasSuffix(profile, ".") || !ompProfileNameRe.MatchString(profile) {
		profile = "" // the default profile, or a name omp itself rejects
	}
	if profile != "" {
		return filepath.Join(root, "profiles", profile, "agent")
	}
	if v, ok := lookupEnv("PI_CODING_AGENT_DIR"); ok && filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return filepath.Join(root, "agent")
}

// isDir reports whether path is an existing directory.
func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// readOmpInput reads the project's .omp (unless projectRoot is the home
// directory, which omp never treats as a project) and, when userDir is not
// "", omp's user agent dir.
func readOmpInput(projectRoot, homeDir, userDir string) (ompInput, error) {
	var in ompInput
	projectOmp := filepath.Join(projectRoot, ".omp")
	if homeDir != "" && filepath.Clean(projectRoot) == filepath.Clean(homeDir) {
		projectOmp = ""
	}
	if projectOmp != "" && isDir(projectOmp) {
		in.ProjectDir = projectOmp
	}
	if userDir != "" && isDir(userDir) {
		in.UserDir = userDir
	}
	if in.ProjectDir == "" && in.UserDir == "" {
		where := filepath.Join(projectRoot, ".omp")
		if userDir != "" {
			where += " or " + userDir
		}
		return in, fmt.Errorf("no Oh My Pi (omp) configuration found (%s does not exist)", where)
	}

	// User first, then project: a project agent or command of the same name
	// replaces the user's, and project settings win.
	seenAgent := map[string]int{}
	seenCommand := map[string]int{}
	var settingsLayers []map[string]any
	for _, dir := range []string{in.UserDir, in.ProjectDir} {
		if dir == "" {
			continue
		}
		agents, warns := readOmpAgentDefs(filepath.Join(dir, "agents"))
		in.Warnings = append(in.Warnings, warns...)
		for _, a := range agents {
			key := strings.ToLower(a.Name)
			if i, ok := seenAgent[key]; ok {
				in.Agents[i] = a
				continue
			}
			seenAgent[key] = len(in.Agents)
			in.Agents = append(in.Agents, a)
		}
		commands, warns := readOmpCommandDefs(filepath.Join(dir, "commands"))
		in.Warnings = append(in.Warnings, warns...)
		for _, c := range commands {
			if i, ok := seenCommand[c.Name]; ok {
				in.Commands[i] = c
				continue
			}
			seenCommand[c.Name] = len(in.Commands)
			in.Commands = append(in.Commands, c)
		}
		layer, file, err := readOmpConfigFile(dir)
		if err != nil {
			return in, err
		}
		if layer != nil {
			settingsLayers = append(settingsLayers, layer)
			in.Settings.Files = append(in.Settings.Files, file)
		}
		for _, name := range []string{"mcp.json", ".mcp.json"} {
			if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
				in.HasMCP = true
			}
		}
		if entries, err := os.ReadDir(filepath.Join(dir, "skills")); err == nil && len(entries) > 0 {
			in.HasSkills = true
		}
	}
	in.Settings = mergeOmpSettings(settingsLayers, in.Settings.Files)
	sort.SliceStable(in.Agents, func(i, j int) bool { return in.Agents[i].Name < in.Agents[j].Name })
	sort.SliceStable(in.Commands, func(i, j int) bool { return in.Commands[i].Name < in.Commands[j].Name })
	return in, nil
}

// utf8BOM is the byte order mark an editor may put first in a file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// splitOmpFrontmatter splits a Markdown file into its YAML frontmatter and
// body. ok is false when the file has no (closed) frontmatter.
func splitOmpFrontmatter(data []byte) (front []byte, body string, ok bool) {
	text := strings.ReplaceAll(string(bytes.TrimPrefix(data, utf8BOM)), "\r\n", "\n")
	rest, found := strings.CutPrefix(text, "---\n")
	if !found {
		return nil, text, false
	}
	if strings.HasPrefix(rest, "---") {
		// Empty frontmatter.
		_, after, _ := strings.Cut(rest, "\n")
		return []byte{}, after, true
	}
	head, tail, closed := strings.Cut(rest, "\n---")
	if !closed {
		return nil, text, false
	}
	_, body, _ = strings.Cut(tail, "\n")
	return []byte(head), body, true
}

// mdFiles lists the *.md files directly in dir (not recursing), sorted. A
// missing directory has none.
func mdFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	sort.Strings(out)
	return out, nil
}

// ompAgentKnownKeys are the agent frontmatter keys the import uses.
var ompAgentKnownKeys = map[string]bool{"name": true, "description": true, "model": true}

// readOmpAgentDefs reads omp task agents from dir. A file omp would not
// load (no frontmatter, no name or description, a reserved name) is skipped
// with a warning.
func readOmpAgentDefs(dir string) ([]ompAgentDef, []string) {
	files, err := mdFiles(dir)
	if err != nil {
		return nil, []string{fmt.Sprintf("cannot list %s: %v", dir, err)}
	}
	var out []ompAgentDef
	var warns []string
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			warns = append(warns, fmt.Sprintf("cannot read %s: %v", path, err))
			continue
		}
		front, body, ok := splitOmpFrontmatter(data)
		if !ok {
			warns = append(warns, fmt.Sprintf("%s has no frontmatter; omp does not load it, skipped", path))
			continue
		}
		var fm map[string]any
		if err := yaml.Unmarshal(front, &fm); err != nil {
			warns = append(warns, fmt.Sprintf("%s: malformed frontmatter, skipped: %v", path, err))
			continue
		}
		name, _ := fm["name"].(string)
		desc, _ := fm["description"].(string)
		name, desc = strings.TrimSpace(name), strings.TrimSpace(desc)
		if name == "" || desc == "" {
			warns = append(warns, fmt.Sprintf("%s has no name or description; omp does not load it, skipped", path))
			continue
		}
		if l := strings.ToLower(name); l == "main" || l == "sub" {
			warns = append(warns, fmt.Sprintf("%s uses the reserved name %q; omp does not load it, skipped", path, name))
			continue
		}
		def := ompAgentDef{Name: name, Description: desc, Model: firstModelSelector(fm["model"]), Body: strings.TrimSpace(body), Path: path}
		for k := range fm {
			if !ompAgentKnownKeys[k] {
				def.Unmapped = append(def.Unmapped, k)
			}
		}
		sort.Strings(def.Unmapped)
		out = append(out, def)
	}
	return out, warns
}

// firstModelSelector returns the first selector of an agent's `model`: one
// string, a CSV string or a YAML list. omp tries them in order; itervox
// passes one --model.
func firstModelSelector(v any) string {
	switch m := v.(type) {
	case string:
		first, _, _ := strings.Cut(m, ",")
		return strings.TrimSpace(first)
	case []any:
		for _, item := range m {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return firstModelSelector(s)
			}
		}
	}
	return ""
}

// readOmpCommandDefs reads omp slash commands from dir.
func readOmpCommandDefs(dir string) ([]ompCommandDef, []string) {
	files, err := mdFiles(dir)
	if err != nil {
		return nil, []string{fmt.Sprintf("cannot list %s: %v", dir, err)}
	}
	var out []ompCommandDef
	var warns []string
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			warns = append(warns, fmt.Sprintf("cannot read %s: %v", path, err))
			continue
		}
		cmd := ompCommandDef{Name: strings.TrimSuffix(filepath.Base(path), ".md"), Path: path}
		front, body, ok := splitOmpFrontmatter(data)
		cmd.Body = strings.TrimSpace(body)
		if ok {
			var fm map[string]any
			if err := yaml.Unmarshal(front, &fm); err != nil {
				warns = append(warns, fmt.Sprintf("%s: malformed frontmatter, description taken from the body: %v", path, err))
			} else if d, isStr := fm["description"].(string); isStr {
				cmd.Description = strings.TrimSpace(d)
			}
		}
		if cmd.Description == "" {
			cmd.Description = firstLineDescription(cmd.Body)
		}
		out = append(out, cmd)
	}
	return out, warns
}

// firstLineDescription is omp's fallback command description: the first
// non-empty body line, cut to 60 characters with "..."
// (docs/slash-command-internals.md).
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

// readOmpConfigFile decodes dir/config.yml (or config.yaml). A missing file
// is (nil, "", nil).
func readOmpConfigFile(dir string) (map[string]any, string, error) {
	for _, name := range []string{"config.yml", "config.yaml"} {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, "", fmt.Errorf("read %s: %w", path, err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(data, &m); err != nil {
			return nil, "", fmt.Errorf("parse %s: %w", path, err)
		}
		if m == nil {
			m = map[string]any{}
		}
		return m, path, nil
	}
	return nil, "", nil
}

// mergeOmpSettings keeps the three settings the import reads from the
// config layers (lowest first): modelRoles merge per role, the approval mode
// and the restricted folders are taken from the last layer that sets them.
func mergeOmpSettings(layers []map[string]any, files []string) ompSettings {
	s := ompSettings{ModelRoles: map[string]string{}, Files: files}
	for _, layer := range layers {
		if roles, ok := layer["modelRoles"].(map[string]any); ok {
			for role, v := range roles {
				if str, isStr := v.(string); isStr && strings.TrimSpace(str) != "" {
					s.ModelRoles[role] = strings.TrimSpace(str)
				}
			}
		}
		tools, _ := layer["tools"].(map[string]any)
		if mode, ok := tools["approvalMode"].(string); ok && strings.TrimSpace(mode) != "" {
			s.ApprovalMode = strings.TrimSpace(mode)
		}
		if list, ok := tools["restrictedFolders"].([]any); ok {
			s.RestrictedFolders = nil
			for _, item := range list {
				if str, isStr := item.(string); isStr && strings.TrimSpace(str) != "" {
					s.RestrictedFolders = append(s.RestrictedFolders, strings.TrimSpace(str))
				}
			}
		}
	}
	return s
}
