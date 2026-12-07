package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/egress"
	"github.com/vnovick/itervox/internal/logging"
)

// ManifestFile is the manifest's file name at the root of a pack.
const ManifestFile = "itervox-pack.jsonc"

// ManifestSchemaVersion is the manifest schema this daemon reads.
const ManifestSchemaVersion = 1

// SchemaURL is where the manifest's JSON Schema is published
// (site/public/schema/pack.schema.json).
const SchemaURL = "https://itervox.dev/schema/pack.schema.json"

// Manifest is a parsed, validated itervox-pack.jsonc (design §3).
type Manifest struct {
	Schema      int               `json:"schema"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Authors     []string          `json:"authors,omitempty"`
	License     string            `json:"license"`
	Itervox     string            `json:"itervox"`
	Backends    map[string]string `json:"backends"`
	Provides    Provides          `json:"provides"`
	Requires    Requires          `json:"requires"`
	Permissions Permissions       `json:"permissions"`

	// verify holds each profile's parsed checks (config.VerifyCheck),
	// filled by ParseManifest.
	verify map[string][]config.VerifyCheck
}

// Provides is what a pack provides.
type Provides struct {
	Profiles      map[string]Profile `json:"profiles,omitempty"`
	ReviewerChain []string           `json:"reviewer_chain,omitempty"`
	Playbooks     []string           `json:"playbooks,omitempty"`
	Rules         string             `json:"rules,omitempty"`
	Skills        []string           `json:"skills,omitempty"`
	MCP           string             `json:"mcp,omitempty"`
	Automations   string             `json:"automations,omitempty"`
	Evals         string             `json:"evals,omitempty"`
}

// Profile is one pack profile as the manifest declares it.
type Profile struct {
	SoulFile         string              `json:"soul_file"`
	InstructionsFile string              `json:"instructions_file"`
	Backend          string              `json:"backend,omitempty"`
	Models           map[string]string   `json:"models,omitempty"`
	Args             map[string][]string `json:"args,omitempty"`
	Verify           []VerifyEntry       `json:"verify,omitempty"`
	RequireEvidence  []string            `json:"require_evidence,omitempty"`
	Skills           []string            `json:"skills,omitempty"`
}

// VerifyEntry is a verify check as the manifest writes it (the profile
// verify shape, config.VerifyCheck).
type VerifyEntry struct {
	Name      string `json:"name"`
	Run       string `json:"run"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// Requires is what a pack needs on the machine.
type Requires struct {
	Tools   []string `json:"tools,omitempty"`
	Env     []string `json:"env,omitempty"`
	Tracker []string `json:"tracker,omitempty"`
}

// Permissions is the manifest's permissions envelope.
type Permissions struct {
	Isolation      string   `json:"isolation,omitempty"`
	Egress         string   `json:"egress,omitempty"`
	EgressAllow    []string `json:"egress_allow,omitempty"`
	EgressDefaults *bool    `json:"egress_defaults,omitempty"`
	Push           string   `json:"push,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty"`
	Lanes          Lanes    `json:"lanes,omitzero"`
	AllowedActions []string `json:"allowed_actions,omitempty"`
}

// IsZero reports whether the envelope sets nothing.
func (p Permissions) IsZero() bool {
	return p.Isolation == "" && p.Egress == "" && len(p.EgressAllow) == 0 && p.EgressDefaults == nil &&
		p.Push == "" && p.PermissionMode == "" && len(p.Lanes.Human)+len(p.Lanes.SecondOpinion) == 0 && len(p.AllowedActions) == 0
}

// Lanes are the envelope's guardrail lanes.
type Lanes struct {
	Human         []string `json:"human,omitempty"`
	SecondOpinion []string `json:"second_opinion,omitempty"`
}

// Short is the part of the pack name after the slash: the namespace of its
// profiles, playbooks and rule ids.
func (m Manifest) Short() string {
	_, short, _ := strings.Cut(m.Name, "/")
	return short
}

// Ref is "name@version".
func (m Manifest) Ref() string { return m.Name + "@" + m.Version }

// VerifyChecks returns a profile's parsed verify checks.
func (m Manifest) VerifyChecks(profile string) []config.VerifyCheck {
	return m.verify[profile]
}

// envelope is the manifest's permissions as config carries them.
func (m Manifest) envelope() config.PackPermissions {
	p := m.Permissions
	return config.PackPermissions{
		Isolation: p.Isolation, Egress: p.Egress, EgressAllow: p.EgressAllow, EgressDefaults: p.EgressDefaults,
		Push: p.Push, PermissionMode: p.PermissionMode,
		LanesHuman: p.Lanes.Human, LanesSecondOpinion: p.Lanes.SecondOpinion,
		AllowedActions: config.NormalizeAllowedActions(p.AllowedActions),
	}
}

// inlinePromptKeys are profile keys that would put prompt text in the
// manifest; schema 2 profiles reference files instead.
var inlinePromptKeys = []string{"prompt", "soul", "instructions"}

// spdxIDRe is one SPDX license id (or LicenseRef-/DocumentRef- reference).
var spdxIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+-]*$`)

// hostRe is one egress_allow entry: host, host:port or *.domain.
var hostRe = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9]([A-Za-z0-9-]{0,62})(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}))*(:[0-9]{1,5})?$`)

// ParseManifest parses and validates a manifest's bytes: JSONC, the
// manifest shape (no unknown keys), secrets as $VAR references only, and
// every semantic rule of design §3 and §10 that needs no files (paths are
// checked by ValidateDir). daemonVersion, when a semantic version, must be
// in the manifest's itervox range; "" or "dev" skips that check.
func ParseManifest(raw []byte, daemonVersion string) (Manifest, error) {
	v, err := config.ParseJSONC(raw)
	if err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	if top, ok := v.(map[string]any); ok {
		if err := rejectInlinePrompts(top); err != nil {
			return Manifest{}, err
		}
	}
	// Secrets first (design §10): a key naming a secret with a literal
	// value is refused as a secret, not as an unknown key, so the operator
	// learns the value must be a $VAR reference (and never sees it echoed).
	if err := checkSecrets(v, ""); err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	if err := checkShape(v, manifestShape, ""); err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	if err := m.validate(v.(map[string]any), daemonVersion); err != nil {
		return Manifest{}, fmt.Errorf("packs: %s: %w", ManifestFile, err)
	}
	return m, nil
}

func rejectInlinePrompts(top map[string]any) error {
	provides, _ := top["provides"].(map[string]any)
	profiles, _ := provides["profiles"].(map[string]any)
	for _, name := range sortedKeys(profiles) {
		p, _ := profiles[name].(map[string]any)
		for _, k := range inlinePromptKeys {
			if _, has := p[k]; has {
				return fmt.Errorf("packs: %s: provides.profiles.%s.%s: inline prompts are rejected; put the text in a file and reference it with soul_file and instructions_file", ManifestFile, name, k)
			}
		}
	}
	return nil
}

// checkSecrets refuses an inline secret anywhere in a parsed JSONC value: a
// key that names a secret (config.IsSecretKey) must hold a $VAR reference
// (config.IsEnvReference), and no string may carry a credential the log
// redactor recognises. Messages never quote the value.
func checkSecrets(v any, at string) error {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(t) {
			child := joinAt(at, k)
			if s, isString := t[k].(string); isString && config.IsSecretKey(k) && s != "" && !config.IsEnvReference(s) {
				return fmt.Errorf("%s: a secret is a $VAR reference (e.g. $API_TOKEN) with the value in the environment, never inline", child)
			}
			if err := checkSecrets(t[k], child); err != nil {
				return err
			}
		}
	case []any:
		for i, e := range t {
			if err := checkSecrets(e, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case string:
		if logging.RedactString(t) != t {
			return fmt.Errorf("%s: holds what looks like a credential; reference it as $VAR instead", at)
		}
	}
	return nil
}

func (m *Manifest) validate(raw map[string]any, daemonVersion string) error {
	if _, err := ParseVersion(m.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if err := validateLicense(m.License); err != nil {
		return err
	}
	rng, err := ParseRange(m.Itervox)
	if err != nil {
		return fmt.Errorf("itervox: %w", err)
	}
	if err := checkDaemonVersion(rng, daemonVersion); err != nil {
		return err
	}
	if len(m.Backends) == 0 {
		return errors.New("backends: name at least one supported backend")
	}
	skillNames := map[string]bool{}
	for i, s := range m.Provides.Skills {
		name := path.Base(s)
		if skillNames[name] {
			return fmt.Errorf("provides.skills[%d]: two skills are named %q", i, name)
		}
		if !regexp.MustCompile(profileNamePattern).MatchString(name) {
			return fmt.Errorf("provides.skills[%d]: the folder name %q must be lower-case letters, digits, '-' or '_'", i, name)
		}
		skillNames[name] = true
	}
	m.verify = map[string][]config.VerifyCheck{}
	provides, _ := raw["provides"].(map[string]any)
	rawProfiles, _ := provides["profiles"].(map[string]any)
	for _, name := range sortedKeys(m.Provides.Profiles) {
		p := m.Provides.Profiles[name]
		at := "provides.profiles." + name
		if p.Backend != "" {
			if _, ok := m.Backends[p.Backend]; !ok {
				return fmt.Errorf("%s.backend: %q is not listed in backends", at, p.Backend)
			}
		}
		for b := range p.Models {
			if _, ok := m.Backends[b]; !ok {
				return fmt.Errorf("%s.models.%s: the backend is not listed in backends", at, b)
			}
		}
		for b := range p.Args {
			if _, ok := m.Backends[b]; !ok {
				return fmt.Errorf("%s.args.%s: the backend is not listed in backends", at, b)
			}
		}
		for _, s := range p.Skills {
			if !skillNames[s] {
				return fmt.Errorf("%s.skills: %q is not one of provides.skills", at, s)
			}
		}
		rawProfile, _ := rawProfiles[name].(map[string]any)
		checks, err := config.ParseVerifyChecks(rawProfile["verify"], at+".verify")
		if err != nil {
			return errors.New(strings.TrimPrefix(err.Error(), "config: "))
		}
		m.verify[name] = checks
		for _, e := range p.RequireEvidence {
			if !config.ValidEvidenceCheckName(e) {
				return fmt.Errorf("%s.require_evidence: %q is not a check name", at, e)
			}
		}
	}
	for i, r := range m.Provides.ReviewerChain {
		if _, ok := m.Provides.Profiles[r]; !ok {
			return fmt.Errorf("provides.reviewer_chain[%d]: %q is not one of provides.profiles", i, r)
		}
	}
	if bad := config.InvalidAgentActions(m.Permissions.AllowedActions); len(bad) > 0 {
		return fmt.Errorf("permissions.allowed_actions: %s not supported (supported: %s)", strings.Join(bad, ", "), strings.Join(config.SupportedAgentActions(), ", "))
	}
	for i, h := range m.Permissions.EgressAllow {
		if !hostRe.MatchString(h) {
			return fmt.Errorf("permissions.egress_allow[%d]: %q is not a host, host:port or *.domain", i, h)
		}
		// The run's own parser: an entry the egress proxy would refuse
		// (a wildcard on a top-level domain) is refused here.
		if _, err := egress.ParseRule(h); err != nil {
			return fmt.Errorf("permissions.egress_allow[%d]: %w", i, err)
		}
	}
	if len(m.Permissions.EgressAllow) > 0 && m.Permissions.Egress != config.EgressAllowlist {
		return errors.New("permissions.egress_allow needs egress: allowlist")
	}
	// The allowlist holds only inside the sandbox (config.ValidateEgress):
	// an envelope that asks for one without it is a promise no run keeps.
	if m.Permissions.Egress == config.EgressAllowlist && m.Permissions.Isolation != config.IsolationProcess {
		return errors.New(`permissions.egress "allowlist" needs isolation: process`)
	}
	for i, p := range slices.Concat(m.Permissions.Lanes.Human, m.Permissions.Lanes.SecondOpinion) {
		if strings.TrimSpace(p) == "" || strings.HasPrefix(p, "!") {
			return fmt.Errorf("permissions.lanes entry %d: %q must be a path pattern (a pack adds paths; it cannot exclude any)", i, p)
		}
	}
	return nil
}

// validateLicense checks an SPDX license expression's shape: ids joined by
// AND, OR or WITH, with parentheses. The id list itself is not embedded.
func validateLicense(s string) error {
	expr := strings.NewReplacer("(", " ( ", ")", " ) ").Replace(s)
	tokens := strings.Fields(expr)
	if len(tokens) == 0 {
		return errors.New("license: name an SPDX license id (e.g. Apache-2.0)")
	}
	depth := 0
	wantID := true
	for _, t := range tokens {
		switch t {
		case "(":
			if !wantID {
				return fmt.Errorf("license: %q is not an SPDX expression", s)
			}
			depth++
		case ")":
			if wantID || depth == 0 {
				return fmt.Errorf("license: %q is not an SPDX expression", s)
			}
			depth--
		case "AND", "OR", "WITH":
			if wantID {
				return fmt.Errorf("license: %q is not an SPDX expression", s)
			}
			wantID = true
		default:
			if !wantID || !spdxIDRe.MatchString(t) {
				return fmt.Errorf("license: %q is not an SPDX expression", s)
			}
			wantID = false
		}
	}
	if wantID || depth != 0 {
		return fmt.Errorf("license: %q is not an SPDX expression", s)
	}
	return nil
}

// ErrIncompatibleDaemon marks a pack whose itervox range excludes this
// daemon's version.
var ErrIncompatibleDaemon = errors.New("incompatible daemon version")

func checkDaemonVersion(rng Range, daemonVersion string) error {
	if daemonVersion == "" || daemonVersion == "dev" {
		return nil
	}
	dv, err := ParseVersion(daemonVersion)
	if err != nil {
		return nil // a development build names no version to check
	}
	// A development build of a release (1.2.0-dev) is checked as 1.2.0.
	dv.Pre = nil
	if !rng.Match(dv) {
		return fmt.Errorf("%w: the pack needs itervox %s, this is %s", ErrIncompatibleDaemon, rng, dv)
	}
	return nil
}
