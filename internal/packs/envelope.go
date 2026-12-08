package packs

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/egress"
)

// The permissions envelope (design §4). A pack's permissions are the
// defaults of its profiles and a ceiling: project settings that would
// loosen them fail the load with an error naming the pack and the key,
// unless the local settings layer sets override_permissions, which the run
// provenance and `itervox doctor` then show.

// withEnvelopeDefaults fills a pack profile's unset isolation, egress,
// push, permission mode and allowed actions from the envelope. An envelope
// with egress: allowlist gives the profile egress: allowlist, the
// envelope's hosts as its egress_allow and its egress_defaults (each only
// when the profile sets none; Looseners refuses a wider one).
func withEnvelopeDefaults(p config.AgentProfile, env config.PackPermissions) config.AgentProfile {
	if p.Isolation == "" {
		p.Isolation = env.Isolation
	}
	if env.Egress == config.EgressAllowlist {
		if p.Egress == "" {
			p.Egress = env.Egress
		}
		if len(p.EgressAllow) == 0 {
			p.EgressAllow = normalizedEgressAllow(env.EgressAllow)
		}
		if p.EgressDefaults == nil && env.EgressDefaults != nil {
			d := *env.EgressDefaults
			p.EgressDefaults = &d
		}
	}
	if p.Push == "" {
		p.Push = env.Push
	}
	if p.PermissionMode == "" {
		p.PermissionMode = env.PermissionMode
	}
	if len(p.AllowedActions) == 0 && len(env.AllowedActions) > 0 {
		// create_issue needs a create_issue_state the manifest cannot set:
		// a pack profile gets the other actions; a project profile of the
		// same name that sets the state may still use it (the ceiling
		// allows it).
		for _, a := range env.AllowedActions {
			if a != config.AgentActionCreateIssue || strings.TrimSpace(p.CreateIssueState) != "" {
				p.AllowedActions = append(p.AllowedActions, a)
			}
		}
	}
	return p
}

// Loosening is one way project settings loosen a pack's envelope.
type Loosening struct {
	// Profile is the namespaced pack profile, "" for a project-wide key.
	Profile string
	// Key is the envelope key (isolation, egress, egress_allow,
	// egress_defaults, push, permission_mode, allowed_actions, lanes.human,
	// lanes.second_opinion, guardrails.enabled).
	Key string
	// Detail says what the project sets instead.
	Detail string
}

func (l Loosening) String() string {
	if l.Profile == "" {
		return l.Key + ": " + l.Detail
	}
	return l.Profile + ": " + l.Key + ": " + l.Detail
}

// Looseners lists how cfg loosens rp's envelope.
func Looseners(cfg *config.Config, rp config.ResolvedPack) []Loosening {
	env := rp.Permissions
	var out []Loosening
	for _, name := range slices.Concat(rp.Profiles, rp.ShadowedProfiles) {
		p, ok := cfg.Agent.Profiles[name]
		if !ok {
			continue
		}
		if env.Isolation == config.IsolationProcess {
			if eff := config.ResolveIsolation(p.Isolation, cfg.Agent.Isolation); eff != config.IsolationProcess {
				out = append(out, Loosening{name, "isolation", fmt.Sprintf("the project runs it with isolation %q; the pack requires %q", eff, env.Isolation)})
			}
		}
		out = append(out, egressLooseners(name, p, cfg.Agent, env)...)
		if env.Push == config.PushDaemon {
			eff := p.Push
			if eff == "" {
				eff = cfg.Agent.Push
			}
			if eff != config.PushDaemon {
				out = append(out, Loosening{name, "push", fmt.Sprintf("the project sets push %q; the pack requires %q", eff, env.Push)})
			}
		}
		// Anything but sandbox runs as bypass (agent.ParsePermissionMode).
		if env.PermissionMode == "sandbox" && p.PermissionMode != "sandbox" {
			eff := p.PermissionMode
			if eff == "" {
				eff = "bypass"
			}
			out = append(out, Loosening{name, "permission_mode", fmt.Sprintf("the project sets permission_mode %q; the pack requires \"sandbox\"", eff)})
		}
		if len(env.AllowedActions) > 0 {
			var extra []string
			for _, a := range p.AllowedActions {
				if !slices.Contains(env.AllowedActions, a) {
					extra = append(extra, a)
				}
			}
			if len(extra) > 0 {
				out = append(out, Loosening{name, "allowed_actions", fmt.Sprintf("the project allows %s; the pack allows only %s", strings.Join(extra, ", "), strings.Join(env.AllowedActions, ", "))})
			}
		}
	}
	lanes := cfg.Guardrails.Lanes
	for _, l := range []struct {
		key           string
		pack, project []string
	}{{"lanes.human", env.LanesHuman, lanes.Human}, {"lanes.second_opinion", env.LanesSecondOpinion, lanes.SecondOpinion}} {
		for _, p := range l.pack {
			if slices.Contains(l.project, "!"+p) {
				out = append(out, Loosening{"", l.key, fmt.Sprintf("guardrails.lanes excludes %q, which the pack puts in this lane", p)})
			}
		}
	}
	if !cfg.Guardrails.Enabled && (env.Push == config.PushDaemon || len(env.LanesHuman)+len(env.LanesSecondOpinion) > 0) {
		out = append(out, Loosening{"", "guardrails.enabled", "the project turns the guardrails off; the pack's push mode and lanes need them"})
	}
	return out
}

// applyEnvelope adds the pack's lane paths to the guardrails lanes (a
// stricter set for every run: lanes are project-wide) and refuses
// loosening project settings, or records them under override_permissions.
func applyEnvelope(cfg *config.Config, rp *config.ResolvedPack) error {
	env := rp.Permissions
	cfg.Guardrails.Lanes.Human = addLanePaths(cfg.Guardrails.Lanes.Human, env.LanesHuman)
	cfg.Guardrails.Lanes.SecondOpinion = addLanePaths(cfg.Guardrails.Lanes.SecondOpinion, env.LanesSecondOpinion)
	loose := Looseners(cfg, *rp)
	rp.EgressEnforced = env.Egress == config.EgressAllowlist && !slices.ContainsFunc(loose, func(l Loosening) bool {
		return strings.HasPrefix(l.Key, "egress")
	})
	if len(loose) == 0 {
		return nil
	}
	if !rp.OverridePermissions {
		l := loose[0]
		return fmt.Errorf("packs: %s: project settings loosen the pack's permissions envelope: %s (to allow it, set override_permissions: true on this pack in .itervox/settings.local.jsonc)", rp.Ref(), l)
	}
	for _, l := range loose {
		rp.Loosened = append(rp.Loosened, l.String())
	}
	slog.Warn("packs: override_permissions lets project settings loosen the pack's envelope", "pack", rp.Ref(), "loosened", rp.Loosened)
	return nil
}

// addLanePaths appends the pack's paths the lane does not list yet. A path
// the project excludes ("!path") is not re-added: Looseners reports it.
func addLanePaths(lane, pack []string) []string {
	if len(pack) == 0 {
		return lane
	}
	out := slices.Clone(lane)
	for _, p := range pack {
		if !slices.Contains(out, p) && !slices.Contains(out, "!"+p) {
			out = append(out, p)
		}
	}
	return out
}

// egressLooseners lists how profile p (a pack profile, name) runs with a
// wider network than an envelope with egress: allowlist allows: another
// egress mode, a host (the profile's or agent.egress_allow) no envelope
// entry covers, or the default hosts the envelope turned off.
func egressLooseners(name string, p config.AgentProfile, a config.AgentConfig, env config.PackPermissions) []Loosening {
	if env.Egress != config.EgressAllowlist {
		return nil
	}
	if eff := config.ResolveEgressMode(p.Egress, a.Egress); eff != config.EgressAllowlist {
		return []Loosening{{name, "egress", fmt.Sprintf("the project runs it with egress %q; the pack requires %q", eff, env.Egress)}}
	}
	var out []Loosening
	ceiling := parseEgressRules(env.EgressAllow)
	var wider []string
	for _, h := range slices.Concat(a.EgressAllow, p.EgressAllow) {
		r, err := egress.ParseRule(h)
		if err != nil || !slices.ContainsFunc(ceiling, func(c egress.Rule) bool { return ruleCovers(c, r) }) {
			if !slices.Contains(wider, h) {
				wider = append(wider, h)
			}
		}
	}
	if len(wider) > 0 {
		out = append(out, Loosening{name, "egress_allow", fmt.Sprintf("the project lets it reach %s, outside the pack's egress_allow", strings.Join(wider, ", "))})
	}
	if env.EgressDefaults != nil && !*env.EgressDefaults {
		eff := a.EgressDefaults
		if p.EgressDefaults != nil {
			eff = *p.EgressDefaults
		}
		if eff {
			out = append(out, Loosening{name, "egress_defaults", "the project adds the default model API and registry hosts; the pack turns them off"})
		}
	}
	return out
}

// normalizedEgressAllow is hosts as the config loader writes them
// (egress.Rule.String); the manifest check already refused a bad entry.
func normalizedEgressAllow(hosts []string) []string {
	var out []string
	for _, r := range parseEgressRules(hosts) {
		out = append(out, r.String())
	}
	return out
}

func parseEgressRules(hosts []string) []egress.Rule {
	var out []egress.Rule
	for _, h := range hosts {
		if r, err := egress.ParseRule(h); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// ruleCovers reports whether everything rule r allows, ceiling c allows
// too: the same host (or a subdomain of a wildcard's domain) on ports c
// allows (a rule without a port is egress.DefaultPorts).
func ruleCovers(c, r egress.Rule) bool {
	switch {
	case c.Wildcard:
		if !strings.HasSuffix(r.Host, "."+c.Host) && (!r.Wildcard || r.Host != c.Host) {
			return false
		}
	case r.Wildcard || r.Host != c.Host:
		return false
	}
	if c.Port == r.Port {
		return true
	}
	return c.Port == 0 && slices.Contains(egress.DefaultPorts, r.Port)
}
