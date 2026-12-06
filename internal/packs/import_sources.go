package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
)

// Source formats `pack import` reads (design §9).
const (
	SourceClaudePlugin  = "claude-plugin"
	SourceClaudeProject = "claude-project"
	SourceCodexSkills   = "codex-skills"
	SourceAgentsMD      = "agents-md"
	SourceCursorRules   = "cursor-rules"
	SourceOpenCode      = "opencode"
)

// importMCPServer is a neutral MCP server definition being imported.
type importMCPServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}

func (im *importer) source(s string) {
	if !slices.Contains(im.out.Sources, s) {
		im.out.Sources = append(im.out.Sources, s)
	}
}

// importMarkers are the paths detect() looks for under an import root.
var importMarkers = []string{
	".claude-plugin/plugin.json", ".claude", ".mcp.json", ".agents/skills", ".codex",
	"AGENTS.md", ".cursor", ".opencode", "opencode.json", "opencode.jsonc",
}

// hasImportSource reports whether dir holds anything detect() reads: an
// extracted zip whose root does is never unwrapped (zipRoot).
func hasImportSource(dir string) bool {
	for _, m := range importMarkers {
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(m))); err == nil {
			return true
		}
	}
	return false
}

// detect finds and converts every source format under the import root.
func (im *importer) detect() {
	r := im.root
	mcp := filepath.Join(r, ".mcp.json")
	if isFile(filepath.Join(r, ".claude-plugin", "plugin.json")) {
		im.source(SourceClaudePlugin)
		im.claudePlugin(r)
		mcp = "" // the plugin's, read above
	}
	if isDir(filepath.Join(r, ".claude")) || isFile(mcp) {
		if im.claudeTree(filepath.Join(r, ".claude"), "claude", mcp) {
			im.source(SourceClaudeProject)
		}
	}
	for _, d := range []string{filepath.Join(r, ".agents", "skills"), filepath.Join(r, ".codex", "skills")} {
		if isDir(d) && im.skillsDir(d) {
			im.source(SourceCodexSkills)
		}
	}
	if isDir(filepath.Join(r, ".codex", "agents")) {
		im.dropped(".codex/agents: Codex agent .toml files are not imported (no TOML reader); recreate them as profiles")
	}
	if isFile(filepath.Join(r, ".codex", "config.toml")) {
		im.dropped(".codex/config.toml: [mcp_servers] in TOML are not imported; add them to mcp.jsonc by hand")
	}
	if data, err := os.ReadFile(filepath.Join(r, "AGENTS.md")); err == nil && strings.TrimSpace(string(data)) != "" {
		im.source(SourceAgentsMD)
		im.agentsMD = string(data)
	}
	if isDir(filepath.Join(r, ".cursor", "rules")) {
		if im.cursorRules(filepath.Join(r, ".cursor", "rules")) {
			im.source(SourceCursorRules)
		}
	}
	for _, h := range []string{".cursor/hooks.json", ".codex/hooks.json", ".claude/settings.json"} {
		if isFile(filepath.Join(r, filepath.FromSlash(h))) {
			im.dropped("%s: hooks and settings are never imported (a pack cannot install hooks)", h)
		}
	}
	if isDir(filepath.Join(r, ".opencode")) || isFile(filepath.Join(r, "opencode.json")) || isFile(filepath.Join(r, "opencode.jsonc")) {
		// A format counts as found when it imported something.
		n := len(im.out.Imported)
		im.openCode(r)
		if len(im.out.Imported) > n {
			im.source(SourceOpenCode)
		}
	}
	for _, f := range []string{"README.md", "LICENSE", "LICENSE.md", "CHANGELOG.md"} {
		if data, err := os.ReadFile(filepath.Join(r, f)); err == nil && len(im.out.Sources) > 0 {
			im.put(f, data, f)
		}
	}
}

// pluginJSON is the part of .claude-plugin/plugin.json the import reads.
type pluginJSON struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	License     string          `json:"license"`
	Author      json.RawMessage `json:"author"`
	MCPServers  json.RawMessage `json:"mcpServers"`
	Hooks       json.RawMessage `json:"hooks"`
	Commands    json.RawMessage `json:"commands"`
	Agents      json.RawMessage `json:"agents"`
	Skills      json.RawMessage `json:"skills"`
}

// claudePlugin converts a Claude Code plugin (design §9 table).
func (im *importer) claudePlugin(r string) {
	raw, err := os.ReadFile(filepath.Join(r, ".claude-plugin", "plugin.json"))
	if err != nil {
		im.dropped(".claude-plugin/plugin.json: %v", err)
		return
	}
	var pj pluginJSON
	if err := json.Unmarshal(raw, &pj); err != nil {
		im.dropped(".claude-plugin/plugin.json: %v", err)
		return
	}
	m := &im.manifest
	if s := slug(pj.Name); s != "" && im.opts.Name == "" {
		m.Name = "imported/" + s
	}
	m.Title, m.Description, m.Version, m.License = pj.Name, pj.Description, pj.Version, pj.License
	if a := pluginAuthor(pj.Author); a != "" {
		m.Authors = []string{a}
	}
	im.imported("manifest name, version, description and author ← .claude-plugin/plugin.json")
	for key, v := range map[string]json.RawMessage{"commands": pj.Commands, "agents": pj.Agents, "skills": pj.Skills} {
		if len(v) > 0 {
			im.dropped("plugin.json %s: custom component paths are not followed; only the default %s/ folder is read", key, key)
		}
	}
	if len(pj.Hooks) > 0 || isDir(filepath.Join(r, "hooks")) {
		im.dropped("hooks (plugin.json hooks, hooks/): a pack cannot install hooks")
	}
	im.claudeTree(r, "claude", filepath.Join(r, ".mcp.json"))
	if len(pj.MCPServers) > 0 {
		var inline map[string]json.RawMessage
		if json.Unmarshal(pj.MCPServers, &inline) == nil {
			im.mcpObject(inline, "plugin.json mcpServers")
		} else {
			var rel string
			if json.Unmarshal(pj.MCPServers, &rel) == nil {
				im.mcpFile(filepath.Join(r, filepath.FromSlash(rel)))
			}
		}
	}
}

func pluginAuthor(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var a struct{ Name, Email string }
	if json.Unmarshal(raw, &a) == nil && a.Name != "" {
		if a.Email != "" {
			return a.Name + " <" + a.Email + ">"
		}
		return a.Name
	}
	return ""
}

// claudeTree reads agents/*.md, skills/*/SKILL.md and commands/*.md under
// base (a plugin root or a project's .claude), and the MCP file mcp. It
// reports whether it found anything.
func (im *importer) claudeTree(base, backend, mcp string) bool {
	found := false
	for _, f := range globSorted(filepath.Join(base, "agents"), "*.md") {
		found = true
		im.agentFile(f, backend)
	}
	if im.skillsDir(filepath.Join(base, "skills")) {
		found = true
	}
	for _, f := range globSorted(filepath.Join(base, "commands"), "*.md") {
		found = true
		im.commandFile(f)
	}
	if isFile(mcp) {
		found = true
		im.mcpFile(mcp)
	}
	return found
}

func globSorted(dir, pattern string) []string {
	matches, _ := filepath.Glob(filepath.Join(dir, pattern))
	slices.Sort(matches)
	return matches
}

// skillsDir imports every <dir>/<name>/SKILL.md folder.
func (im *importer) skillsDir(dir string) bool {
	found := false
	for _, f := range globSorted(dir, filepath.Join("*", "SKILL.md")) {
		found = true
		im.addSkill(filepath.Dir(f), im.relTo(filepath.Dir(f)))
	}
	return found
}

// agentFrontMatter is the front matter of a Markdown subagent file
// (Claude Code, Cursor, OpenCode, omp).
type agentFrontMatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Model       string `yaml:"model"`
}

// agentFile turns a Markdown subagent into a profile.
func (im *importer) agentFile(p, backend string) {
	data, err := os.ReadFile(p)
	if err != nil {
		im.dropped("%s: %v", im.relTo(p), err)
		return
	}
	front, body, _ := config.SplitMarkdownFrontMatter(data)
	var fm agentFrontMatter
	var extra map[string]any
	if len(front) > 0 {
		if err := yaml.Unmarshal(front, &fm); err != nil {
			im.dropped("%s: front matter: %v", im.relTo(p), err)
			return
		}
		_ = yaml.Unmarshal(front, &extra)
	}
	name := cmpOr(fm.Name, strings.TrimSuffix(filepath.Base(p), ".md"))
	model := strings.TrimSpace(fm.Model)
	if model == "inherit" {
		model = ""
	}
	im.addProfile(name, fm.Description, string(body), backend, model, im.relTo(p))
	var ignored []string
	for k := range extra {
		if k != "name" && k != "description" && k != "model" {
			ignored = append(ignored, k)
		}
	}
	if len(ignored) > 0 {
		slices.Sort(ignored)
		im.dropped("%s: %s not imported (the pack's envelope and the backend's own settings apply)", im.relTo(p), strings.Join(ignored, ", "))
	}
}

// commandFile turns a slash command into a playbook.
func (im *importer) commandFile(p string) {
	data, err := os.ReadFile(p)
	if err != nil {
		im.dropped("%s: %v", im.relTo(p), err)
		return
	}
	front, body, _ := config.SplitMarkdownFrontMatter(data)
	var fm struct {
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal(front, &fm); err != nil {
		im.dropped("%s: front matter not read (%v); the playbook has no description from it", im.relTo(p), err)
	}
	im.addPlaybook(strings.TrimSuffix(filepath.Base(p), ".md"), fm.Description, string(body), im.relTo(p))
}

// cursorRules turns .cursor/rules/**/*.mdc into rules.json entries and
// reports whether there was any.
func (im *importer) cursorRules(dir string) bool {
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			im.dropped("%s: %v", im.relTo(p), err)
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(p, ".mdc") {
			files = append(files, p)
		}
		return nil
	})
	slices.Sort(files)
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			im.dropped("%s: %v", im.relTo(p), err)
			continue
		}
		front, body, _ := config.SplitMarkdownFrontMatter(data)
		var fm struct {
			Description string `yaml:"description"`
			Globs       any    `yaml:"globs"`
		}
		if err := yaml.Unmarshal(front, &fm); err != nil {
			im.dropped("%s: front matter not read (%v); the rule has no description or globs from it", im.relTo(p), err)
		}
		desc := strings.TrimSpace(fm.Description)
		if g := fmt.Sprint(fm.Globs); fm.Globs != nil && g != "" && g != "[]" {
			im.note("%s: globs %s are not kept; the rule applies to every run", im.relTo(p), g)
		}
		im.addRule(strings.TrimSuffix(filepath.Base(p), ".mdc"), string(body), desc, im.relTo(p))
	}
	return len(files) > 0
}

// openCode converts .opencode/{agents,commands,skills} and opencode.json's
// mcp servers.
func (im *importer) openCode(r string) {
	base := filepath.Join(r, ".opencode")
	for _, d := range []string{"agents", "agent"} {
		for _, f := range globSorted(filepath.Join(base, d), "*.md") {
			im.agentFile(f, "opencode")
		}
	}
	for _, d := range []string{"commands", "command"} {
		for _, f := range globSorted(filepath.Join(base, d), "*.md") {
			im.commandFile(f)
		}
	}
	for _, d := range []string{"skills", "skill"} {
		im.skillsDir(filepath.Join(base, d))
	}
	for _, d := range []string{"plugins", "plugin"} {
		if isDir(filepath.Join(base, d)) {
			im.dropped(".opencode/%s: OpenCode plugins are code and are never imported", d)
		}
	}
	for _, f := range []string{"opencode.json", "opencode.jsonc", filepath.Join(".opencode", "opencode.json")} {
		raw, err := os.ReadFile(filepath.Join(r, f))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			im.dropped("%s: %v", filepath.ToSlash(f), err)
			continue
		}
		v, err := config.ParseJSONC(raw)
		top, ok := v.(map[string]any)
		if err != nil || !ok {
			im.dropped("%s: not a JSON object", f)
			continue
		}
		mcp, _ := top["mcp"].(map[string]any)
		servers := map[string]any{}
		for name, s := range mcp {
			if name == "servers" {
				if m, ok := s.(map[string]any); ok {
					for k, v := range m {
						servers[k] = v
					}
				}
				continue
			}
			if name != "timeout" {
				servers[name] = s
			}
		}
		for _, name := range sortedKeys(servers) {
			im.openCodeServer(name, servers[name], filepath.ToSlash(f))
		}
	}
}

var openCodeEnvRef = regexp.MustCompile(`^\{env:([A-Za-z_][A-Za-z0-9_]*)\}$`)

func (im *importer) openCodeServer(name string, v any, from string) {
	s, _ := v.(map[string]any)
	if t, _ := s["type"].(string); t != "local" {
		im.dropped("%s mcp %s: only local (stdio) servers are imported", from, name)
		return
	}
	cmd, ok := stringList(s["command"])
	if !ok || len(cmd) == 0 {
		im.dropped("%s mcp %s: no command", from, name)
		return
	}
	srv := importMCPServer{Command: cmd[0], Args: cmd[1:]}
	env, _ := s["environment"].(map[string]any)
	for _, k := range sortedKeys(env) {
		srv.Env = append(srv.Env, k)
		if val, _ := env[k].(string); !openCodeEnvRef.MatchString(val) {
			im.note("%s mcp %s: the value of %s was dropped; set it in the daemon's environment", from, name, k)
		}
	}
	im.addMCP(name, srv, from)
}

// mcpFile reads a Claude Code .mcp.json ({"mcpServers": {...}}).
func (im *importer) mcpFile(p string) {
	raw, err := os.ReadFile(p)
	if err != nil {
		im.dropped("%s: %v", im.relTo(p), err)
		return
	}
	var f struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		im.dropped("%s: %v", im.relTo(p), err)
		return
	}
	im.mcpObject(f.MCPServers, im.relTo(p))
}

var envNameRe = regexp.MustCompile(envNamePattern)

var claudeEnvRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)(:-[^}]*)?\}$`)

// mcpObject imports an mcpServers object (Claude Code shape).
func (im *importer) mcpObject(servers map[string]json.RawMessage, from string) {
	for _, name := range sortedKeys(servers) {
		var s struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
		}
		if err := json.Unmarshal(servers[name], &s); err != nil {
			im.dropped("%s mcp %s: %v", from, name, err)
			continue
		}
		if s.Command == "" || s.URL != "" || (s.Type != "" && s.Type != "stdio") {
			im.dropped("%s mcp %s: only stdio servers are imported (remote servers have no neutral form yet)", from, name)
			continue
		}
		srv := importMCPServer{Command: s.Command, Args: s.Args}
		for _, k := range sortedKeys(s.Env) {
			srv.Env = append(srv.Env, k)
			if m := claudeEnvRef.FindStringSubmatch(s.Env[k]); m == nil || m[1] != k {
				im.note("%s mcp %s: the value of %s was dropped; set it in the daemon's environment", from, name, k)
			}
		}
		im.addMCP(name, srv, from)
	}
}

// addMCP adds one server to mcp.jsonc. A command line holding a
// placeholder or a credential is dropped: a pack's command line is literal
// and secret-free.
func (im *importer) addMCP(name string, srv importMCPServer, from string) {
	n := slug(name)
	if n == "" || im.mcpServers[n] != nil {
		im.dropped("%s mcp %s: no usable name, or a server of that name was already imported", from, name)
		return
	}
	for _, e := range srv.Env {
		if !envNameRe.MatchString(e) {
			im.dropped("%s mcp %s: %q is not an environment variable name", from, name, e)
			return
		}
	}
	for _, a := range append([]string{srv.Command}, srv.Args...) {
		if strings.Contains(a, "${") || strings.Contains(a, "{env:") || strings.Contains(a, "{file:") {
			im.dropped("%s mcp %s: its command line uses a placeholder (%q); pass the value through env instead", from, name, a)
			return
		}
		if logging.RedactString(a) != a {
			im.dropped("%s mcp %s: its command line holds what looks like a credential", from, name)
			return
		}
	}
	if im.mcpServers == nil {
		im.mcpServers = map[string]*importMCPServer{}
	}
	im.mcpServers[n] = &srv
	im.manifest.Requires.Env = append(im.manifest.Requires.Env, srv.Env...)
	if tool := filepath.Base(srv.Command); regexp.MustCompile(`^[A-Za-z0-9._+-]+$`).MatchString(tool) {
		im.manifest.Requires.Tools = append(im.manifest.Requires.Tools, tool)
	}
	im.imported("MCP server %s ← %s (env names kept, values dropped)", n, from)
}

func (im *importer) writeMCP() error {
	servers := map[string]importMCPServer{}
	for n, s := range im.mcpServers {
		servers[n] = *s
	}
	data, err := json.MarshalIndent(map[string]any{"servers": servers}, "", "  ")
	if err != nil {
		return err
	}
	im.out.Files["mcp.jsonc"] = append([]byte("// Neutral MCP server definitions (docs/design/packs.md §5.3). env lists\n// variable names only; values come from the daemon's environment.\n"), append(data, '\n')...)
	im.manifest.Provides.MCP = "mcp.jsonc"
	return nil
}
