package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/packs"
)

// doctorPackEnv is what doctor's packs section reads from the machine; a
// variable for tests.
var doctorPackEnv = packs.DefaultCheckEnv

// checkPacks is doctor's "Packs" section (docs/design/packs.md §11): missing
// tools, lock mismatches, a loosened envelope, unsupported backends and
// incompatible daemon versions, for every enabled pack. It works from the
// settings files when the workflow did not load (cfg nil), so a lock
// mismatch that stops the load is still named here.
func checkPacks(workflowPath string, cfg *config.Config) []packs.Finding {
	env := doctorPackEnv()
	return slices.Concat(packs.Check(workflowPath, packs.DaemonVersion(), cfg, env), checkPackBackends(cfg), checkPackMCPDelivery(workflowPath, cfg, env))
}

// checkPackBackends warns about a profile of an enabled pack (or a project
// profile shadowing one) that runs on a backend the pack does not list.
// The backend is the dispatch resolver's (orchestrator.ProfileBackend), so
// doctor checks the backend a run really uses.
func checkPackBackends(cfg *config.Config) []packs.Finding {
	if cfg == nil {
		return nil
	}
	var out []packs.Finding
	for _, rp := range cfg.Packs {
		for _, name := range slices.Concat(rp.Profiles, rp.ShadowedProfiles) {
			prof, ok := cfg.Agent.Profiles[name]
			if !ok {
				continue
			}
			b := orchestrator.ProfileBackend(cfg.Agent.Command, cfg.Agent.Backend, prof)
			if f, bad := packs.UnsupportedBackendFinding(rp, name, b); bad {
				out = append(out, f)
			}
		}
	}
	return out
}

// packMCPProfiles are the profiles of cfg whose runs get rp's MCP servers,
// by the worker's own rule (orchestrator.PackDeliveredTo): a project
// profile shadowing a pack profile gets none, so doctor predicts no
// refusal for it.
func packMCPProfiles(cfg *config.Config, rp config.ResolvedPack) []string {
	var out []string
	for _, name := range slices.Concat(rp.Profiles, rp.ShadowedProfiles) {
		prof, ok := cfg.Agent.Profiles[name]
		if !ok {
			continue
		}
		if got, ok := orchestrator.PackDeliveredTo(cfg.Packs, prof); ok && got.Ref() == rp.Ref() {
			out = append(out, name)
		}
	}
	return out
}

// checkPackMCPDelivery reports where an enabled pack's MCP servers cannot be
// delivered (docs/design/packs.md §5.3), so the refusal a run would meet is
// visible before any run: a listed backend with no route (omp on this
// build), Cursor CLI with the repository's own .cursor/mcp.json and no
// local opt-in, SSH workers, and required server variables the daemon's
// environment lacks.
func checkPackMCPDelivery(workflowPath string, cfg *config.Config, env packs.CheckEnv) []packs.Finding {
	if cfg == nil {
		return nil
	}
	var out []packs.Finding
	warn := func(rp config.ResolvedPack, format string, a ...any) {
		out = append(out, packs.Finding{Severity: packs.SeverityWarning, Pack: rp.Ref(), Message: fmt.Sprintf(format, a...)})
	}
	for _, rp := range cfg.Packs {
		profiles := packMCPProfiles(cfg, rp)
		if len(rp.MCPServers) == 0 || len(profiles) == 0 {
			continue // no run of this pack gets its MCP servers
		}
		for _, b := range packs.PackBackends {
			if _, listed := rp.Backends[b]; !listed {
				continue
			}
			if r := agent.MCPRouteFor(b); r.Kind == "" {
				warn(rp, "MCP servers are not delivered on %s (%s): a run of this pack's profiles there is refused", b, r.Note)
			}
		}
		if _, listed := rp.Backends[config.BackendCursor]; listed {
			// The run's own rule (orchestrator.CursorRepoMCPRefusal), read on
			// the project checkout every worktree is made from.
			if err := orchestrator.CursorRepoMCPRefusal(filepath.Dir(workflowPath), rp); err != nil {
				warn(rp, "on Cursor CLI a run of this pack's profiles is refused: %v", err)
			}
		}
		if len(cfg.Agent.SSHHosts) > 0 {
			warn(rp, "MCP servers are delivered to local runs only: a run of this pack's profiles on an SSH worker host is refused")
		}
		// The run's own rule (config.PackEnvAvailability): a variable the
		// daemon lacks, or one a profile's run strips (push: daemon).
		seen := map[string]bool{}
		for _, name := range profiles {
			unset := orchestrator.PatchOutRunUnset(cfg, cfg.Agent.Profiles[name])
			for _, s := range rp.MCPServers {
				_, missing := config.PackEnvAvailability(s.Env, env.LookupEnv, unset)
				for _, v := range missing {
					_, set := env.LookupEnv(v)
					key := s.Name + "\x00" + v
					switch {
					case seen[key]:
					case !set && slices.Contains(rp.RequiredEnv, v):
						// requires.env names it: packs.Check reports it once.
					case !set:
						warn(rp, "MCP server %s needs %s, which the daemon's environment does not set: runs of this pack's profiles are refused until it does", s.Name, v)
					default:
						warn(rp, "MCP server %s needs %s, which a run of %s does not get (push: daemon removes forge and tracker credentials): that run is refused", s.Name, v, name)
					}
					seen[key] = true
				}
			}
		}
	}
	return out
}

func renderPacksCheck(b *strings.Builder, findings []packs.Finding, cfg *config.Config) {
	var enabled []string
	if cfg != nil {
		for _, p := range cfg.Packs {
			label := p.Ref()
			if p.OverridePermissions {
				label += " (override_permissions)"
			}
			enabled = append(enabled, label)
		}
	}
	if len(findings) == 0 && len(enabled) == 0 {
		return
	}
	b.WriteString("\nPacks\n")
	if len(enabled) > 0 {
		fmt.Fprintf(b, "  enabled: %s\n", strings.Join(enabled, ", "))
	}
	for _, f := range findings {
		label := "info"
		switch f.Severity {
		case packs.SeverityError:
			label = "ERROR"
		case packs.SeverityWarning:
			label = "WARNING"
		}
		if f.Pack != "" {
			fmt.Fprintf(b, "  %s: %s: %s\n", label, f.Pack, f.Message)
		} else {
			fmt.Fprintf(b, "  %s: %s\n", label, f.Message)
		}
	}
}
