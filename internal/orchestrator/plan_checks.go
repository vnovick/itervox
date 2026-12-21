package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// An approved plan's checks ("done means") join the #80 evidence gate.
// The run that takes an approved plan writes them next to the plan's
// handoff file, in the issue's handoff dir (plan-checks.json), for the
// agent to read. What every worker run requires comes from the daemon's
// own record instead: the approved plan in the plan store, read through
// SetPlanChecksSource, never from that file, which the agent can delete or
// edit. The checks stay required across retries and a recreated workspace
// while the plan is approved, until another plan replaces it. Each check
// is required under the name plan-<n>.

// PlanChecksRelPath is the approved plan's checks in the workspace. Not a
// .md file, so the Prior Agent Handoffs block does not show it.
const PlanChecksRelPath = HandoffDirRelPath + "/plan-checks.json"

// Bounds on the checks a run requires: a plan has at most 10 checks
// (issueplan.MaxListItems); the rest is room for a hand edit.
const (
	maxPlanChecks     = 20
	maxPlanCheckBytes = 1200
)

// SetPlanChecksSource sets where a worker run reads its issue's approved
// plan's checks: cmd/itervox reads the plan store (the checks of an
// approved plan, nil when the issue has none). Daemon-owned, unlike the
// worktree's plan-checks.json. Set before Run; unset, no plan checks are
// required.
func (o *Orchestrator) SetPlanChecksSource(fn func(identifier string) []string) {
	o.planChecksSource = fn
}

// approvedPlanChecks returns the checks identifier's approved plan
// requires, cleaned and bounded. Worker goroutine.
func (o *Orchestrator) approvedPlanChecks(identifier string) []string {
	if o.planChecksSource == nil {
		return nil
	}
	return cleanPlanChecks(o.planChecksSource(identifier))
}

type planChecksFile struct {
	Checks []string `json:"checks"`
}

// planCheckName is the evidence name of the plan's i-th check (0-based).
func planCheckName(i int) string { return fmt.Sprintf("plan-%d", i+1) }

// cleanPlanChecks trims, drops blanks and bounds the list.
func cleanPlanChecks(checks []string) []string {
	var out []string
	for _, c := range checks {
		c = strings.Join(strings.Fields(c), " ")
		if c == "" {
			continue
		}
		if len(c) > maxPlanCheckBytes {
			c = strings.ToValidUTF8(c[:maxPlanCheckBytes], "") + "…"
		}
		out = append(out, c)
		if len(out) == maxPlanChecks {
			break
		}
	}
	return out
}

// writePlanChecks records an approved plan's checks in wsPath, replacing
// those of an earlier plan. A plan without checks removes the file. Worker
// goroutine.
func writePlanChecks(wsPath string, checks []string) error {
	checks = cleanPlanChecks(checks)
	root, err := os.OpenRoot(wsPath)
	if errors.Is(err, fs.ErrNotExist) && len(checks) == 0 {
		return nil // no workspace: no earlier plan's checks to remove
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if len(checks) == 0 {
		if err := root.Remove(PlanChecksRelPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(planChecksFile{Checks: checks}, "", "  ")
	if err != nil {
		return err
	}
	return writeInRoot(root, PlanChecksRelPath, append(data, '\n'), 0o644)
}

// planEvidenceNames are the evidence names of checks: plan-1, plan-2, ….
func planEvidenceNames(checks []string) []string {
	names := make([]string, len(checks))
	for i := range checks {
		names[i] = planCheckName(i)
	}
	return names
}

// buildPlanChecksBlock tells the agent what each plan-<n> check means.
// Empty when there are none.
func buildPlanChecksBlock(checks []string) string {
	if len(checks) == 0 {
		return ""
	}
	lines := []string{
		"### Approved plan checks",
		"",
		"The approved plan says the work is done when these hold. Prove each one with an entry under its name (a command you ran and its output):",
		"",
	}
	for i, c := range checks {
		lines = append(lines, fmt.Sprintf("- `%s`: %s", planCheckName(i), c))
	}
	return strings.Join(lines, "\n")
}
