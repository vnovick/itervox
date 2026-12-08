package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
)

// `itervox pack import` (docs/design/packs.md §9): turn an existing Claude
// Code plugin, Codex skills folder, Cursor rules or OpenCode tree into a
// pack directory the operator reviews, validates and installs. The result
// has a conservative envelope (isolation process, push daemon,
// permission_mode sandbox, egress allowlist with the defaults only), keeps
// secret names and drops their values, drops hooks of every kind, and lists
// what it imported and what it dropped. Nothing from the source is run.

// AgentsMD choices for an AGENTS.md: the INSTRUCTIONS.md text of a profile,
// or rules.json entries.
const (
	AgentsMDInstructions = "instructions"
	AgentsMDRules        = "rules"
)

// ImportOptions steer an import.
type ImportOptions struct {
	// Name is the pack's publisher/name; "" derives "imported/<source>".
	Name string
	// Version is the pack's version; "" takes the source's, else 0.1.0.
	Version string
	// AgentsMD is AgentsMDInstructions (default) or AgentsMDRules.
	AgentsMD string
	// DaemonVersion is the running daemon's version: the manifest's
	// itervox range starts there.
	DaemonVersion string
}

// Imported is an import's result: the pack's files (relative,
// slash-separated) and a report.
type Imported struct {
	// Sources are the formats detected ("claude-plugin", …).
	Sources []string
	// Name / Version are the pack's.
	Name, Version string
	Files         map[string][]byte
	Imported      []string
	Dropped       []string
	Notes         []string
}

// importer accumulates one import.
type importer struct {
	root     string
	opts     ImportOptions
	out      *Imported
	manifest importManifest
	rules    []importRule
	agentsMD string // AGENTS.md text, placed once every source is read
	// mcpServers are the stdio servers imported, by pack-local name.
	mcpServers map[string]*importMCPServer
}

// importManifest is the manifest the import writes (a subset of Manifest
// that marshals in a readable order).
type importManifest struct {
	Schema      string                   `json:"$schema"`
	SchemaV     int                      `json:"schema"`
	Name        string                   `json:"name"`
	Version     string                   `json:"version"`
	Title       string                   `json:"title,omitempty"`
	Description string                   `json:"description,omitempty"`
	Authors     []string                 `json:"authors,omitempty"`
	License     string                   `json:"license"`
	Itervox     string                   `json:"itervox"`
	Backends    map[string]string        `json:"backends"`
	Provides    importProvides           `json:"provides"`
	Requires    importRequires           `json:"requires,omitzero"`
	Permissions importPerms              `json:"permissions"`
	profiles    map[string]importProfile // kept sorted into Provides
}

type importProvides struct {
	Profiles  map[string]importProfile `json:"profiles,omitempty"`
	Playbooks []string                 `json:"playbooks,omitempty"`
	Rules     string                   `json:"rules,omitempty"`
	Skills    []string                 `json:"skills,omitempty"`
	MCP       string                   `json:"mcp,omitempty"`
}

type importProfile struct {
	SoulFile         string            `json:"soul_file"`
	InstructionsFile string            `json:"instructions_file"`
	Backend          string            `json:"backend,omitempty"`
	Models           map[string]string `json:"models,omitempty"`
}

type importRequires struct {
	Tools []string `json:"tools,omitempty"`
	Env   []string `json:"env,omitempty"`
}

type importPerms struct {
	Isolation      string `json:"isolation"`
	Egress         string `json:"egress"`
	EgressDefaults bool   `json:"egress_defaults"`
	Push           string `json:"push"`
	PermissionMode string `json:"permission_mode"`
}

type importRule struct {
	ID          string `json:"id"`
	Severity    string `json:"severity"`
	Text        string `json:"text"`
	Description string `json:"description,omitempty"`
}

// importBackends are the backends an imported pack lists: every one this
// daemon runs reads skills from the two delivered directories.
var importBackends = []string{"claude", "codex", "cursor", "opencode"}

var slugRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// slug makes a lower-case pack-local name (profile, skill, playbook, rule).
func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-"), "-_")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-_")
	}
	return s
}

// Import reads src (a directory, or a .zip extracted into a temporary
// directory first) and converts every source format it finds.
func Import(src string, opts ImportOptions) (*Imported, error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, fmt.Errorf("packs: import: %w", err)
	}
	root := src
	if !info.IsDir() {
		if !strings.EqualFold(filepath.Ext(src), ".zip") {
			return nil, fmt.Errorf("packs: import: %s is neither a directory nor a .zip", src)
		}
		tmp, err := os.MkdirTemp("", "itervox-pack-import-")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		if err := extractZipFiles(src, tmp); err != nil {
			return nil, err
		}
		if root, err = zipRoot(tmp, hasImportSource); err != nil {
			return nil, fmt.Errorf("packs: import: %w", err)
		}
	}
	if opts.AgentsMD == "" {
		opts.AgentsMD = AgentsMDInstructions
	}
	if opts.AgentsMD != AgentsMDInstructions && opts.AgentsMD != AgentsMDRules {
		return nil, fmt.Errorf("packs: import: --agents-md is %q or %q, not %q", AgentsMDInstructions, AgentsMDRules, opts.AgentsMD)
	}
	im := &importer{root: root, opts: opts, out: &Imported{Files: map[string][]byte{}}}
	im.manifest = importManifest{
		Schema: SchemaURL, SchemaV: ManifestSchemaVersion,
		Backends: map[string]string{},
		Permissions: importPerms{
			Isolation: "process", Egress: "allowlist", EgressDefaults: true, Push: "daemon", PermissionMode: "sandbox",
		},
		profiles: map[string]importProfile{},
	}
	for _, b := range importBackends {
		im.manifest.Backends[b] = SupportNative
	}
	im.detect()
	if len(im.out.Sources) == 0 {
		msg := "packs: import: found nothing to import (looked for .claude-plugin/plugin.json, .claude/, .agents/skills, .codex/skills, AGENTS.md, .cursor/rules, .opencode/ and opencode.json)"
		if len(im.out.Dropped) > 0 {
			// What could not be read is the likely reason; say it.
			msg += "; not read: " + strings.Join(im.out.Dropped, "; ")
		}
		return nil, errors.New(msg)
	}
	if err := im.finish(filepath.Base(filepath.Clean(src))); err != nil {
		return nil, err
	}
	return im.out, nil
}

func (im *importer) imported(format string, a ...any) {
	im.out.Imported = append(im.out.Imported, fmt.Sprintf(format, a...))
}

func (im *importer) dropped(format string, a ...any) {
	im.out.Dropped = append(im.out.Dropped, fmt.Sprintf(format, a...))
}

func (im *importer) note(format string, a ...any) {
	im.out.Notes = append(im.out.Notes, fmt.Sprintf(format, a...))
}

// put adds a file to the pack, redacting what looks like a credential and
// refusing one over the per-file cap.
func (im *importer) put(rel string, data []byte, from string) bool {
	if len(data) > MaxFileBytes {
		im.dropped("%s: larger than %d bytes", from, MaxFileBytes)
		return false
	}
	if red := logging.RedactString(string(data)); red != string(data) {
		data = []byte(red)
		im.note("%s: text that looked like a credential was redacted", from)
	}
	im.out.Files[rel] = data
	return true
}

// addProfile adds a profile (pack-local name), its INSTRUCTIONS.md and a
// generated SOUL.md. A name already used is renamed with a numeric suffix.
func (im *importer) addProfile(name, description, instructions, backend, model, from string) {
	name = im.freeName(slug(name), func(n string) bool { _, used := im.manifest.profiles[n]; return used })
	if name == "" {
		im.dropped("%s: no usable profile name", from)
		return
	}
	if strings.TrimSpace(instructions) == "" {
		instructions = cmpOr(description, "Work on the issue you are given.")
	}
	soul := "You are " + name + "."
	if d := strings.TrimSpace(description); d != "" {
		soul += " " + d
	}
	soul += "\n\n(Generated by `itervox pack import` from " + from + "; edit to taste.)\n"
	p := importProfile{
		SoulFile:         "profiles/" + name + "/SOUL.md",
		InstructionsFile: "profiles/" + name + "/INSTRUCTIONS.md",
		Backend:          backend,
	}
	if model != "" && backend != "" {
		p.Models = map[string]string{backend: model}
	}
	// A profile whose SOUL.md or INSTRUCTIONS.md put refused (over the
	// size cap) is dropped whole, never recorded pointing at a file that
	// is not in the pack.
	if !im.put(p.SoulFile, []byte(soul), from+" (as SOUL.md)") ||
		!im.put(p.InstructionsFile, []byte(strings.TrimSpace(instructions)+"\n"), from+" (as INSTRUCTIONS.md)") {
		delete(im.out.Files, p.SoulFile)
		delete(im.out.Files, p.InstructionsFile)
		im.dropped("profile %s ← %s: not imported (its files did not fit)", name, from)
		return
	}
	im.manifest.profiles[name] = p
	im.imported("profile %s ← %s", name, from)
}

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// freeName returns name, or name-2, name-3… when used reports it taken.
func (im *importer) freeName(name string, used func(string) bool) string {
	if name == "" || !used(name) {
		return name
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", name, i); !used(n) {
			return n
		}
	}
}

// addSkill copies a skill folder (holding SKILL.md) into skills/<name>.
func (im *importer) addSkill(dir, from string) {
	name := im.freeName(slug(filepath.Base(dir)), func(n string) bool {
		return slices.Contains(im.manifest.Provides.Skills, "skills/"+n)
	})
	if name == "" {
		im.dropped("%s: no usable skill name", from)
		return
	}
	n := 0
	walkFailed := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable file or folder is named in the report, never
			// skipped without a word.
			im.dropped("%s: %v", im.relTo(p), err)
			walkFailed = walkFailed || p == dir
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			im.dropped("%s: not a regular file", p)
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			im.dropped("%s: %v", p, err)
			return nil
		}
		if im.put("skills/"+name+"/"+filepath.ToSlash(rel), data, from+"/"+filepath.ToSlash(rel)) {
			n++
		}
		return nil
	})
	if _, ok := im.out.Files["skills/"+name+"/SKILL.md"]; !ok {
		// Not a skill: none of the folder's files stay in the pack, so a
		// later folder of the same name never absorbs them.
		prefix := "skills/" + name + "/"
		for rel := range im.out.Files {
			if strings.HasPrefix(rel, prefix) {
				delete(im.out.Files, rel)
			}
		}
		if !walkFailed {
			im.dropped("%s: no SKILL.md (or it could not be imported); the skill was not imported", from)
		}
		return
	}
	im.manifest.Provides.Skills = append(im.manifest.Provides.Skills, "skills/"+name)
	im.imported("skill %s ← %s (%d files)", name, from, n)
}

// addPlaybook writes a command as playbooks/<name>.md.
func (im *importer) addPlaybook(name, description, body, from string) {
	name = im.freeName(slug(name), func(n string) bool {
		return slices.Contains(im.manifest.Provides.Playbooks, "playbooks/"+n+".md")
	})
	if name == "" || strings.TrimSpace(body) == "" {
		im.dropped("%s: empty, or no usable playbook name", from)
		return
	}
	var keywords []string
	for _, k := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' }) {
		if len(k) > 2 && !slices.Contains(keywords, k) {
			keywords = append(keywords, k)
		}
	}
	fm := map[string]any{"description": strings.TrimSpace(cmpOr(description, "Imported from "+from))}
	if len(keywords) > 0 {
		fm["keywords"] = keywords
	}
	head, _ := json.Marshal(fm) // JSON is YAML: a safe front matter
	rel := "playbooks/" + name + ".md"
	if im.put(rel, []byte("---\n"+string(head)+"\n---\n"+strings.TrimSpace(body)+"\n"), from) {
		im.manifest.Provides.Playbooks = append(im.manifest.Provides.Playbooks, rel)
		im.imported("playbook %s ← %s", name, from)
		if strings.Contains(body, "$ARGUMENTS") || strings.Contains(body, "$1") {
			im.note("playbook %s: the command's argument placeholders ($ARGUMENTS, $1…) stay as text; a playbook gets no arguments", name)
		}
	}
}

// addRule adds a rules.json entry; its id is cut so the pack prefix fits.
func (im *importer) addRule(name, text, description, from string) {
	text = strings.TrimSpace(text)
	if text == "" {
		im.dropped("%s: empty rule", from)
		return
	}
	id := im.freeName(slug(name), func(n string) bool {
		return slices.ContainsFunc(im.rules, func(r importRule) bool { return r.ID == n })
	})
	if id == "" {
		id = fmt.Sprintf("rule-%d", len(im.rules)+1)
	}
	if red := logging.RedactString(text); red != text {
		text = red
		im.note("%s: text that looked like a credential was redacted", from)
	}
	im.rules = append(im.rules, importRule{ID: id, Severity: "should", Text: text, Description: description})
	im.imported("rule %s ← %s", id, from)
}

// finish places AGENTS.md, writes rules.json, mcp.jsonc and the manifest.
func (im *importer) finish(srcBase string) error {
	m := &im.manifest
	if m.Name == "" {
		m.Name = cmpOr(im.opts.Name, "imported/"+cmpOr(slug(srcBase), "pack"))
	} else if im.opts.Name != "" {
		m.Name = im.opts.Name
	}
	if !packNameRe.MatchString(m.Name) {
		return fmt.Errorf("packs: import: %q is not a pack name (publisher/name, lower-case letters, digits and '-'); pass --name", m.Name)
	}
	if im.opts.Version != "" {
		m.Version = im.opts.Version
	}
	if _, err := ParseVersion(m.Version); err != nil {
		if m.Version != "" {
			im.note("version %q is not semantic; using 0.1.0", m.Version)
		}
		m.Version = "0.1.0"
	}
	if validateLicense(m.License) != nil {
		if m.License != "" {
			im.note("license %q is not an SPDX expression", m.License)
		}
		m.License = "LicenseRef-Unreviewed"
		im.note("license set to LicenseRef-Unreviewed: set the source's SPDX license before you share the pack")
	}
	m.Itervox = ">=0.1.0"
	if v, err := ParseVersion(im.opts.DaemonVersion); err == nil {
		v.Pre = nil
		m.Itervox = ">=" + v.String()
	}
	if im.agentsMD != "" {
		im.placeAgentsMD()
	}
	if len(im.rules) > 0 {
		if err := im.fitRuleIDs(strings.SplitN(m.Name, "/", 2)[1]); err != nil {
			return err
		}
		data, _ := json.MarshalIndent(map[string]any{"rules": im.rules}, "", "  ")
		im.out.Files["rules.json"] = append(data, '\n')
		m.Provides.Rules = "rules.json"
	}
	if len(im.mcpServers) > 0 {
		if err := im.writeMCP(); err != nil {
			return err
		}
	}
	if len(m.profiles) > 0 {
		m.Provides.Profiles = m.profiles
	}
	m.Requires.Env = slices.Compact(slices.Sorted(slices.Values(m.Requires.Env)))
	m.Requires.Tools = slices.Compact(slices.Sorted(slices.Values(m.Requires.Tools)))
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	header := "// Imported by `itervox pack import` from: " + strings.Join(im.out.Sources, ", ") + ".\n" +
		"// Review it before you install it: the envelope below is conservative on purpose.\n" +
		"// egress: allowlist is enforced: the pack's profiles run with only the hosts listed here (plus the defaults).\n"
	im.out.Files[ManifestFile] = append([]byte(header), append(data, '\n')...)
	im.out.Name, im.out.Version = m.Name, m.Version
	slices.Sort(im.out.Sources)
	return nil
}

// fitRuleIDs cuts every rule id so "<short>.<id>" is a valid rule id (at
// most 64 characters: rules.idRe) and keeps the ids unique after the cut
// (rules.Parse refuses a duplicate, case-insensitively). A pack name that
// leaves no room for an id is refused.
func (im *importer) fitRuleIDs(short string) error {
	bound := 63 - len(short)
	if bound < 1 {
		return fmt.Errorf("packs: import: the pack name's %q part is %d characters, which leaves no room for rule ids (\"%s.<id>\" is at most 64); pass a shorter --name", short, len(short), short)
	}
	taken := map[string]bool{}
	for i := range im.rules {
		old := im.rules[i].ID
		id, ok := fitID(old, bound, func(n string) bool { return taken[strings.ToLower(n)] })
		if !ok {
			return fmt.Errorf("packs: import: no unique rule id of at most %d characters is left for %q; pass a shorter --name", bound, old)
		}
		taken[strings.ToLower(id)] = true
		if id != old {
			im.rules[i].ID = id
			im.note("rule %s: id shortened to %s so the pack prefix %q fits", old, id, short+".")
		}
	}
	return nil
}

// fitID is base cut to at most bound characters, or — when that is taken —
// a "-2", "-3"… variant (a bare number when no head fits) within bound.
func fitID(base string, bound int, taken func(string) bool) (string, bool) {
	cut := func(s string, n int) string {
		if n < 0 {
			return ""
		}
		if len(s) > n {
			s = s[:n]
		}
		return strings.Trim(s, "-_.")
	}
	if id := cut(base, bound); id != "" && !taken(id) {
		return id, true
	}
	for n := 2; n < 100000; n++ {
		suf := strconv.Itoa(n)
		c := suf
		if head := cut(base, bound-len(suf)-1); head != "" {
			c = head + "-" + suf
		} else if len(suf) > bound {
			return "", false
		}
		if !taken(c) {
			return c, true
		}
	}
	return "", false
}

// placeAgentsMD puts AGENTS.md where the operator chose: every imported
// profile's INSTRUCTIONS.md (a "main" profile when there is none), or
// rules.json entries (one per top-level list item).
func (im *importer) placeAgentsMD() {
	text := strings.TrimSpace(im.agentsMD)
	if im.opts.AgentsMD == AgentsMDRules {
		items := splitListItems(text)
		for i, it := range items {
			im.addRule(fmt.Sprintf("agents-md-%d", i+1), it, "From AGENTS.md", "AGENTS.md")
		}
		return
	}
	if len(im.manifest.profiles) == 0 {
		im.addProfile("main", "The project's agent, from AGENTS.md.", text, "codex", "", "AGENTS.md")
		return
	}
	for _, name := range sortedKeys(im.manifest.profiles) {
		rel := im.manifest.profiles[name].InstructionsFile
		im.out.Files[rel] = append(im.out.Files[rel], []byte("\n## Project instructions (AGENTS.md)\n\n"+text+"\n")...)
	}
	im.imported("AGENTS.md → the INSTRUCTIONS.md of every imported profile")
}

var listItemRe = regexp.MustCompile(`^\s{0,1}(?:[-*+]|\d+[.)])\s+`)

// splitListItems returns a Markdown text's top-level list items (with
// their continuation lines), or the whole text when it has none.
func splitListItems(text string) []string {
	var items []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			items = append(items, s)
		}
		cur.Reset()
	}
	inList := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case listItemRe.MatchString(line):
			flush()
			inList = true
			cur.WriteString(listItemRe.ReplaceAllString(line, "") + "\n")
		case inList && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")):
			cur.WriteString(strings.TrimSpace(line) + "\n")
		default:
			flush()
			inList = false
		}
	}
	flush()
	if len(items) == 0 {
		return []string{text}
	}
	return items
}

// WriteTo writes the pack's files into dir, which must not exist yet or be
// empty, through a sibling staging directory, and validates the result
// (ValidateDir); on a validation failure nothing is left at dir.
func (r *Imported) WriteTo(dir, daemonVersion string) (Pack, error) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return Pack{}, fmt.Errorf("packs: import: %s is not empty", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Pack{}, err
	}
	parent := filepath.Dir(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return Pack{}, err
	}
	tmp, err := os.MkdirTemp(parent, ".import-")
	if err != nil {
		return Pack{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := r.write(tmp); err != nil {
		return Pack{}, err
	}
	if _, err := ValidateDir(tmp, daemonVersion); err != nil {
		return Pack{}, fmt.Errorf("packs: import: the converted pack does not validate: %w", err)
	}
	_ = os.Remove(dir) // an empty directory the operator made
	if err := os.Rename(tmp, dir); err != nil {
		return Pack{}, err
	}
	return ValidateDir(dir, daemonVersion)
}

// Check validates the pack's files in a temporary directory and removes it
// (`--dry-run`: nothing is written where the pack would go).
func (r *Imported) Check(daemonVersion string) error {
	tmp, err := os.MkdirTemp("", "itervox-pack-import-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := r.write(tmp); err != nil {
		return err
	}
	if _, err := ValidateDir(tmp, daemonVersion); err != nil {
		return fmt.Errorf("packs: import: the converted pack does not validate: %w", err)
	}
	return nil
}

func (r *Imported) write(dir string) error {
	for _, rel := range sortedKeys(r.Files) {
		clean, err := CleanRel(rel)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, filepath.FromSlash(clean))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, r.Files[rel], 0o644); err != nil {
			return err
		}
	}
	return nil
}

// relTo is p relative to the import root, slash-separated, for reports.
func (im *importer) relTo(p string) string {
	if rel, err := filepath.Rel(im.root, p); err == nil {
		return filepath.ToSlash(rel)
	}
	return path.Base(p)
}
