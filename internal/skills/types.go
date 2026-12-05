// Package skills implements the read-mostly skills inventory + runtime
// analytics surface. It scans Claude / Codex / Oh My Pi (omp) skill, plugin,
// hook, MCP, and instruction-doc layouts under both the project working
// directory and the user home, then surfaces static issues plus runtime analytics. Capability
// graph fields are reserved for a future phase; current callers should treat
// Inventory as direct inventory/recommendation data.
//
// All scanning is read-only — no subprocess execution, no API calls, no
// destructive operations. One-click fixes from the analysis layer are opt-in
// with a confirm step in the dashboard, never automatic.
package skills

import "time"

// Inventory is the top-level snapshot returned by Scan. It is stable enough
// to be cached on disk between runs and recomputed on file mtime change.
type Inventory struct {
	ScanTime     time.Time
	Partial      bool                           // true when one or more scanners failed but best-effort data is available
	ScanError    string                         // joined scanner errors for partial inventories
	Stale        bool                           // true when tracked capability files changed or disappeared since ScanTime
	Profiles     map[string]ProfileCapabilities // reserved daemon-managed profile graph
	Capabilities []Capability                   // reserved normalized graph nodes
	Skills       []Skill                        // Claude + Codex + omp + shared
	Subagents    []Subagent                     // Claude Code subagents: .claude/agents (project, user) + plugin agents; omp task agents: .omp/agents, ~/.omp/agent/agents
	Prompts      []Prompt                       // Codex custom prompts: ~/.codex/prompts/*.md (#123); omp prompt templates: .omp/prompts, ~/.omp/agent/prompts
	Commands     []SlashCommand                 // omp slash commands: .omp/commands, ~/.omp/agent/commands
	Tools        []CustomTool                   // omp custom tools: .omp/tools, ~/.omp/agent/tools (listed, never run)
	Extensions   []Extension                    // omp extension modules: .omp/extensions, ~/.omp/agent/extensions, settings.json "extensions"
	Rules        []RuleFile                     // omp rule files: .omp/rules, ~/.omp/agent/rules (*.md, *.mdc)
	Plugins      []Plugin                       // Claude / Codex plugins; omp marketplace plugins (name@marketplace + version only)
	MCPServers   []MCPServer
	Hooks        []HookEntry
	Instructions []InstructionDoc
	Models       map[string][]ModelOption
	Schedules    []ScheduleConfig
	Runtime      *RuntimeEvidenceSnapshot
	Analytics    *AnalyticsSnapshot
	Issues       []InventoryIssue
	// WatchDirs are directories (and optional files) whose mtime gates the
	// cache's staleness check (every directory the subagent scanner walked,
	// plus the agents roots it looked for, and the omp config directories
	// and files, present or not), so an agent file added to an existing —
	// even empty — directory, or a root that appears later, marks the
	// inventory stale. Not part of the API payload.
	WatchDirs []string `json:"-"`
}

// Skill describes a single SKILL.md (or equivalent) entry discovered under
// `.claude/skills/` (project / user / plugin) or `~/.codex/skills/`.
type Skill struct {
	Name            string
	Description     string
	Provider        string // "claude" | "codex" | "omp" | "shared"
	Source          string // "project" | "user" | "system" | "plugin:{name}" | "project-omp" | "user-omp" | ...
	FilePath        string
	ApproxTokens    int
	TriggerPatterns []string
	bodyText        string
}

// Subagent is a Claude Code subagent definition: a Markdown file with YAML
// frontmatter under `.claude/agents/` (project or user) or one declared by a
// plugin manifest (#86); or an omp task agent from `.omp/agents/` or the
// omp user agent directory's `agents/` (Provider "omp"). Codex has no
// subagent concept.
type Subagent struct {
	Name         string
	Description  string
	Tools        []string // from the `tools` frontmatter; empty means "inherits all tools"
	Model        string   // from the `model` frontmatter; empty means "inherit" (omp: its selector list joined with ", ")
	Provider     string   // "claude" | "omp"
	Source       string   // "project" | "user" | "plugin:{name}" | "project-omp" | "user-omp"
	FilePath     string
	ApproxTokens int
}

// Prompt is a Codex custom prompt: a Markdown file directly under
// ~/.codex/prompts/ that Codex runs as the slash command
// `/prompts:<name>` (#123); or an omp prompt template (same format, same
// `/prompts:` menu) from `.omp/prompts/` or the omp user agent directory's
// `prompts/` (Provider "omp"). Claude Code has no equivalent. The optional
// YAML frontmatter supplies a description.
type Prompt struct {
	Name         string
	Description  string
	Provider     string // "codex" | "omp"
	Source       string // "user-codex" | "project-omp" | "user-omp"
	FilePath     string
	ApproxTokens int
}

// SlashCommand is an omp custom slash command: a Markdown file directly
// under `.omp/commands/` or the omp user agent directory's `commands/`, run
// as `/<name>`. The description is the frontmatter `description`, else the
// body's first non-empty line.
type SlashCommand struct {
	Name         string
	Description  string
	Provider     string // "omp"
	Source       string // "project-omp" | "user-omp"
	FilePath     string
	ApproxTokens int
}

// CustomTool is an omp custom tool: a file of a tool type (`.ts`, `.js`,
// `.sh`, `.bash`, `.py`, `.json`, `.md`) directly under `tools/`, or a
// `tools/<name>/index.ts` package. Only its name and path are read; the
// inventory never imports or runs it.
type CustomTool struct {
	Name     string
	Provider string // "omp"
	Source   string // "project-omp" | "user-omp"
	FilePath string
}

// Extension is an omp extension module (code loaded into the omp process):
// a `*.ts` / `*.js` file or `<dir>/index.ts` under `extensions/`, a
// package.json `omp.extensions` entry, or a `settings.json` `extensions`
// entry. NoTrustStep is set for project-level modules: omp loads them
// without asking whether the directory is trusted (omp docs/extensions.md:
// isProjectTrusted() is always true).
type Extension struct {
	Name        string
	Provider    string // "omp"
	Source      string // "project-omp" | "user-omp"
	Scope       string // "project" | "user"
	FilePath    string
	NoTrustStep bool
}

// RuleFile is an omp rule: a Markdown file (`.md` / `.mdc`) directly under
// `rules/`, named after the file. Rules load on demand unless their
// frontmatter says alwaysApply; the sticky RULES.md is an InstructionDoc.
type RuleFile struct {
	Name         string
	Description  string
	Provider     string // "omp"
	Source       string // "project-omp" | "user-omp"
	FilePath     string
	ApproxTokens int
}

// Capability is the reserved normalized graph node for a later phase. v0.2.0
// exposes direct inventory slices instead of populating a full graph.
type Capability struct {
	ID             string
	Kind           string // "skill" | "hook" | "plugin" | "instruction" | "mcp-server" | "tool-surface"
	Name           string
	Provider       string // "claude" | "codex" | "daemon" | "shared"
	Source         string
	FilePath       string
	ApproxTokens   int
	UsedByProfiles []string
	RuntimeSeen    bool
}

// InstructionDoc captures CLAUDE.md / AGENTS.md / system instruction layers.
type InstructionDoc struct {
	Name         string
	Provider     string // "claude" | "codex" | "omp" | "shared"
	Scope        string // "project" | "user" | "system"
	FilePath     string
	ApproxTokens int
}

// Plugin is a Claude Code plugin (`.claude/plugins/<name>/plugin.json`) or a
// Codex equivalent. Aggregates child skills/hooks/agents/commands so the UI
// can present plugin-rooted views.
//
// An omp plugin (Provider "omp") comes from a marketplace registry
// (`installed_plugins.json`): Name is its `name@marketplace` id, Version
// its installed version, FilePath the registry file; nothing else is read.
type Plugin struct {
	Name         string
	Version      string `json:",omitempty"`
	Provider     string
	FilePath     string
	Skills       []Skill
	Hooks        []HookEntry
	Agents       []AgentDef
	Commands     []CommandDef
	Source       string // "project" | "user" | "system"
	ApproxTokens int
}

// MCPServer describes an MCP server registered in settings.json or mcp.json.
type MCPServer struct {
	Name      string
	Transport string   // "stdio" | "sse" | "http"
	Command   string   // for stdio
	URL       string   // for sse/http
	Source    string   // "project-settings" | "user-settings" | "mcp.json"
	Tools     []string // discoverable from the manifest, when present
}

// HookEntry is a single hook registered in `.claude/settings.json::hooks` or
// equivalent. `Matcher` is the optional tool-pattern filter (e.g. "Bash") and
// is preserved verbatim from the source so the dashboard can render hook
// scope alongside the command.
type HookEntry struct {
	Event        string
	Matcher      string // optional — e.g. "Bash", "Read|Edit"
	Command      string
	Provider     string // "claude" | "codex" | "omp" | "daemon"
	Source       string
	ApproxTokens int
}

// AnalyticsSnapshot is the Phase-2 runtime evidence projection.
type AnalyticsSnapshot struct {
	GeneratedAt        time.Time
	HasRuntimeEvidence bool
	SkillStats         []CapabilityStat
	HookStats          []CapabilityStat
	ProfileCosts       []ProfileCost
	Recommendations    []Recommendation
}

// CapabilityStat aggregates per-capability runtime usage data.
type CapabilityStat struct {
	CapabilityID    string
	Uses            int
	RuntimeLoads    int
	ApproxTokens    int
	LastSeenAt      *time.Time
	Configured      bool
	RuntimeVerified bool
}

// ProfileCost decomposes the estimated context cost of a single profile.
type ProfileCost struct {
	ProfileName            string
	TotalApproxTokens      int
	InstructionTokens      int
	SkillTokens            int
	HookTokens             int
	MCPToolSchemaTokens    int
	WorkflowTemplateTokens int
}

// Recommendation is the actionable analytics output (Phase 2).
type Recommendation struct {
	ID          string
	Severity    string
	Category    string // "cost" | "staleness" | "overlap" | "runtime-drift"
	Title       string
	Description string
	Affected    []string
}

// InventoryIssue is the actionable static-analysis output (Phase 1).
type InventoryIssue struct {
	ID          string   // e.g. "DUPLICATE_MCP"
	Severity    string   // "error" | "warn" | "info"
	Title       string   // human-readable
	Description string   // what's wrong and why it matters
	Affected    []string // node IDs (profile names, skill names, etc.)
	Fix         *Fix     // optional one-click resolution
}

// Fix is an opt-in one-click resolution for an InventoryIssue. The dashboard
// must surface `Destructive` as a confirm dialog.
type Fix struct {
	Label       string // "Remove duplicate" | "Consolidate" | etc.
	Action      string // "delete-file" | "edit-yaml" | "remove-mcp"
	Target      string // file path or config key
	Destructive bool   // if true, UI shows a confirm dialog
}

// RuntimeEvidenceSnapshot is the Phase-2 raw extraction from session logs.
type RuntimeEvidenceSnapshot struct {
	GeneratedAt        time.Time
	HasRuntimeEvidence bool
	SourceLogPaths     []string
	CapabilityLoads    map[string]int
	HookExecutionCount map[string]int
	ToolCallCount      map[string]int
}

// ProfileCapabilities is the daemon-managed view of which capabilities each
// profile carries. Populated from WORKFLOW.md profile definitions plus any
// auto-attached skills/hooks/MCP servers.
type ProfileCapabilities struct {
	ProfileName  string
	Skills       []string // capability IDs
	Hooks        []string
	MCPServers   []string
	Instructions []string
	ApproxTokens int
}

// AgentDef is a placeholder for the plugin-declared agent shape — the design
// draft refers to it but doesn't fully specify; T-79 fills in the fields.
type AgentDef struct {
	Name        string
	Description string
	FilePath    string
}

// CommandDef is a placeholder for the plugin-declared slash-command shape.
type CommandDef struct {
	Name        string
	Description string
	FilePath    string
}

// ScheduleConfig represents a cron-style scheduled job declared by a skill,
// plugin, or daemon. Phase-2 surface — placeholder for T-83.
type ScheduleConfig struct {
	Name     string
	Cron     string
	Provider string
	Source   string
}

// ModelOption mirrors the existing `web/src/types/schemas.ts ModelOption` for
// the daemon side. Kept here so the inventory can carry per-provider model
// catalogs without importing the server package.
type ModelOption struct {
	ID    string
	Label string
}
