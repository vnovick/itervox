package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// mergePRUnboundedProfiles (#398) are the agent profiles that may call
// merge_pr while dependencies.stacked_prs is on and agent.merge_pr
// .allowed_bases is empty: their merge_pr merges into any base, the
// default branch included, as far as the daemon's login may. Sorted; nil
// when stacked PRs are off or a base list is set.
func mergePRUnboundedProfiles(cfg *config.Config) []string {
	if cfg == nil || !cfg.Dependencies.StackedPRs || len(cfg.Agent.MergePR.AllowedBases) > 0 {
		return nil
	}
	var out []string
	for name, p := range cfg.Agent.Profiles {
		if slices.Contains(p.AllowedActions, config.AgentActionMergePR) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// renderMergePRUnboundedProfiles writes doctor's agent.merge_pr warning.
func renderMergePRUnboundedProfiles(b *strings.Builder, profiles []string) {
	if len(profiles) == 0 {
		return
	}
	fmt.Fprintf(b, "WARNING: dependencies.stacked_prs is on and %s may call merge_pr, but agent.merge_pr.allowed_bases is empty: merge_pr merges into any base, the default branch included — list the stack branches it may merge into (e.g. [\"stack/*\"])\n",
		"profile "+strings.Join(profiles, ", profile "))
}
