package main

import (
	"fmt"
	"strings"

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
	return packs.Check(workflowPath, packs.DaemonVersion(), cfg, doctorPackEnv())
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
