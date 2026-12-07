package config

// Packs (docs/design/packs.md): the `packs` settings list section enables
// installed packs, and the load resolves each enabled pack into profiles,
// playbooks, rules and a permissions envelope. The manifest parser, the lock
// file and the resolver live in internal/packs, which imports this package;
// so config never imports it. internal/packs registers its resolver here
// (RegisterPackResolver, from its init), and fromWorkflow calls it once the
// rest of the configuration is parsed. A load that enables packs in a binary
// without the resolver fails closed instead of running without them.
//
// Everything here is load-time: cfg.Packs, cfg.PackEntries and
// AgentProfile.Pack are set once by the load and never mutated, so none of
// them joins the cfgMu allowlist.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/vnovick/itervox/internal/workflow"
)

// LayerPack is the layer `itervox config show` names for a value that came
// from an enabled pack (the lowest layer: pack < user < WORKFLOW.md <
// project < local).
const LayerPack = "pack"

// PackEntry is one entry of the `packs` settings list: an installed pack to
// enable.
type PackEntry struct {
	// Name is publisher/name.
	Name string
	// Version is a semver range ("^1.2", ">=1.0 <2", "1.2.0").
	Version string
	// Profiles limits the pack profiles enabled (pack-local names, without
	// the namespace); empty enables all of them.
	Profiles []string
	// OverridePermissions lets project settings loosen the pack's
	// permissions envelope. Honoured only in the local settings layer.
	OverridePermissions bool
	// CursorApproveRepoMCPs opts in to approving the repository's own Cursor
	// MCP servers along with the pack's. Honoured only in the local layer.
	CursorApproveRepoMCPs bool
}

// PackPermissions is a pack's permissions envelope (design §4): a ceiling
// for, and the defaults of, the pack's profiles. Empty fields set nothing.
type PackPermissions struct {
	Isolation      string   `json:"isolation,omitempty"`
	Egress         string   `json:"egress,omitempty"`
	EgressAllow    []string `json:"egress_allow,omitempty"`
	EgressDefaults *bool    `json:"egress_defaults,omitempty"`
	Push           string   `json:"push,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty"`
	LanesHuman     []string `json:"lanes_human,omitempty"`
	// LanesSecondOpinion are second_opinion lane paths.
	LanesSecondOpinion []string `json:"lanes_second_opinion,omitempty"`
	AllowedActions     []string `json:"allowed_actions,omitempty"`
}

// PackPlaybook is one playbook a resolved pack provides.
type PackPlaybook struct {
	// Name is the namespaced name (<packname>.<name>).
	Name string
	// Path is the playbook file inside the installed pack.
	Path string
	// Data is the file's content as the load read it and checked it
	// against the lock; runs use it, never a re-read of Path.
	Data []byte
}

// ResolvedPack is an enabled, installed, lock-verified pack as the load
// resolved it.
type ResolvedPack struct {
	// Name is publisher/name; Short the part after the slash, which
	// namespaces the pack's profiles, playbooks and rule ids.
	Name  string
	Short string
	// Version is the installed version the entry's range selected.
	Version string
	// Dir is the installed pack's directory.
	Dir string
	// LockHash identifies the pack's files as the lock records them.
	LockHash string
	// Source is where the pack was installed from (the lock's record).
	Source string
	// Profiles are the namespaced names of the pack profiles this load
	// added (a project profile of the same name replaces the pack's and is
	// not listed). ShadowedProfiles are the pack profiles a project profile
	// replaced; the envelope still applies to them.
	Profiles         []string
	ShadowedProfiles []string
	// Playbooks are the pack's playbooks (namespaced).
	Playbooks []PackPlaybook
	// RulesFile is the pack's rules.json, "" when it has none, and
	// RulesData its content as the load read it and checked it against the
	// lock (runs parse RulesData, never a re-read). Rule ids are prefixed
	// "<Short>.".
	RulesFile string
	RulesData []byte
	// Skills are the pack's skill folders (relative to Dir).
	Skills []string
	// SkillFiles are the pack's skills with their files' lock-checked
	// bytes (design §5.2): runs deliver these bytes, never a re-read.
	SkillFiles []PackSkill
	// ProfileSkills maps a namespaced pack profile to the skills it uses
	// (pack-local skill names, the manifest's profiles.<name>.skills).
	ProfileSkills map[string][]string
	// MCPFile is the pack's mcp.jsonc, "" when it has none, and MCPServers
	// its servers (design §5.3), offered to every run of the pack's
	// profiles.
	MCPFile    string
	MCPServers []PackMCPServer
	// AutomationsFile / EvalsDir are recorded for later passes.
	AutomationsFile string
	EvalsDir        string
	// ReviewerChain are the namespaced reviewer profiles the pack names.
	ReviewerChain []string
	// Permissions is the pack's envelope.
	Permissions PackPermissions
	// OverridePermissions is set when the local layer lets project settings
	// loosen the envelope; Loosened lists what they loosen (each "profile:
	// key"), which doctor and the run provenance show.
	OverridePermissions bool
	Loosened            []string
	// CursorApproveRepoMCPs is the local-layer opt-in (design §5.3).
	CursorApproveRepoMCPs bool
	// Backends is the manifest's support map (backend → native|inlined).
	Backends map[string]string
	// RequiredTools / RequiredEnv are the manifest's requires.tools and
	// requires.env (names; a trailing "?" marks an optional variable).
	RequiredTools []string
	RequiredEnv   []string
	// EgressEnforced is true when the envelope sets egress: allowlist and
	// every profile of the pack runs with it (each profile's egress and
	// egress_allow come from the envelope, never wider; config load
	// requires isolation: process for them, config.ValidateEgress). It is
	// false when the envelope sets no egress allowlist, or when
	// override_permissions lets the project loosen it (Loosened says how).
	EgressEnforced bool
}

// PackSkill is one skill a resolved pack provides.
type PackSkill struct {
	// Name is the skill's folder name (pack-local; delivered as
	// "<Short>.<Name>").
	Name string
	// Rel is the skill folder relative to the pack directory.
	Rel string
	// Description is SKILL.md's front-matter description ("" when none).
	Description string
	// Files are the folder's files (Rel relative to the skill folder,
	// slash-separated) with their content as the load read it and checked
	// it against the lock.
	Files []PackFile
}

// PackFile is one file of a pack with its lock-checked content.
type PackFile struct {
	Rel  string
	Data []byte
}

// PackMCPServer is one neutral MCP server definition of a pack (design
// §5.3). Env lists variable names (a trailing "?" marks one optional); the
// values come from the daemon's environment at run time.
type PackMCPServer struct {
	// Name is the server's name in mcp.jsonc (pack-local).
	Name    string
	Command string
	Args    []string
	Env     []string
}

// Ref is the pack's "name@version" provenance label.
func (p ResolvedPack) Ref() string { return p.Name + "@" + p.Version }

// PackEnvAvailability splits a pack's variable list (requires.env, or an
// MCP server's env: "NAME", or "NAME?" for an optional one) into the names
// the agent will have — set in the daemon's environment (lookup; an empty
// value is set) and not removed from the run (unset, push: daemon) — and
// the required names it will not. It is the one rule: a run's refusal and
// doctor's warning both come from it.
func PackEnvAvailability(entries []string, lookup func(string) (string, bool), unset []string) (have, missing []string) {
	for _, raw := range entries {
		name, optional := strings.CutSuffix(raw, "?")
		if _, set := lookup(name); set && !slices.Contains(unset, name) {
			have = append(have, name)
			continue
		}
		if !optional {
			missing = append(missing, name)
		}
	}
	return have, missing
}

// PackForProfile returns the resolved pack a profile came from (its Pack
// field names it, or a project profile shadows one of the pack's), and
// whether there is one.
func (c *Config) PackForProfile(name string) (ResolvedPack, bool) {
	if c == nil || name == "" {
		return ResolvedPack{}, false
	}
	for _, p := range c.Packs {
		if slices.Contains(p.Profiles, name) || slices.Contains(p.ShadowedProfiles, name) {
			return p, true
		}
	}
	return ResolvedPack{}, false
}

// PackResolver resolves cfg.PackEntries into cfg.Packs and the pack
// profiles, and enforces the envelopes. Registered by internal/packs.
type PackResolver func(cfg *Config) error

var (
	packResolverMu sync.RWMutex
	packResolver   PackResolver
)

// RegisterPackResolver installs the resolver fromWorkflow calls for a
// configuration that enables packs. internal/packs calls it from its init.
func RegisterPackResolver(r PackResolver) {
	packResolverMu.Lock()
	defer packResolverMu.Unlock()
	packResolver = r
}

// ErrNoPackSupport is the load error for a configuration that enables packs
// in a binary without the pack resolver linked in.
var ErrNoPackSupport = errors.New("config: packs are enabled but this binary was built without pack support")

func resolvePacks(cfg *Config) error {
	if len(cfg.PackEntries) == 0 {
		return nil
	}
	packResolverMu.RLock()
	r := packResolver
	packResolverMu.RUnlock()
	if r == nil {
		return ErrNoPackSupport
	}
	return r(cfg)
}

// packKeys are the keys a `packs` entry may set.
var packKeys = []string{"name", "version", "profiles", "override_permissions", "cursor_approve_repo_mcps"}

// localOnlyPackKeys are honoured only in the local settings layer.
var localOnlyPackKeys = []string{"override_permissions", "cursor_approve_repo_mcps"}

// PackNamePattern is a pack's name: publisher/name, each part lowercase
// letters, digits and '-'. The one rule: the packs package (manifests,
// install directories, CLI arguments) and the settings loader both use it.
const PackNamePattern = `^[a-z0-9][a-z0-9-]{0,63}/[a-z0-9][a-z0-9-]{0,63}$`

var packNameRe = regexp.MustCompile(PackNamePattern)

// ValidPackName reports whether name matches PackNamePattern.
func ValidPackName(name string) bool { return packNameRe.MatchString(name) }

// PackEntryName is the name a `packs` list entry names, trimmed ("" when
// the entry is not an object or has no string name): the one way the
// loader and `itervox pack enable/disable` read an entry's identity.
func PackEntryName(item any) string {
	m, _ := asStringMap(item)
	name, _ := m["name"].(string)
	return strings.TrimSpace(name)
}

// parsePackEntries reads the `packs` list. layer is the settings layer that
// set it (a list section is set whole by one layer). Every malformed entry
// is an error: a pack silently skipped would run the project without the
// envelope it asked for, and a local-only key in another layer is refused
// so nobody believes it took effect.
func parsePackEntries(v any, layer string) ([]PackEntry, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("config: packs must be a list of {name, version} entries (got %T)", v)
	}
	out := make([]PackEntry, 0, len(list))
	seen := map[string]bool{}
	for i, item := range list {
		at := fmt.Sprintf("packs[%d]", i)
		m, ok := asStringMap(item)
		if !ok {
			return nil, fmt.Errorf("config: %s must be an object {name, version}", at)
		}
		for k := range m {
			if !slices.Contains(packKeys, k) {
				return nil, fmt.Errorf("config: %s.%s is not a pack setting (keys: %s)", at, k, strings.Join(packKeys, ", "))
			}
		}
		name := PackEntryName(m)
		version, _ := m["version"].(string)
		version = strings.TrimSpace(version)
		if !ValidPackName(name) {
			return nil, fmt.Errorf("config: %s.name %q must be publisher/name (lowercase letters, digits and '-')", at, name)
		}
		if version == "" {
			return nil, fmt.Errorf("config: %s.version must be a version range (e.g. \"^1.2\")", at)
		}
		if seen[name] {
			return nil, fmt.Errorf("config: %s: pack %s is listed twice", at, name)
		}
		seen[name] = true
		e := PackEntry{Name: name, Version: version}
		if raw, has := m["profiles"]; has && raw != nil {
			l, ok := raw.([]any)
			if !ok {
				return nil, fmt.Errorf("config: %s.profiles must be a list of profile names", at)
			}
			for _, p := range l {
				s, ok := p.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil, fmt.Errorf("config: %s.profiles must be a list of profile names", at)
				}
				// A name listed twice is enabled once (resolve would
				// otherwise take its own pack profile for a project one).
				if s = strings.TrimSpace(s); !slices.Contains(e.Profiles, s) {
					e.Profiles = append(e.Profiles, s)
				}
			}
		}
		for _, k := range localOnlyPackKeys {
			raw, has := m[k]
			if !has || raw == nil {
				continue
			}
			b, ok := raw.(bool)
			if !ok {
				return nil, fmt.Errorf("config: %s.%s must be true or false", at, k)
			}
			if b && layer != LayerLocal {
				return nil, fmt.Errorf("config: %s.%s is honoured only in the local settings layer (.itervox/settings.local.jsonc), not the %s layer", at, k, layerLabel(layer))
			}
			if k == "override_permissions" {
				e.OverridePermissions = b
			} else {
				e.CursorApproveRepoMCPs = b
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func layerLabel(layer string) string {
	if layer == "" {
		return LayerWorkflow
	}
	return layer
}

// packsLayer is the layer that set the `packs` list: the highest settings
// file that sets it, else WORKFLOW.md's front matter when it does.
func packsLayer(front map[string]any, layers []settingsLayer) string {
	layer := ""
	if _, ok := front["packs"]; ok {
		layer = LayerWorkflow
	}
	for _, l := range layers {
		if _, ok := l.data["packs"]; ok && SettingsLayerRank(l.name) > SettingsLayerRank(layer) {
			layer = l.name
		}
	}
	return layer
}

// ReadPackEntries reads the merged `packs` list of a workflow and the layer
// that set it, without loading the rest of the configuration. Doctor uses it
// to report on packs even when the workflow does not load.
func ReadPackEntries(workflowPath string) ([]PackEntry, string, error) {
	wf, err := workflow.Load(workflowPath)
	if err != nil {
		return nil, "", err
	}
	layers, err := readSettingsLayers(workflowPath)
	if err != nil {
		return nil, "", err
	}
	layer := packsLayer(wf.Config, layers)
	merged, _ := mergeLayers(wf.Config, layers)
	entries, err := parsePackEntries(merged["packs"], layer)
	return entries, layer, err
}

// packSettings are `itervox config show`'s rows for what enabled packs
// contribute, each naming the pack it came from (Layer LayerPack, Path the
// pack's ref and directory): the pack profiles and the envelope values they
// took, the pack playbooks and the pack rules file.
func packSettings(cfg *Config) []Setting {
	if cfg == nil {
		return nil
	}
	var out []Setting
	for _, p := range cfg.Packs {
		from := p.Ref() + " (" + p.Dir + ")"
		for _, name := range p.Profiles {
			out = append(out, Setting{Key: "agent.profiles." + name, Value: "pack profile", Layer: LayerPack, Path: from})
			prof := cfg.Agent.Profiles[name]
			for _, kv := range [][2]string{
				{"isolation", prof.Isolation}, {"push", prof.Push}, {"permission_mode", prof.PermissionMode},
			} {
				if kv[1] != "" {
					out = append(out, Setting{Key: "agent.profiles." + name + "." + kv[0], Value: kv[1], Layer: LayerPack, Path: from})
				}
			}
		}
		for _, name := range p.ShadowedProfiles {
			out = append(out, Setting{Key: "agent.profiles." + name, Value: "project profile", Layer: LayerWorkflow,
				Note: "replaces the profile of the same name from " + p.Ref() + "; the pack's permissions envelope still applies"})
		}
		for _, pb := range p.Playbooks {
			out = append(out, Setting{Key: "playbooks." + pb.Name, Value: pb.Path, Layer: LayerPack, Path: from})
		}
		if p.RulesFile != "" {
			out = append(out, Setting{Key: "rules." + p.Short + ".*", Value: p.RulesFile, Layer: LayerPack, Path: from})
		}
		if p.OverridePermissions {
			out = append(out, Setting{Key: "packs." + p.Name + ".override_permissions", Value: true, Layer: LayerLocal,
				Note: "project settings may loosen this pack's permissions envelope"})
		}
	}
	return out
}
