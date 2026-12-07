package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixtures below follow the shapes in the omp repository
// (github.com/can1357/oh-my-pi): docs/skills.md ("SKILL.md frontmatter"),
// docs/task-agent-discovery.md ("Role-backed custom agents"),
// docs/slash-command-internals.md, docs/mcp-config.md, docs/context-files.md
// and packages/coding-agent/src/discovery/builtin.ts (hooks/pre|post).

func noEnv(string) (string, bool) { return "", false }

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// writeOmpTree writes one omp config directory (a project's .omp or a user
// agent directory) with every kind of file the scanner reads.
func writeOmpTree(t *testing.T, dir, tag string) {
	t.Helper()
	// Skills: one level under skills/, description required.
	writeFile(t, filepath.Join(dir, "skills", "postgres", "SKILL.md"),
		"---\nname: postgres-"+tag+"\ndescription: Query the database.\nglobs:\n  - \"**/*.sql\"\nalwaysApply: false\n---\nUse psql.\n")
	writeFile(t, filepath.Join(dir, "skills", "pdf", "SKILL.md"),
		"---\ndescription: Read PDFs.\nhide: true\n---\nbody\n") // name defaults to the directory
	writeFile(t, filepath.Join(dir, "skills", "nodesc", "SKILL.md"), "---\nname: nodesc\n---\nbody\n")
	writeFile(t, filepath.Join(dir, "skills", "off", "SKILL.md"), "---\nname: off\ndescription: x\nenabled: false\n---\n")
	writeFile(t, filepath.Join(dir, "skills", "team", "internal", "SKILL.md"), "---\nname: nested\ndescription: x\n---\n")
	writeFile(t, filepath.Join(dir, "skills", ".hidden", "SKILL.md"), "---\nname: hidden\ndescription: x\n---\n")

	// Agents: agents/*.md, name + description required, model "@role".
	writeFile(t, filepath.Join(dir, "agents", "reviewer.md"),
		"---\nname: reviewer-"+tag+"\ndescription: Review a change for correctness.\nmodel: \"@review\"\ntools: read, grep\n---\n\nReview the assigned change.\n")
	writeFile(t, filepath.Join(dir, "agents", "multi.md"),
		"---\nname: multi\ndescription: Two models.\nmodel:\n  - openai/gpt-5.4:high\n  - \"@smol\"\n---\nx\n")
	writeFile(t, filepath.Join(dir, "agents", "main.md"), "---\nname: main\ndescription: reserved\n---\n")
	writeFile(t, filepath.Join(dir, "agents", "nodesc.md"), "---\nname: nodesc\n---\n")
	writeFile(t, filepath.Join(dir, "agents", "sub", "deep.md"), "---\nname: deep\ndescription: x\n---\n")

	// Commands: commands/*.md, named after the file.
	writeFile(t, filepath.Join(dir, "commands", "sitrep.md"), "---\ndescription: Situation report for this session\n---\nReport.\n")
	writeFile(t, filepath.Join(dir, "commands", "plain.md"), "\nSummarize the open issues in this repository and suggest an order of work.\n")
	writeFile(t, filepath.Join(dir, "commands", "notes.txt"), "ignored")

	// MCP: mcp.json first, then .mcp.json; env values are secrets.
	writeFile(t, filepath.Join(dir, "mcp.json"), `{"mcpServers": {
		"ctx-`+tag+`": {"command": "npx", "args": ["-y", "ctx"], "env": {"API_KEY": "sk-secret-value"}},
		"remote": {"type": "sse", "url": "https://mcp.example.test/sse", "headers": {"Authorization": "Bearer secret-token"}}
	}}`)
	writeFile(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": {"remote": {"type": "http", "url": "https://other.example.test"}, "compat": {"command": "uvx"}}}`)

	// Context files.
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "# agents "+tag+"\n")
	writeFile(t, filepath.Join(dir, "RULES.md"), "Never push to main.\n")
	writeFile(t, filepath.Join(dir, "SYSTEM.md"), "")

	// Hooks: hooks/pre|post/<tool>.ts.
	writeFile(t, filepath.Join(dir, "hooks", "pre", "bash.ts"), "export default function hook() {}\n")
	writeFile(t, filepath.Join(dir, "hooks", "post", "write.ts"), "export default function hook() {}\n")
	writeFile(t, filepath.Join(dir, "hooks", "pre", ".swp"), "ignored")
}

func ompOnly[T any](items []T, provider func(T) string) []T {
	var out []T
	for _, it := range items {
		if provider(it) == providerOmp {
			out = append(out, it)
		}
	}
	return out
}

func TestScanOmpProjectAndUser(t *testing.T) {
	proj, home := t.TempDir(), t.TempDir()
	writeOmpTree(t, filepath.Join(proj, ".omp"), "p")
	userDir := filepath.Join(home, ".omp", "agent")
	writeOmpTree(t, userDir, "u")

	inv, err := Scan(proj, home, ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)

	// Skills.
	skills := ompOnly(inv.Skills, func(s Skill) string { return s.Provider })
	got := map[string]Skill{}
	for _, s := range skills {
		got[s.Source+"/"+s.Name] = s
	}
	assert.Len(t, skills, 4, "postgres + pdf per scope; no description, disabled, nested and dot dirs are skipped")
	require.Contains(t, got, "project-omp/postgres-p")
	require.Contains(t, got, "user-omp/postgres-u")
	assert.Contains(t, got, "project-omp/pdf")
	assert.Contains(t, got, "user-omp/pdf")
	pg := got["project-omp/postgres-p"]
	assert.Equal(t, "Query the database.", pg.Description)
	assert.Equal(t, []string{"**/*.sql"}, pg.TriggerPatterns)
	assert.Equal(t, filepath.Join(proj, ".omp", "skills", "postgres", "SKILL.md"), pg.FilePath)

	// Agents.
	agents := ompOnly(inv.Subagents, func(a Subagent) string { return a.Provider })
	byName := map[string]Subagent{}
	for _, a := range agents {
		byName[a.Source+"/"+a.Name] = a
	}
	assert.Len(t, agents, 4, "reviewer + multi per scope; reserved, description-less and nested files are skipped")
	rev := byName["project-omp/reviewer-p"]
	assert.Equal(t, "@review", rev.Model)
	assert.Equal(t, []string{"read", "grep"}, rev.Tools)
	assert.Equal(t, "openai/gpt-5.4:high, @smol", byName["user-omp/multi"].Model)

	// Commands.
	require.Len(t, inv.Commands, 4)
	assert.Equal(t, SlashCommand{
		Name: "plain", Provider: providerOmp, Source: sourceOmpProject,
		Description:  "Summarize the open issues in this repository and suggest an ...",
		FilePath:     filepath.Join(proj, ".omp", "commands", "plain.md"),
		ApproxTokens: inv.Commands[0].ApproxTokens,
	}, inv.Commands[0])
	assert.Equal(t, "Situation report for this session", inv.Commands[1].Description)
	assert.Equal(t, sourceOmpUser, inv.Commands[3].Source)

	// MCP: mcp.json wins over .mcp.json for the same name in one scope.
	var mcp []MCPServer
	for _, s := range inv.MCPServers {
		if s.Source == sourceOmpProject {
			mcp = append(mcp, s)
		}
	}
	mcpByName := map[string]MCPServer{}
	for _, s := range mcp {
		mcpByName[s.Name] = s
	}
	assert.Len(t, mcp, 3)
	assert.Equal(t, "sse", mcpByName["remote"].Transport)
	assert.Equal(t, "https://mcp.example.test/sse", mcpByName["remote"].URL)
	assert.Equal(t, "stdio", mcpByName["ctx-p"].Transport)
	assert.Equal(t, "stdio", mcpByName["compat"].Transport)
	assert.Contains(t, mcpServerNames(inv.MCPServers, sourceOmpUser), "ctx-u")

	// Instructions: AGENTS.md and RULES.md; the empty SYSTEM.md is skipped.
	var docs []string
	for _, d := range inv.Instructions {
		if d.Provider == providerOmp {
			docs = append(docs, d.Scope+":"+d.Name)
		}
	}
	assert.ElementsMatch(t, []string{"project:AGENTS.md", "project:RULES.md", "user:AGENTS.md", "user:RULES.md"}, docs)

	// Hooks.
	hooks := ompOnly(inv.Hooks, func(h HookEntry) string { return h.Provider })
	require.Len(t, hooks, 4)
	assert.Contains(t, hooks, HookEntry{Event: "pre", Matcher: "bash", Command: filepath.Join(proj, ".omp", "hooks", "pre", "bash.ts"), Provider: providerOmp, Source: sourceOmpProject})
	assert.Contains(t, hooks, HookEntry{Event: "post", Matcher: "write", Command: filepath.Join(userDir, "hooks", "post", "write.ts"), Provider: providerOmp, Source: sourceOmpUser})

	// Watched paths cover the config dirs and the optional files.
	assert.Contains(t, inv.WatchDirs, filepath.Join(proj, ".omp", "skills"))
	assert.Contains(t, inv.WatchDirs, filepath.Join(userDir, "agents"))
	assert.Contains(t, inv.WatchDirs, filepath.Join(userDir, "SYSTEM.md"))

	none, err := Scan(proj, home, ScanOptions{SkipOmp: true, lookupEnv: noEnv})
	require.NoError(t, err)
	assert.Empty(t, none.Commands)
	assert.Empty(t, ompOnly(none.Skills, func(s Skill) string { return s.Provider }))
}

func mcpServerNames(list []MCPServer, source string) []string {
	var out []string
	for _, s := range list {
		if s.Source == source {
			out = append(out, s.Name)
		}
	}
	return out
}

// TestScanOmpNeverExposesMCPSecrets: env and header values are not read
// into the inventory.
func TestScanOmpNeverExposesMCPSecrets(t *testing.T) {
	proj := t.TempDir()
	writeOmpTree(t, filepath.Join(proj, ".omp"), "p")
	inv, err := Scan(proj, "", ScanOptions{lookupEnv: noEnv})
	require.NoError(t, err)
	for _, s := range inv.MCPServers {
		dump := strings.Join(append([]string{s.Name, s.Command, s.URL, s.Transport, s.Source}, s.Tools...), " ")
		assert.NotContains(t, dump, "sk-secret-value")
		assert.NotContains(t, dump, "secret-token")
	}
}

// TestScanOmpMissingAndHomeAsProject: no .omp anywhere is an empty, error-free
// scan that still watches the roots; a project at the home directory is not
// read as a project (omp's findNearestProjectConfigDir).
func TestScanOmpMissingAndHomeAsProject(t *testing.T) {
	proj, home := t.TempDir(), t.TempDir()
	res, err := scanOmp(proj, home, resolveOmpUser(home, proj, noEnv))
	require.NoError(t, err)
	assert.Empty(t, res.Skills)
	assert.Contains(t, res.Watch, filepath.Join(proj, ".omp"))
	assert.Contains(t, res.Watch, filepath.Join(home, ".omp", "agent"))
	assert.Contains(t, res.Watch, filepath.Join(home, ".omp", "plugins", "installed_plugins.json"))

	// A file named .omp is not a config directory.
	writeFile(t, filepath.Join(proj, ".omp"), "not a dir")
	res, err = scanOmp(proj, "", ompUser{})
	require.NoError(t, err)
	assert.Empty(t, res.Skills)

	writeOmpTree(t, filepath.Join(home, ".omp"), "h")
	res, err = scanOmp(home, home, ompUser{})
	require.NoError(t, err)
	assert.Empty(t, res.Skills, "the home directory is never an omp project")
}

// TestOmpUserAgentDir follows omp's packages/utils/src/dirs.ts: a named
// profile (OMP_PROFILE, else PI_PROFILE) wins, then PI_CODING_AGENT_DIR,
// then ~/.omp/agent; PI_CONFIG_DIR renames the ~/.omp root.
func TestOmpUserAgentDir(t *testing.T) {
	home, proj := t.TempDir(), t.TempDir()
	custom := filepath.Join(t.TempDir(), "agentdir")
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"default", nil, filepath.Join(home, ".omp", "agent")},
		{"profile", map[string]string{"OMP_PROFILE": "work"}, filepath.Join(home, ".omp", "profiles", "work", "agent")},
		{"legacy profile", map[string]string{"PI_PROFILE": "work"}, filepath.Join(home, ".omp", "profiles", "work", "agent")},
		{"empty OMP_PROFILE beats PI_PROFILE", map[string]string{"OMP_PROFILE": "", "PI_PROFILE": "work"}, filepath.Join(home, ".omp", "agent")},
		{"default sentinel", map[string]string{"OMP_PROFILE": "default"}, filepath.Join(home, ".omp", "agent")},
		{"invalid profile", map[string]string{"OMP_PROFILE": "../x"}, filepath.Join(home, ".omp", "agent")},
		{"agent dir", map[string]string{"PI_CODING_AGENT_DIR": custom}, custom},
		{"profile beats agent dir", map[string]string{"OMP_PROFILE": "work", "PI_CODING_AGENT_DIR": custom}, filepath.Join(home, ".omp", "profiles", "work", "agent")},
		{"relative agent dir resolves against the project", map[string]string{"PI_CODING_AGENT_DIR": "rel"}, filepath.Join(proj, "rel")},
		{"config dir", map[string]string{"PI_CONFIG_DIR": ".pi"}, filepath.Join(home, ".pi", "agent")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveOmpUser(home, proj, envMap(tc.env)).AgentDir)
		})
	}
	assert.Empty(t, resolveOmpUser("", proj, envMap(map[string]string{"PI_CODING_AGENT_DIR": custom})).AgentDir)
	assert.Equal(t, filepath.Join(home, ".omp", "agent"),
		resolveOmpUser(home, "", envMap(map[string]string{"PI_CODING_AGENT_DIR": "rel"})).AgentDir,
		"without a working directory a relative agent dir is ignored")
}

// TestScanOmpProfileAgentDir reads the profile's agent directory, not the
// default one.
func TestScanOmpProfileAgentDir(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".omp", "agent", "commands", "default.md"), "x\n")
	writeFile(t, filepath.Join(home, ".omp", "profiles", "work", "agent", "commands", "work.md"), "x\n")
	inv, err := Scan(t.TempDir(), home, ScanOptions{lookupEnv: envMap(map[string]string{"OMP_PROFILE": "work"})})
	require.NoError(t, err)
	require.Len(t, inv.Commands, 1)
	assert.Equal(t, "work", inv.Commands[0].Name)
}

// TestCacheNoticesNewOmpSkill: a skill directory added under an existing
// .omp/skills marks the cached inventory stale.
func TestCacheNoticesNewOmpSkill(t *testing.T) {
	proj := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(proj, ".omp", "skills"), 0o755))
	c := NewCache()
	require.NoError(t, c.Refresh(func() (*Inventory, error) {
		return Scan(proj, "", ScanOptions{lookupEnv: noEnv})
	}, nil))
	assert.False(t, c.Stale())
	writeFile(t, filepath.Join(proj, ".omp", "skills", "new", "SKILL.md"), "---\ndescription: d\n---\n")
	assert.True(t, c.Stale())
}
