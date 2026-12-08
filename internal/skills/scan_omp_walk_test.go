package skills

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The walk rules below follow omp's packages/coding-agent/src:
// discovery/builtin.ts getAncestorDirs / getProjectAncestorDirs /
// findNearestProjectConfigDir / getConfigDirs, task/discovery.ts +
// config.ts findAllNearestProjectConfigDirs, and docs/context-files.md.

func ompSkillNames(inv *Inventory) []string {
	var out []string
	for _, s := range inv.Skills {
		if s.Provider == providerOmp {
			out = append(out, s.Name)
		}
	}
	return out
}

func ompDocPaths(inv *Inventory) []string {
	var out []string
	for _, d := range inv.Instructions {
		if d.Provider == providerOmp {
			out = append(out, d.FilePath)
		}
	}
	return out
}

func writeOmpSkill(t *testing.T, ompDir, name string) {
	t.Helper()
	writeFile(t, filepath.Join(ompDir, "skills", name, "SKILL.md"), "---\ndescription: "+name+"\n---\nbody\n")
}

// TestScanOmpMonorepoSubfolderSeesParentOmp: a project in a monorepo
// subfolder reads the repository's .omp the way omp does — skills from every
// ancestor up to the repository root (closest first, nothing above it), the
// context files from the nearest non-empty .omp only, agents from the
// nearest .omp/agents, and commands, extensions, tools and hooks from the
// project's own .omp only.
func TestScanOmpMonorepoSubfolderSeesParentOmp(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	repo := filepath.Join(base, "repo")
	app := filepath.Join(repo, "packages", "app")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(app, 0o755))

	writeOmpSkill(t, filepath.Join(base, ".omp"), "outside") // above the repository root
	repoOmp := filepath.Join(repo, ".omp")
	writeOmpSkill(t, repoOmp, "repo-skill")
	writeFile(t, filepath.Join(repoOmp, "AGENTS.md"), "# repo\n")
	writeFile(t, filepath.Join(repoOmp, "SYSTEM_TEMPLATE.md"), "{{base}}\n")
	writeFile(t, filepath.Join(repoOmp, "agents", "reviewer.md"), "---\nname: reviewer\ndescription: Review.\n---\nx\n")
	writeFile(t, filepath.Join(repoOmp, "commands", "deploy.md"), "Deploy.\n")
	writeFile(t, filepath.Join(repoOmp, "extensions", "guard.ts"), "x")
	writeFile(t, filepath.Join(repoOmp, "tools", "t.ts"), "x")
	writeFile(t, filepath.Join(repoOmp, "hooks", "pre", "bash.ts"), "x")

	// The subfolder has no .omp: the repository's is the nearest.
	inv, err := Scan(app, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Equal(t, []string{"repo-skill"}, ompSkillNames(inv), "the walk stops at the repository root")
	assert.ElementsMatch(t, []string{filepath.Join(repoOmp, "AGENTS.md"), filepath.Join(repoOmp, "SYSTEM_TEMPLATE.md")}, ompDocPaths(inv))
	agents := ompOnly(inv.Subagents, func(a Subagent) string { return a.Provider })
	require.Len(t, agents, 1)
	assert.Equal(t, sourceOmpProject, agents[0].Source)
	assert.Empty(t, inv.Commands, "commands are read from the project's own .omp only")
	assert.Empty(t, inv.Extensions, "extensions are cwd-only (docs/extension-loading.md)")
	assert.Empty(t, inv.Tools)
	assert.Empty(t, ompOnly(inv.Hooks, func(h HookEntry) string { return h.Provider }))
	assert.Empty(t, issuesWithID(Analyze(inv, AnalyzeInputs{}), "OMP_PROJECT_CODE"))

	// The subfolder's own non-empty .omp is now the nearest: its skills come
	// first, the repository's still load, and the repository's AGENTS.md
	// does not (omp never falls back to a farther .omp for context files).
	appOmp := filepath.Join(app, ".omp")
	writeOmpSkill(t, appOmp, "app-skill")
	writeFile(t, filepath.Join(appOmp, "commands", "local.md"), "Local.\n")
	inv, err = Scan(app, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Equal(t, []string{"app-skill", "repo-skill"}, ompSkillNames(inv))
	assert.Empty(t, ompDocPaths(inv))
	require.Len(t, inv.Commands, 1)
	assert.Equal(t, "local", inv.Commands[0].Name)
	assert.Len(t, ompOnly(inv.Subagents, func(a Subagent) string { return a.Provider }), 1, "agents still come from the nearest .omp/agents")

	// An empty .omp is skipped by the nearest-dir search.
	require.NoError(t, os.RemoveAll(filepath.Join(appOmp, "skills")))
	require.NoError(t, os.RemoveAll(filepath.Join(appOmp, "commands")))
	inv, err = Scan(app, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Contains(t, ompDocPaths(inv), filepath.Join(repoOmp, "AGENTS.md"))
}

// TestScanOmpWalkWithoutRepository: with no repository the walk runs to the
// home directory, which is never part of it.
func TestScanOmpWalkWithoutRepository(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "work")
	app := filepath.Join(work, "app")
	require.NoError(t, os.MkdirAll(app, 0o755))
	writeOmpSkill(t, filepath.Join(work, ".omp"), "work-skill")
	writeOmpSkill(t, filepath.Join(home, ".omp"), "home-skill") // the user config root, not a project

	inv, err := Scan(app, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Equal(t, []string{"work-skill"}, ompSkillNames(inv))

	// An inactive default user layout (.omp/agent/) is not a project anchor
	// without a repository.
	writeFile(t, filepath.Join(work, ".omp", "agent", "AGENTS.md"), "x")
	inv, err = Scan(app, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Empty(t, ompSkillNames(inv))
}

// TestScanOmpAgentsWalkPastRepositoryRoot: the task-agent search is the
// nearest .omp/agents up to the filesystem root, not bounded by the
// repository (config.ts findAllNearestProjectConfigDirs).
func TestScanOmpAgentsWalkPastRepositoryRoot(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	repo := filepath.Join(base, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	writeFile(t, filepath.Join(base, ".omp", "agents", "far.md"), "---\nname: far\ndescription: Far.\n---\nx\n")
	inv, err := Scan(repo, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	agents := ompOnly(inv.Subagents, func(a Subagent) string { return a.Provider })
	require.Len(t, agents, 1)
	assert.Equal(t, "far", agents[0].Name)
}

// TestResolveOmpWalkPluginRegistry: the project registry sits under the
// nearest ancestor with .omp/, else under the git root.
func TestResolveOmpWalkPluginRegistry(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	repo := filepath.Join(base, "repo")
	app := filepath.Join(repo, "app")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(app, 0o755))
	user := resolveOmpUser(home, app, noEnv)

	w := resolveOmpWalk(app, home, user)
	assert.Equal(t, filepath.Join(repo, ".omp", "plugins", "installed_plugins.json"), w.PluginRegistry, "git root anchor")
	assert.Equal(t, filepath.Join(app, ".omp"), w.Cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(app, ".omp"), 0o755))
	w = resolveOmpWalk(app, home, user)
	assert.Equal(t, filepath.Join(app, ".omp", "plugins", "installed_plugins.json"), w.PluginRegistry)
	assert.Contains(t, w.Watch, filepath.Join(repo, ".omp"), "a parent .omp created later is noticed")

	assert.Empty(t, resolveOmpWalk(home, home, user).Cwd, "the home directory is never a project")
}

// TestCacheNoticesParentOmpDir: a .omp created in a parent directory marks
// the cached inventory of a subfolder project stale.
func TestCacheNoticesParentOmpDir(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	app := filepath.Join(repo, "app")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(app, 0o755))
	c := NewCache()
	require.NoError(t, c.Refresh(func() (*Inventory, error) {
		return Scan(app, "", ScanOptions{lookupEnv: noEnv})
	}, nil))
	assert.False(t, c.Stale())
	writeOmpSkill(t, filepath.Join(repo, ".omp"), "late")
	assert.True(t, c.Stale())
}
