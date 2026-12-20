package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// An approved plan's checks ("done means") join the #80 evidence gate.
// Approving a plan writes them next to the plan's handoff file, in the
// issue's handoff dir, which the worker commits after each run. Every later
// worker run of the issue reads that file, so the checks stay required
// across retries and a recreated workspace, until another plan replaces
// them. Each check is required under the name plan-<n>.

// PlanChecksRelPath is the approved plan's checks in the workspace. Not a
// .md file, so the Prior Agent Handoffs block does not show it.
const PlanChecksRelPath = HandoffDirRelPath + "/plan-checks.json"

// Bounds on what a run reads back: a plan has at most 10 checks
// (issueplan.MaxListItems); the rest is room for a hand edit.
const (
	maxPlanChecks         = 20
	maxPlanCheckBytes     = 1200
	maxPlanChecksFileSize = 64 << 10
)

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

// readPlanChecks returns the approved plan's checks recorded in wsPath, or
// nil when there are none. An unreadable or malformed file counts as none,
// with the reason; so does a symlink or anything else that is not a
// regular file in the worktree (read through its root, never blocking).
// Worker goroutine.
func readPlanChecks(wsPath string) ([]string, error) {
	if wsPath == "" {
		return nil, nil
	}
	root, err := os.OpenRoot(wsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(PlanChecksRelPath)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	notRegular := fmt.Errorf("%s is not a regular file under %d bytes", PlanChecksRelPath, maxPlanChecksFileSize)
	if !info.Mode().IsRegular() || info.Size() > maxPlanChecksFileSize {
		return nil, notRegular
	}
	data, truncated, err := readInRoot(root, PlanChecksRelPath, maxPlanChecksFileSize)
	if errors.Is(err, fs.ErrNotExist) || truncated {
		return nil, notRegular // swapped since the Lstat
	}
	if err != nil {
		return nil, err
	}
	var f planChecksFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", PlanChecksRelPath, err)
	}
	return cleanPlanChecks(f.Checks), nil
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
