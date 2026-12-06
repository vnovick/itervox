package packs

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/rules"
)

// Pack is a pack directory that passed validation.
type Pack struct {
	Manifest Manifest
	// Dir is the pack's directory.
	Dir string
	// Files are its files with their digests; Hash identifies them.
	Files []FileEntry
	Hash  string
	// MCPServers are the names of the servers mcp.jsonc defines.
	MCPServers []MCPServer
	// Notes are things validate reports without refusing the pack (a
	// backend this daemon cannot run yet, a feature recorded but not
	// delivered in this version).
	Notes []string
}

// MCPServer is one neutral MCP server definition (design §5.3).
type MCPServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Env are variable names; a trailing "?" marks one optional. Values
	// come from the daemon's environment at run time, never a file.
	Env []string `json:"env,omitempty"`
}

// nativeSkills are the backends design §5.2 delivers skills to natively
// (the two worktree skill directories). Whether a backend has an MCP route
// is agent.MCPRouteFor's answer, the table every run is refused by.
var nativeSkills = map[string]bool{
	"claude":   true,
	"codex":    true,
	"cursor":   true,
	"opencode": true,
	"omp":      true,
}

// jsonKind names a decoded JSON value's type for an error.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case []any:
		return "a list"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case float64, int, int64:
		return "a number"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}

// ValidateDir validates a pack directory: the manifest (ParseManifest),
// every path it names (relative, inside the pack, the right kind, within the
// size caps), and the contents of each file it names in a format Itervox
// reads: SOUL.md / INSTRUCTIONS.md, playbooks, rules.json, skills, mcp.jsonc
// and automations.jsonc.
func ValidateDir(dir, daemonVersion string) (Pack, error) {
	files, err := ScanDir(dir)
	if err != nil {
		return Pack{}, err
	}
	mpath, err := resolveIn(dir, ManifestFile, false)
	if err != nil {
		return Pack{}, fmt.Errorf("packs: %s: no %s at the pack's root: %w", dir, ManifestFile, err)
	}
	raw, err := readSmall(mpath)
	if err != nil {
		return Pack{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	m, err := ParseManifest(raw, daemonVersion)
	if err != nil {
		return Pack{}, err
	}
	p := Pack{Manifest: m, Dir: dir, Files: files, Hash: FilesHash(files)}
	fail := func(at string, err error) (Pack, error) {
		return Pack{}, fmt.Errorf("packs: %s: %s: %w", m.Ref(), at, err)
	}
	for _, name := range sortedKeys(m.Provides.Profiles) {
		prof := m.Provides.Profiles[name]
		for key, rel := range map[string]string{"soul_file": prof.SoulFile, "instructions_file": prof.InstructionsFile} {
			full, err := resolveIn(dir, rel, false)
			if err != nil {
				return fail("provides.profiles."+name+"."+key, err)
			}
			data, err := readSmall(full)
			if err != nil {
				return fail("provides.profiles."+name+"."+key, err)
			}
			if strings.TrimSpace(string(data)) == "" {
				return fail("provides.profiles."+name+"."+key, errors.New("the file is empty"))
			}
		}
	}
	for i, rel := range m.Provides.Playbooks {
		at := fmt.Sprintf("provides.playbooks[%d]", i)
		if _, err := loadPlaybook(dir, rel, m.Short()); err != nil {
			return fail(at, err)
		}
	}
	if m.Provides.Rules != "" {
		if _, err := ReadRulesLayer(dir, m.Provides.Rules, m.Short()); err != nil {
			return fail("provides.rules", err)
		}
	}
	for i, rel := range m.Provides.Skills {
		at := fmt.Sprintf("provides.skills[%d]", i)
		sdir, err := resolveIn(dir, rel, true)
		if err != nil {
			return fail(at, err)
		}
		if _, err := resolveIn(dir, path.Join(rel, "SKILL.md"), false); err != nil {
			return fail(at, fmt.Errorf("%s has no SKILL.md: %w", filepath.Base(sdir), err))
		}
	}
	if m.Provides.MCP != "" {
		servers, err := readMCP(dir, m.Provides.MCP)
		if err != nil {
			return fail("provides.mcp", err)
		}
		p.MCPServers = servers
	}
	// Automations and evals are checked and recorded (ResolvedPack's
	// AutomationsFile / EvalsDir) but nothing applies them yet: say so in
	// the install review and in doctor (both print Notes), so a project
	// never believes they are running.
	if m.Provides.Automations != "" {
		if err := checkAutomations(dir, m.Provides.Automations); err != nil {
			return fail("provides.automations", err)
		}
		p.Notes = append(p.Notes, fmt.Sprintf("automations (%s) are recorded, not applied in this version: enabling the pack adds no automation rules", m.Provides.Automations))
	}
	if m.Provides.Evals != "" {
		if _, err := resolveIn(dir, m.Provides.Evals, true); err != nil {
			return fail("provides.evals", err)
		}
		p.Notes = append(p.Notes, fmt.Sprintf("evals (%s) are recorded, not applied in this version: `itervox evals` does not run them", m.Provides.Evals))
	}
	for _, b := range sortedKeys(m.Backends) {
		if m.Backends[b] == SupportNative && len(m.Provides.Skills) > 0 && !nativeSkills[b] {
			return fail("backends."+b, errors.New("native skills have no delivery route on this backend; use inlined"))
		}
		if r := agent.MCPRouteFor(b); len(p.MCPServers) > 0 && r.Kind == "" {
			p.Notes = append(p.Notes, fmt.Sprintf("backend %s has no MCP delivery route (%s): a run of the pack's profiles there is refused", b, r.Note))
		}
		if !config.IsSupportedBackend(b) {
			p.Notes = append(p.Notes, fmt.Sprintf("backend %s is listed, but this daemon cannot run it yet", b))
		}
	}
	return p, nil
}

// loadPlaybook reads one pack playbook file and returns it namespaced.
func loadPlaybook(dir, rel, short string) (playbook.Playbook, error) {
	full, err := resolveIn(dir, rel, false)
	if err != nil {
		return playbook.Playbook{}, err
	}
	base, isMD := strings.CutSuffix(path.Base(rel), ".md")
	if !isMD || !playbook.ValidName(base) {
		return playbook.Playbook{}, fmt.Errorf("%q: a playbook is <name>.md with a lower-case name", rel)
	}
	data, err := readSmall(full)
	if err != nil {
		return playbook.Playbook{}, err
	}
	if len(data) > playbook.MaxFileBytes {
		return playbook.Playbook{}, fmt.Errorf("%q is larger than %d bytes", rel, playbook.MaxFileBytes)
	}
	return playbook.Parse(short+"."+base, data)
}

// ReadRulesLayer reads a pack's rules file as a rules layer named
// "pack:<short>", every rule id prefixed "<short>.". An id that the prefix
// makes too long is an error.
func ReadRulesLayer(dir, rel, short string) (rules.Layer, error) {
	full, err := resolveIn(dir, rel, false)
	if err != nil {
		return rules.Layer{}, err
	}
	raw, err := readSmall(full)
	if err != nil {
		return rules.Layer{}, err
	}
	l := rules.PackLayer(short, full, raw)
	if l.Err != nil {
		return rules.Layer{}, l.Err
	}
	return l, nil
}

var mcpNameRe = regexp.MustCompile(profileNamePattern)

// readMCP reads mcp.jsonc: {"servers": {name: {command, args, env}}}.
func readMCP(dir, rel string) ([]MCPServer, error) {
	full, err := resolveIn(dir, rel, false)
	if err != nil {
		return nil, err
	}
	raw, err := readSmall(full)
	if err != nil {
		return nil, err
	}
	v, err := config.ParseJSONC(raw)
	if err != nil {
		return nil, err
	}
	if err := checkSecrets(v, ""); err != nil {
		return nil, err
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New(`mcp.jsonc must be an object {"servers": {...}}`)
	}
	for k := range top {
		if k != "servers" && k != "$schema" {
			return nil, fmt.Errorf("unknown key %q (keys: servers)", k)
		}
	}
	servers, ok := top["servers"].(map[string]any)
	if raw, set := top["servers"]; set && !ok {
		return nil, fmt.Errorf(`servers must be an object {"<name>": {command, args, env}}, not %s`, jsonKind(raw))
	}
	var out []MCPServer
	for _, name := range sortedKeys(servers) {
		srv, err := parseMCPServer(name, servers[name])
		if err != nil {
			return nil, err
		}
		out = append(out, srv)
	}
	return out, nil
}

// parseMCPServer checks one mcp.jsonc server definition (the parsed JSON
// value under servers.<name>): the one rule readMCP and `pack import`
// share, so an import drops exactly the servers a pack could not hold.
func parseMCPServer(name string, v any) (MCPServer, error) {
	at := "servers." + name
	if !mcpNameRe.MatchString(name) {
		return MCPServer{}, fmt.Errorf("%s: server names are lower-case letters, digits, '-' or '_'", at)
	}
	s, ok := v.(map[string]any)
	if !ok {
		return MCPServer{}, fmt.Errorf("%s must be an object {command, args, env}", at)
	}
	srv := MCPServer{Name: name}
	for k, val := range s {
		switch k {
		case "command":
			c, ok := val.(string)
			if !ok {
				return MCPServer{}, fmt.Errorf("%s.command must be a string (the program; its arguments go in args), not %s", at, jsonKind(val))
			}
			srv.Command = c
		case "args":
			l, ok := stringList(val)
			if !ok {
				return MCPServer{}, fmt.Errorf("%s.args must be a list of strings", at)
			}
			srv.Args = l
		case "env":
			l, ok := stringList(val)
			if !ok {
				return MCPServer{}, fmt.Errorf("%s.env must be a list of variable names", at)
			}
			for _, e := range l {
				if !envNameRe.MatchString(e) {
					return MCPServer{}, fmt.Errorf("%s.env: %q is not a variable name (names only, never values)", at, e)
				}
			}
			srv.Env = l
		default:
			return MCPServer{}, fmt.Errorf("%s: unknown key %q (keys: command, args, env)", at, k)
		}
	}
	if strings.TrimSpace(srv.Command) == "" {
		return MCPServer{}, fmt.Errorf("%s.command is required", at)
	}
	// Each backend's config expands its own placeholders (OpenCode
	// reads a file for {file:…}); a pack's command line carries none,
	// so a definition means the same on every backend.
	for _, a := range append([]string{srv.Command}, srv.Args...) {
		if strings.Contains(a, "${") || strings.Contains(a, "{env:") || strings.Contains(a, "{file:") {
			return MCPServer{}, fmt.Errorf("%s: command and args are literal; ${…}, {env:…} and {file:…} are not expanded (list variables in env)", at)
		}
	}
	return srv, nil
}

func stringList(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// checkAutomations reads automations.jsonc: a list of automation rules, or
// {"automations": [...]}, with the type rules of the automations setting and
// secrets as $VAR references only. Wiring a pack's automations into the
// daemon is a later pass.
func checkAutomations(dir, rel string) error {
	full, err := resolveIn(dir, rel, false)
	if err != nil {
		return err
	}
	raw, err := readSmall(full)
	if err != nil {
		return err
	}
	v, err := config.ParseJSONC(raw)
	if err != nil {
		return err
	}
	if top, ok := v.(map[string]any); ok {
		for k := range top {
			if k != "automations" && k != "$schema" {
				return fmt.Errorf("unknown key %q (keys: automations)", k)
			}
		}
		v = top["automations"]
	}
	if err := checkSecrets(v, "automations"); err != nil {
		return err
	}
	if err := config.ValidateSettingValue("automations", v); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "config: "))
	}
	return nil
}
