package skills

import "sort"

// detectOmpProjectCode reports the project-level omp extension modules and
// hook modules. omp loads them from the repository's `.omp/` without asking
// whether the directory is trusted (omp docs/extensions.md:
// "isProjectTrusted() — always true; OMP does not ask for per-directory
// trust before loading project inputs"), so a cloned or agent-edited
// repository runs this code in every omp session started there. An info
// finding, so operators notice; nothing is wrong with the files themselves.
func detectOmpProjectCode(inv *Inventory) []InventoryIssue {
	var paths []string
	for _, e := range inv.Extensions {
		if e.Provider == providerOmp && e.NoTrustStep {
			paths = append(paths, e.FilePath)
		}
	}
	extensions := len(paths)
	for _, h := range inv.Hooks {
		if h.Provider == providerOmp && h.Source == sourceOmpProject {
			paths = append(paths, h.Command)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	return []InventoryIssue{{
		ID:       "OMP_PROJECT_CODE",
		Severity: "info",
		Title:    "Project omp extensions or hooks run code in omp without a trust step",
		Description: "This repository's .omp/ holds " + itoa(extensions) + " extension module(s) and " +
			itoa(len(paths)-extensions) + " hook module(s). omp loads project extensions and hooks " +
			"without asking whether the directory is trusted, so they run in every omp session " +
			"started here. Review them like any other code that runs on this machine.",
		Affected: paths,
	}}
}
