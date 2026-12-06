package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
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
	return append(packs.Check(workflowPath, packs.DaemonVersion(), cfg, env), checkPackMCPDelivery(workflowPath, cfg, env)...)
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
	repoCursor := false
	if info, err := os.Lstat(filepath.Join(filepath.Dir(workflowPath), filepath.FromSlash(agent.CursorMCPFile))); err == nil && !info.IsDir() {
		repoCursor = true
	}
	for _, rp := range cfg.Packs {
		if len(rp.MCPServers) == 0 {
			continue
		}
		for _, b := range packs.PackBackends {
			if _, listed := rp.Backends[b]; !listed {
				continue
			}
			if r := agent.MCPRouteFor(b); r.Kind == "" {
				warn(rp, "MCP servers are not delivered on %s (%s): a run of this pack's profiles there is refused", b, r.Note)
			}
		}
		if _, listed := rp.Backends[config.BackendCursor]; listed && repoCursor && !rp.CursorApproveRepoMCPs {
			warn(rp, "the repository has its own %s: on Cursor CLI this pack's profiles are refused (--approve-mcps would start the repository's servers too); set packs[].cursor_approve_repo_mcps in .itervox/settings.local.jsonc to allow it", agent.CursorMCPFile)
		}
		if len(cfg.Agent.SSHHosts) > 0 {
			warn(rp, "MCP servers are delivered to local runs only: a run of this pack's profiles on an SSH worker host is refused")
		}
		for _, s := range rp.MCPServers {
			for _, v := range s.Env {
				// A variable requires.env names is reported once, by packs.Check.
				if !strings.HasSuffix(v, "?") && env.Getenv(v) == "" && !slices.Contains(rp.RequiredEnv, v) {
					warn(rp, "MCP server %s needs %s, which the daemon's environment does not set: runs of this pack's profiles are refused until it does", s.Name, v)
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
