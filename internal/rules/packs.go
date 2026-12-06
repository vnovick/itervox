package rules

import (
	"fmt"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// Pack rules (docs/design/packs.md §7): an enabled pack's rules.json is a
// rules layer below the user layer (the lowest precedence), named
// "pack:<packname>". Its rule ids are prefixed "<packname>." so a project
// rule with the same full id replaces the pack's, and its scope.profiles
// entries that name a pack profile (no dot) are namespaced the same way, so a
// pack rule scoped to its own "fixer" profile applies to "<packname>.fixer".
//
// The layer is parsed from the bytes the pack resolver read and checked
// against the lock at load (config.ResolvedPack.RulesData), never re-read
// from the pack directory: a file changed after the load cannot reach a run.

// PackLayerPrefix starts the name of a pack's rules layer.
const PackLayerPrefix = "pack:"

// PackLayerName is the rules layer name of the pack namespaced short.
func PackLayerName(short string) string { return PackLayerPrefix + short }

// PackLayer parses a pack's rules file (raw, read from path) as its layer,
// namespacing ids and profile scopes. An id the prefix makes invalid (too
// long) is the layer's error, so the pack contributes no rules rather than a
// renamed one.
func PackLayer(short, path string, raw []byte) Layer {
	l := Layer{Name: PackLayerName(short), Path: path, Exists: true, Raw: raw, Version: Version(raw)}
	parsed, err := Parse(raw)
	if err != nil {
		l.Err = fmt.Errorf("rules: %s: %w", path, err)
		return l
	}
	out := make([]Rule, 0, len(parsed))
	for _, r := range parsed {
		r.ID = short + "." + r.ID
		if !idRe.MatchString(r.ID) {
			l.Err = fmt.Errorf("rules: %s: id %q is longer than 64 characters with the pack prefix", path, r.ID)
			return l
		}
		if len(r.Scope.Profiles) > 0 {
			profiles := make([]string, len(r.Scope.Profiles))
			for i, p := range r.Scope.Profiles {
				if !strings.Contains(p, ".") && p != DefaultProfile {
					p = short + "." + p
				}
				profiles[i] = p
			}
			r.Scope.Profiles = profiles
		}
		out = append(out, r)
	}
	l.Rules = out
	return l
}

// PackLayers are the rules layers of the enabled packs, in the order the
// load resolved them.
func PackLayers(packs []config.ResolvedPack) []Layer {
	var out []Layer
	for _, p := range packs {
		if p.RulesFile == "" {
			continue
		}
		out = append(out, PackLayer(p.Short, p.RulesFile, p.RulesData))
	}
	return out
}

// ResolveWithPacks is Resolve with the enabled packs' rules layers below
// the user layer. With no pack it is exactly Resolve.
func ResolveWithPacks(workflowPath string, packs []config.ResolvedPack, t Target) Set {
	layers := PackLayers(packs)
	if len(layers) == 0 {
		return Resolve(workflowPath, t)
	}
	return Merge(append(layers, ReadLayers(workflowPath)...)).For(t)
}
