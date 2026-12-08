package packs

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// shape is one node of the manifest's structure: the single Go definition
// both the strict parser (checkShape) and the published JSON Schema
// (Schema) are built from, so the two cannot drift.
type shape struct {
	typ      string // "object", "map", "array", "string", "integer", "boolean"
	desc     string
	props    map[string]*shape // object
	required []string          // object
	items    *shape            // array
	values   *shape            // map: every value
	keys     string            // map: key pattern
	enum     []string          // string
	pattern  string            // string
	minimum  *int              // integer
	constant any
}

func obj(desc string, required []string, props map[string]*shape) *shape {
	return &shape{typ: "object", desc: desc, props: props, required: required}
}

func str(desc string) *shape { return &shape{typ: "string", desc: desc} }

func strEnum(desc string, enum ...string) *shape {
	return &shape{typ: "string", desc: desc, enum: enum}
}

func strPattern(desc, pattern string) *shape {
	return &shape{typ: "string", desc: desc, pattern: pattern}
}

func list(desc string, items *shape) *shape { return &shape{typ: "array", desc: desc, items: items} }

func mapOf(desc, keys string, values *shape) *shape {
	return &shape{typ: "map", desc: desc, keys: keys, values: values}
}

// Patterns shared by the shape and the semantic checks.
const (
	// namePattern is publisher/name, each lowercase [a-z0-9-]
	// (config.PackNamePattern, the one rule).
	namePattern = config.PackNamePattern
	// profileNamePattern names a pack profile (the part after the
	// namespace).
	profileNamePattern = `^[a-z0-9][a-z0-9_-]{0,63}$`
	// envNamePattern is an environment variable name; a trailing "?"
	// marks it optional.
	envNamePattern = `^[A-Za-z_][A-Za-z0-9_]*\??$`
)

var packNameRe = regexp.MustCompile(namePattern)

var envNameRe = regexp.MustCompile(envNamePattern)

// PackBackends are the backends a pack may declare support for (design
// §5), in display order: the one list (backendPattern is built from it).
var PackBackends = []string{"claude", "codex", "cursor", "opencode", "omp"}

// backendPattern is one of PackBackends.
var backendPattern = "^(" + strings.Join(PackBackends, "|") + ")$"

// Support levels for backends.<name>.
const (
	SupportNative  = "native"
	SupportInlined = "inlined"
)

// manifestShape is the itervox-pack.jsonc structure (design §3).
var manifestShape = func() *shape {
	zero := 0
	one := 1
	verify := obj("A check the daemon runs in the run's worktree after a successful run (the profile verify shape).", []string{"name", "run"}, map[string]*shape{
		"name":       strPattern("Check name: lower-case letters, digits, '-' or '_' (not \"ci\").", `^[a-z0-9][a-z0-9_-]{0,31}$`),
		"run":        str("The command line, run by bash in the worktree."),
		"timeout_ms": {typ: "integer", desc: "Kill the check after this many milliseconds (default 600000).", minimum: &one},
	})
	profile := obj("A pack profile. Its name is namespaced <packname>.<profile> in the project.", []string{"soul_file", "instructions_file"}, map[string]*shape{
		"soul_file":         str("SOUL.md inside the pack (relative path)."),
		"instructions_file": str("INSTRUCTIONS.md inside the pack (relative path)."),
		"backend":           strPattern("Default backend; must be listed in backends.", backendPattern),
		"models":            mapOf("Model per backend.", backendPattern, str("Model id.")),
		"args":              mapOf("Extra command-line arguments per backend.", backendPattern, list("Arguments.", str(""))),
		"verify":            list("Checks the daemon runs itself after a successful run.", verify),
		"require_evidence":  list("Checks a run must prove before completion (#80).", strPattern("", `^[a-z0-9][a-z0-9_-]{0,31}$`)),
		"skills":            list("Skill names (a subset of provides.skills).", strPattern("", profileNamePattern)),
	})
	return &shape{
		typ: "object", desc: "An Itervox pack manifest (itervox-pack.jsonc).",
		required: []string{"schema", "name", "version", "license", "itervox", "backends"},
		props: map[string]*shape{
			"$schema":     str("The schema URL, for editor support."),
			"schema":      {typ: "integer", desc: "Manifest schema version; must be 1.", minimum: &zero, constant: 1},
			"name":        strPattern("publisher/name: lowercase letters, digits and '-'.", namePattern),
			"version":     str("The pack's semantic version (MAJOR.MINOR.PATCH)."),
			"title":       str("A short human title."),
			"description": str("One or two sentences."),
			"authors":     list("Authors (\"Name <email>\").", str("")),
			"license":     str("An SPDX license expression (e.g. Apache-2.0)."),
			"itervox":     str("The daemon versions the pack works with: a version range (e.g. \">=0.3.5\")."),
			"backends":    mapOf("Supported backends and how: native or inlined.", backendPattern, strEnum("", SupportNative, SupportInlined)),
			"provides": obj("What the pack provides.", nil, map[string]*shape{
				"profiles":       mapOf("Profiles by pack-local name.", profileNamePattern, profile),
				"reviewer_chain": list("Pack profiles that review, in order.", strPattern("", profileNamePattern)),
				"playbooks":      list("Playbook files (.md, playbook front matter).", str("")),
				"rules":          str("A rules.json file (the rules schema)."),
				"skills":         list("Skill folders, each holding SKILL.md.", str("")),
				"mcp":            str("An mcp.jsonc file of neutral MCP server definitions."),
				"automations":    str("An automations.jsonc file of automation rules."),
				"evals":          str("A directory of eval scenarios."),
			}),
			"requires": obj("What the pack needs on the machine.", nil, map[string]*shape{
				"tools":   list("Programs `itervox doctor` looks for on PATH.", strPattern("", `^[A-Za-z0-9._+-]+$`)),
				"env":     list("Environment variable names (never values); a trailing ? marks one optional.", strPattern("", envNamePattern)),
				"tracker": list("Trackers the pack works with.", strEnum("", "github", "linear", "local")),
			}),
			"permissions": obj("The permissions envelope: a ceiling for, and the defaults of, the pack's profiles.", nil, map[string]*shape{
				"isolation":       strEnum("Process isolation for the pack's agents.", "none", "process"),
				"egress":          strEnum("Network egress: allowlist gives every pack profile egress: allowlist (needs isolation: process).", "off", "allowlist"),
				"egress_allow":    list("Hosts the pack's agents may reach (host, host:port or *.domain).", str("")),
				"egress_defaults": {typ: "boolean", desc: "Add the backend's model API hosts and the package registries."},
				"push":            strEnum("Who pushes: agent, or daemon (patches only).", "agent", "daemon"),
				"permission_mode": strEnum("The agents' permission mode.", "bypass", "sandbox"),
				"lanes": obj("Guardrail lanes the pack's pushes are classified with.", nil, map[string]*shape{
					"human":          list("Paths whose change needs a human approval.", str("")),
					"second_opinion": list("Paths whose change needs a review from another backend.", str("")),
				}),
				"allowed_actions": list("Daemon-backed actions the pack's profiles may use.", str("")),
			}),
		},
	}
}()

// checkShape checks v against s: types, unknown keys, required keys,
// enums, patterns and minimums. Errors name the key path.
func checkShape(v any, s *shape, at string) error {
	label := at
	if label == "" {
		label = "the manifest"
	}
	switch s.typ {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", label)
		}
		for _, k := range sortedKeys(m) {
			child, known := s.props[k]
			if !known {
				return fmt.Errorf("%s: unknown key %q (keys: %s)", label, k, strings.Join(sortedKeys(s.props), ", "))
			}
			if err := checkShape(m[k], child, joinAt(at, k)); err != nil {
				return err
			}
		}
		for _, k := range s.required {
			if _, has := m[k]; !has {
				return fmt.Errorf("%s: %q is required", label, k)
			}
		}
	case "map":
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", label)
		}
		re := regexp.MustCompile(s.keys)
		for _, k := range sortedKeys(m) {
			if !re.MatchString(k) {
				return fmt.Errorf("%s: key %q does not match %s", label, k, s.keys)
			}
			if err := checkShape(m[k], s.values, joinAt(at, k)); err != nil {
				return err
			}
		}
	case "array":
		l, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s must be a list", label)
		}
		for i, e := range l {
			if err := checkShape(e, s.items, fmt.Sprintf("%s[%d]", label, i)); err != nil {
				return err
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", label)
		}
		if len(s.enum) > 0 && !slices.Contains(s.enum, str) {
			return fmt.Errorf("%s: %q is not one of %s", label, str, strings.Join(s.enum, ", "))
		}
		if s.pattern != "" && !regexp.MustCompile(s.pattern).MatchString(str) {
			return fmt.Errorf("%s: %q does not match %s", label, str, s.pattern)
		}
	case "integer":
		n, ok := v.(int)
		if !ok {
			return fmt.Errorf("%s must be a whole number", label)
		}
		if s.minimum != nil && n < *s.minimum {
			return fmt.Errorf("%s: %d is below the minimum %d", label, n, *s.minimum)
		}
		if c, isInt := s.constant.(int); isInt && n != c {
			return fmt.Errorf("%s must be %d", label, c)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s must be true or false", label)
		}
	}
	return nil
}

func joinAt(at, k string) string {
	if at == "" {
		return k
	}
	return at + "." + k
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// jsonSchema renders s as a JSON Schema node.
func (s *shape) jsonSchema() map[string]any {
	out := map[string]any{}
	if s.desc != "" {
		out["description"] = s.desc
	}
	switch s.typ {
	case "object":
		out["type"] = "object"
		out["additionalProperties"] = false
		props := map[string]any{}
		for k, c := range s.props {
			props[k] = c.jsonSchema()
		}
		out["properties"] = props
		if len(s.required) > 0 {
			out["required"] = s.required
		}
	case "map":
		out["type"] = "object"
		out["propertyNames"] = map[string]any{"pattern": s.keys}
		out["additionalProperties"] = s.values.jsonSchema()
	case "array":
		out["type"] = "array"
		out["items"] = s.items.jsonSchema()
	default:
		out["type"] = s.typ
		if len(s.enum) > 0 {
			out["enum"] = s.enum
		}
		if s.pattern != "" {
			out["pattern"] = s.pattern
		}
		if s.minimum != nil {
			out["minimum"] = *s.minimum
		}
		if s.constant != nil {
			out["const"] = s.constant
		}
	}
	return out
}
