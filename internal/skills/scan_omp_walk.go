package skills

import (
	"os"
	"path/filepath"
	"runtime"
)

// Where omp looks for project config above the project directory. omp does
// not use one rule for every kind of file; the references are to its
// packages/coding-agent/src (discovery/builtin.ts unless noted):
//
//   - skills: `.omp/skills` in EVERY ancestor from the working directory up
//     to the repository root (inclusive), or up to the home directory when
//     there is no repository, closest first (loadSkills →
//     getProjectAncestorDirs → getAncestorDirs);
//   - AGENTS.md, RULES.md, SYSTEM.md, SYSTEM_TEMPLATE.md: only the NEAREST
//     non-empty `.omp/` on that same walk; a farther `.omp/` is never used
//     when the nearest one lacks the file (findNearestProjectConfigDir,
//     docs/context-files.md);
//   - task agents: the nearest `.omp/agents` directory, walking up to the
//     filesystem root (task/discovery.ts discoverAgents →
//     config.ts findAllNearestProjectConfigDirs);
//   - the project plugin registry: `.omp/plugins/installed_plugins.json`
//     under the nearest ancestor with `.omp/`, else under the git root
//     (discovery/helpers.ts resolveProjectRegistryPath,
//     docs/marketplace.md "Scopes");
//   - everything else (commands, rules/, prompts/, tools/, extensions/,
//     hooks/, MCP files, settings.json) only in `<cwd>/.omp`
//     (getConfigDirs; docs/extension-loading.md: "cwd-only; it does not walk
//     ancestors").
//
// Every walk stops before the home directory and the shared temporary roots
// (helpers.ts getProjectDiscoveryCeilings) and skips the user's own config
// root (isUserConfigRoot). Without a repository it also skips a directory
// holding an inactive `.omp/agent/` user layout (isForeignUserConfigRoot).

// ompWalk is the resolved set of project directories omp reads for one
// project directory.
type ompWalk struct {
	// Cwd is <projectDir>/.omp ("" when the project is the home directory).
	Cwd string
	// SkillDirs are the `.omp/skills` directories of every ancestor, closest
	// first (Cwd's included).
	SkillDirs []string
	// Nearest is the nearest non-empty `.omp` directory ("" when none).
	Nearest string
	// AgentsDir is the nearest `.omp/agents` directory ("" when none).
	AgentsDir string
	// PluginRegistry is the project installed_plugins.json path ("" when no
	// anchor was found). The file may not exist.
	PluginRegistry string
	// Watch are the `.omp` paths of every ancestor the walks looked at, so a
	// config directory created above the project marks the inventory stale.
	Watch []string
}

// resolveOmpWalk resolves where omp reads project config for projectDir.
// homeDir is the user home ("" falls back to the process home for the
// ceilings only); user names the user config root and agent directory.
func resolveOmpWalk(projectDir, homeDir string, user ompUser) ompWalk {
	var w ompWalk
	if projectDir == "" {
		return w
	}
	start, err := filepath.Abs(projectDir)
	if err != nil {
		return w
	}
	home := homeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		home = filepath.Clean(home)
	}
	if start != home {
		w.Cwd = filepath.Join(start, ".omp")
	}
	ceilings := ompCeilings(home)
	repoRoot := ompFindRepoRoot(start)
	watched := map[string]bool{}
	watch := func(dir string) {
		p := filepath.Join(dir, ".omp")
		if !watched[p] {
			watched[p] = true
			w.Watch = append(w.Watch, p)
		}
	}

	// Skills and the nearest config dir share getProjectAncestorDirs.
	for _, dir := range ompProjectAncestors(start, home, repoRoot, ceilings, user) {
		watch(dir)
		cfg := filepath.Join(dir, ".omp")
		if !isDir(cfg) {
			continue // the watch on cfg notices when it appears
		}
		w.SkillDirs = append(w.SkillDirs, filepath.Join(cfg, "skills"))
		if w.Nearest == "" && dirHasEntries(cfg) {
			w.Nearest = cfg
		}
	}

	// Task agents: nearest .omp/agents up to the filesystem root.
	for dir := start; ; {
		watch(dir)
		candidate := filepath.Join(dir, ".omp", "agents")
		if isDir(candidate) {
			w.AgentsDir = candidate
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	w.PluginRegistry = ompProjectRegistry(start, ceilings, user)
	return w
}

// ompProjectAncestors is omp's getProjectAncestorDirs: start and its parents
// up to the repository root (else home) inclusive, never a ceiling or
// anything above one, without the home directory and the user config root.
func ompProjectAncestors(start, home, repoRoot string, ceilings map[string]bool, user ompUser) []string {
	stop := repoRoot
	if stop == "" {
		stop = home
	}
	var out []string
	for dir := start; ; {
		if ceilings[dir] {
			break
		}
		skip := dir == home || ompIsUserConfigRoot(dir, user) ||
			(repoRoot == "" && ompIsForeignUserConfigRoot(dir, user))
		if !skip {
			out = append(out, dir)
		}
		if stop != "" && dir == stop {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

// ompProjectRegistry is omp's resolveProjectRegistryPath without the
// pre-relocation (legacy) config dir: the nearest ancestor below a ceiling
// with a `.omp/` directory (an inactive user layout is skipped only above
// the git root), else the nearest git root that is not the user config
// root.
func ompProjectRegistry(start string, ceilings map[string]bool, user ompUser) string {
	nearestGit, gitAnchor := "", ""
	for dir := start; !ceilings[dir]; {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			if nearestGit == "" {
				nearestGit = dir
			}
			if !ompIsUserConfigRoot(dir, user) {
				gitAnchor = dir
				break
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	aboveGit := nearestGit == ""
	for dir := start; !ceilings[dir]; {
		if isDir(filepath.Join(dir, ".omp")) && !ompIsUserConfigRoot(dir, user) &&
			(!aboveGit || !ompIsForeignUserConfigRoot(dir, user)) {
			return ompRegistryIn(filepath.Join(dir, ".omp"))
		}
		if dir == nearestGit {
			aboveGit = true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if gitAnchor != "" {
		return ompRegistryIn(filepath.Join(gitAnchor, ".omp"))
	}
	return ""
}

func ompRegistryIn(configDir string) string {
	return filepath.Join(configDir, "plugins", "installed_plugins.json")
}

// ompCeilings is getProjectDiscoveryCeilings: home and the shared temporary
// roots. Project discovery never examines them or their ancestors.
func ompCeilings(home string) map[string]bool {
	c := map[string]bool{}
	if home != "" {
		c[home] = true
	}
	c[filepath.Clean(os.TempDir())] = true
	if runtime.GOOS != "windows" {
		c["/tmp"] = true
		c["/var/tmp"] = true
	}
	return c
}

// ompFindRepoRoot is omp's findRepoRoot (capability/fs.ts): the nearest
// directory with a `.git` entry of any kind, up to the filesystem root.
func ompFindRepoRoot(start string) string {
	for dir := start; ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// ompIsUserConfigRoot: dir/.omp is the user config root (~/.omp, or the
// PI_CONFIG_DIR root), which also holds the user plugins directory.
func ompIsUserConfigRoot(dir string, user ompUser) bool {
	return user.Root != "" && filepath.Join(dir, ".omp") == user.Root
}

// ompIsForeignUserConfigRoot: dir/.omp/agent is a directory that is not the
// active agent directory (an inactive default user layout).
func ompIsForeignUserConfigRoot(dir string, user ompUser) bool {
	agent := filepath.Join(dir, ".omp", "agent")
	return isDir(agent) && agent != user.AgentDir
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// dirHasEntries is omp's ifNonEmptyDir: a directory with at least one entry.
func dirHasEntries(p string) bool {
	entries, err := os.ReadDir(p)
	return err == nil && len(entries) > 0
}
