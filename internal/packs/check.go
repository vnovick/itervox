package packs

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// Severity levels of a doctor finding.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Finding is one thing `itervox doctor` reports about the enabled packs.
type Finding struct {
	Severity string `json:"severity"`
	// Pack is the pack's name (or name@version once resolved).
	Pack    string `json:"pack,omitempty"`
	Message string `json:"message"`
}

// CheckEnv is what Check reads from the machine; tests swap it.
type CheckEnv struct {
	LookPath func(string) (string, error)
	// LookupEnv reads the daemon's environment the way a run does
	// (config.PackEnvAvailability): a set but empty variable is set.
	LookupEnv func(string) (string, bool)
}

// DefaultCheckEnv reads PATH and the process environment.
func DefaultCheckEnv() CheckEnv {
	return CheckEnv{LookPath: exec.LookPath, LookupEnv: os.LookupEnv}
}

// Check is doctor's packs section: for every enabled pack, whether an
// installed version matches and its files match the lock, whether this
// daemon's version is in its range, missing tools and environment
// variables, a loosened envelope (refused, or allowed by
// override_permissions), and pack profiles set to a backend the pack does
// not list (doctor adds that one: cmd/itervox works a profile's backend out
// with the dispatch resolver). cfg is the loaded configuration, nil when it
// did not load: the checks then work from the settings files alone.
func Check(workflowPath, daemonVersion string, cfg *config.Config, env CheckEnv) []Finding {
	entries, _, err := config.ReadPackEntries(workflowPath)
	if err != nil {
		return []Finding{{Severity: SeverityError, Message: err.Error()}}
	}
	if len(entries) == 0 {
		return nil
	}
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return []Finding{{Severity: SeverityError, Message: err.Error()}}
	}
	var out []Finding
	for _, e := range entries {
		p, _, err := selectInstalled(workflowPath, lock, e, daemonVersion)
		if err != nil {
			msg := err.Error()
			var mm *LockMismatchError
			switch {
			case errors.As(err, &mm):
				msg = "lock mismatch: " + msg
			}
			out = append(out, Finding{Severity: SeverityError, Pack: e.Name, Message: msg})
			continue
		}
		m := p.Manifest
		ref := m.Ref()
		for _, t := range m.Requires.Tools {
			if _, err := env.LookPath(t); err != nil {
				out = append(out, Finding{Severity: SeverityWarning, Pack: ref, Message: fmt.Sprintf("required tool %q is not on PATH", t)})
			}
		}
		_, missing := config.PackEnvAvailability(m.Requires.Env, env.LookupEnv, nil)
		for _, v := range missing {
			out = append(out, Finding{Severity: SeverityWarning, Pack: ref, Message: fmt.Sprintf("required environment variable %s is not set", v)})
		}
		for _, n := range p.Notes {
			out = append(out, Finding{Severity: SeverityInfo, Pack: ref, Message: n})
		}
		if e.CursorApproveRepoMCPs {
			out = append(out, Finding{Severity: SeverityInfo, Pack: ref, Message: "cursor_approve_repo_mcps is on (local layer): on Cursor CLI the repository's own MCP servers are approved along with the pack's"})
		}
		if cfg == nil {
			if f, ok := egressFinding(m, ref, true); ok {
				out = append(out, f)
			}
			continue
		}
		if len(m.Requires.Tracker) > 0 && cfg.Tracker.Kind != "" && cfg.Tracker.Kind != "memory" && !slices.Contains(m.Requires.Tracker, cfg.Tracker.Kind) {
			out = append(out, Finding{Severity: SeverityWarning, Pack: ref, Message: fmt.Sprintf("the project's tracker is %s; the pack works with %s", cfg.Tracker.Kind, strings.Join(m.Requires.Tracker, ", "))})
		}
		rp, ok := resolvedPack(cfg, e.Name)
		if !ok {
			continue
		}
		if f, ok := egressFinding(m, ref, rp.EgressEnforced); ok {
			out = append(out, f)
		}
		if rp.OverridePermissions {
			if len(rp.Loosened) == 0 {
				out = append(out, Finding{Severity: SeverityInfo, Pack: ref, Message: "override_permissions is on (local layer); nothing loosens the envelope now"})
			}
			for _, l := range rp.Loosened {
				out = append(out, Finding{Severity: SeverityWarning, Pack: ref, Message: "loosened envelope (override_permissions, local layer): " + l})
			}
		}
	}
	return out
}

// egressFinding says how the envelope's egress: allowlist holds: enforced
// is the resolved pack's EgressEnforced (every profile runs with the
// envelope's egress; config load already required isolation: process).
func egressFinding(m Manifest, ref string, enforced bool) (Finding, bool) {
	if m.Permissions.Egress != config.EgressAllowlist {
		return Finding{}, false
	}
	if !enforced {
		return Finding{Severity: SeverityWarning, Pack: ref, Message: `egress "allowlist" is not enforced on every profile: override_permissions (local layer) lets the project widen it (see the loosened envelope)`}, true
	}
	reach := "only the hosts in its egress_allow"
	if len(m.Permissions.EgressAllow) == 0 {
		reach = "no host of its own"
	}
	switch d := m.Permissions.EgressDefaults; {
	case d == nil:
		reach += ", plus the default model API and package registry hosts unless agent.egress_defaults is off"
	case *d:
		reach += ", plus the default model API and package registry hosts"
	}
	return Finding{Severity: SeverityInfo, Pack: ref, Message: fmt.Sprintf(`egress "allowlist" is enforced: the pack's profiles run sandboxed (isolation: process) with egress: allowlist, reaching %s`, reach)}, true
}

// UnsupportedBackendFinding is doctor's warning for a profile of rp that
// runs on backend (as the dispatch resolver works it out), or nothing when
// the pack lists that backend.
func UnsupportedBackendFinding(rp config.ResolvedPack, profile, backend string) (Finding, bool) {
	if _, listed := rp.Backends[backend]; listed || backend == "" {
		return Finding{}, false
	}
	return Finding{Severity: SeverityWarning, Pack: rp.Ref(), Message: fmt.Sprintf("profile %s runs on backend %s, which the pack does not support (%s)", profile, backend, strings.Join(sortedKeys(rp.Backends), ", "))}, true
}

func resolvedPack(cfg *config.Config, name string) (config.ResolvedPack, bool) {
	i := slices.IndexFunc(cfg.Packs, func(p config.ResolvedPack) bool { return p.Name == name })
	if i < 0 {
		return config.ResolvedPack{}, false
	}
	return cfg.Packs[i], true
}

// HasErrors reports whether any finding is an error.
func HasErrors(findings []Finding) bool {
	return slices.ContainsFunc(findings, func(f Finding) bool { return f.Severity == SeverityError })
}
