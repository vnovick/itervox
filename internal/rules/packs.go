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

// PackLayerPrefix starts the name of a pack's rules layer.
const PackLayerPrefix = "pack:"

// PackLayerName is the rules layer name of the pack namespaced short.
func PackLayerName(short string) string { return PackLayerPrefix + short }

// ReadPackLayer reads a pack's rules file as its layer, namespacing ids and
// profile scopes. An id the prefix makes invalid (too long) is the layer's
// error, so the pack contributes no rules rather than a renamed one.
func ReadPackLayer(short, path string) Layer {
	l := ReadLayer(PackLayerName(short), path)
	if l.Err != nil || !l.Exists {
		return l
	}
	out := make([]Rule, 0, len(l.Rules))
	for _, r := range l.Rules {
		r.ID = short + "." + r.ID
		if !idRe.MatchString(r.ID) {
			l.Err = fmt.Errorf("rules: %s: id %q is longer than 64 characters with the pack prefix", path, r.ID)
			l.Rules = nil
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

// PackLayers reads the rules layers of the enabled packs, in the order the
// load resolved them.
func PackLayers(packs []config.ResolvedPack) []Layer {
	var out []Layer
	for _, p := range packs {
		if p.RulesFile == "" {
			continue
		}
		out = append(out, ReadPackLayer(p.Short, p.RulesFile))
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
