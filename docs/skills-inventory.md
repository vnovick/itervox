# Skills Inventory & Capability Analytics

The Skills Inventory surfaces every Claude Code / Codex / Oh My Pi (omp) capability your project carries — skills, plugins, MCP servers, hooks, and instruction docs — alongside an analyzer that flags duplicates, bloat, runtime drift, and unused config. In v0.2.0 this is a direct inventory and recommendations surface; normalized capability graph fields are reserved for a later phase. Runtime evidence (session logs) tells you which capabilities are *actually loaded* at runtime vs. just configured.

The feature lives at **Repo Analysis → Capabilities** (`/repo#capabilities`; it moved there from Settings in #200), with the runtime analytics under **Repo Analysis → Runtime usage and cost** (`/repo#usage`). No external dependencies; everything is read from the local filesystem and `~/.itervox/logs/`.

The Capabilities tiles are Skills, Subagents, Plugins, MCP Servers, Hooks, Instructions, **Commands** and **Extensions**. Commands lists every slash command the inventory carries, per provider: omp commands (`/<name>`), Codex and omp prompt templates (`/prompts:<name>`), and commands Claude plugins declare. Extensions lists omp extension modules and custom tools, with project-level extensions marked "loads without a trust step"; omp plugins show their version in the Plugins list. Commands and extensions are not counted in the context budget (a command loads only when run; extensions are code).

---

## What gets scanned

| Source | Path | Provider |
|---|---|---|
| Claude skills (project) | `<project>/.claude/skills/<name>/SKILL.md` | claude |
| Claude skills (user) | `~/.claude/skills/<name>/SKILL.md` | claude |
| Claude subagents | `<project>/.claude/agents/**/*.md`, `~/.claude/agents/**/*.md`, plus agents declared by plugin manifests (source `plugin:<name>`) | claude |
| Claude plugins | `<dir>/.claude/plugins/<name>/plugin.json` | claude |
| MCP servers | `.claude/settings.json::mcpServers`, `.mcp.json::mcpServers` | claude |
| Hooks | `.claude/settings.json::hooks` (flat or nested form) | claude |
| Instructions | `<project>/CLAUDE.md`, nested CLAUDE.md, `<project>/AGENTS.md`, `~/.claude/CLAUDE.md` | claude / codex |
| Codex skills | `~/.codex/skills/`, `~/.codex/skills/.system/`, `~/.codex/superpowers/skills/`, `~/.agents/skills/` | codex |
| Codex plugins | `~/.codex/plugins/<name>/plugin.json` | codex |
| Codex custom prompts | `~/.codex/prompts/*.md` (top level; run as `/prompts:<name>`, listed in `Prompts`) | codex |
| Codex superpowers hooks | `~/.codex/superpowers/hooks/hooks.json` | codex |
| Marketplace provenance | `~/.agents/.skill-lock.json` | (overlay) |
| omp skills | `.omp/skills/<name>/SKILL.md` in the project and every parent up to the repository root (closest first), `<omp agent dir>/skills/<name>/SKILL.md` (one level; `description` required, `name` defaults to the directory, `enabled: false` skipped; `globs` kept as the skill's `TriggerPatterns`; source `project-omp` / `user-omp`) | omp |
| omp agents | the nearest `.omp/agents/*.md` at or above the project, `<omp agent dir>/agents/*.md` (`name` and `description` required; listed as subagents) | omp |
| omp commands | `<project>/.omp/commands/*.md`, `<omp agent dir>/commands/*.md` (run as `/<name>`, listed in `Commands`) | omp |
| omp prompts | `<project>/.omp/prompts/*.md`, `<omp agent dir>/prompts/*.md` (Codex-format templates run as `/prompts:<name>`, listed in `Prompts`) | omp |
| omp rules | `<project>/.omp/rules/*.md` and `*.mdc`, the same under `<omp agent dir>` (`enabled: false` skipped; listed in `Rules`) | omp |
| omp custom tools | `<project>/.omp/tools/*` (`.ts`, `.js`, `.sh`, `.bash`, `.py`, `.json`, `.md`) and `tools/<name>/index.ts`, the same under `<omp agent dir>` (name and path only, never run; listed in `Tools`) | omp |
| omp extensions | `<project>/.omp/extensions/` (`*.ts` / `*.js`, `<dir>/index.ts`, package.json `omp.extensions`) plus `.omp/settings.json` `extensions`, the same under `<omp agent dir>` (name, path, project or user; listed in `Extensions`) | omp |
| omp plugins | `~/.omp/plugins/installed_plugins.json` and the project's `.omp/plugins/installed_plugins.json` (`name@marketplace` and version only; listed in `Plugins`) | omp |
| omp MCP servers | `<project>/.omp/mcp.json`, then `.omp/.mcp.json`; `<omp agent dir>/mcp.json`, then `.mcp.json` (`mcpServers`, transport from `type`) | omp |
| omp hooks | `<project>/.omp/hooks/pre/*` and `hooks/post/*`, the same under `<omp agent dir>` (one module per tool, named after the tool) | omp |
| omp instructions | `AGENTS.md`, sticky `RULES.md`, `SYSTEM.md` and `SYSTEM_TEMPLATE.md` in the nearest non-empty `.omp/` at or above the project and in the omp agent dir (empty files skipped) | omp |

**Token estimates** are heuristics: `len(file) / 4` for skill bodies, `len(command) × 2 / 4` for hook commands (0 for omp hook modules, which are code rather than prompt text), `800 × server_count` for MCP tool schemas (refined to `400 × runtime_tools` once Phase-2 evidence arrives).

### Oh My Pi (omp)

Oh My Pi ([`omp`](https://github.com/can1357/oh-my-pi)) keeps its project
files in `.omp/` and its user files in its agent directory: `~/.omp/agent/`
by default, `~/.omp/profiles/<name>/agent/` when the daemon's environment
names a profile (`OMP_PROFILE`, else `PI_PROFILE`), the path in
`PI_CODING_AGENT_DIR` otherwise (a relative one against the project
directory, as omp resolves it against its working directory), with
`PI_CONFIG_DIR` renaming the `~/.omp` root. The inventory reads them the way omp's own discovery does and never
runs omp. When the project directory is the home directory, `~/.omp` is not
read as a project `.omp/` (it is omp's user root).

**Parent directories.** omp does not read every kind of file from the same
place, and the inventory follows each rule, so a project in a monorepo
subfolder sees the repository's `.omp/`:

- skills come from `.omp/skills/` in the project directory and every parent
  up to the repository root (the nearest directory with `.git`), or up to
  the home directory when there is no repository, closest first;
- `AGENTS.md`, `RULES.md`, `SYSTEM.md` and `SYSTEM_TEMPLATE.md` come only from
  the nearest non-empty `.omp/` on that walk; omp never falls back to a
  farther `.omp/` when the nearest one lacks the file;
- task agents come from the nearest `.omp/agents/`, searched up to the
  filesystem root;
- the project plugin registry is the nearest parent `.omp/`'s, else the git
  root's;
- commands, prompts, rules, tools, extensions, hooks and MCP files come from
  the project directory's own `.omp/` only.

No walk enters the home directory or the shared temporary directories
(`/tmp`, `/var/tmp`, the system temp dir), and without a repository a
directory that holds an inactive `.omp/agent/` user layout is skipped.

MCP entries never carry `env` or `headers` values, for omp as for Claude:
the scanner does not decode them. Custom tools and extension modules are
listed by name and path; the scanner never imports or runs them, and reads
only a `.json` / `.md` tool's `name`, a package.json's `omp.extensions` list
and settings.json's `extensions` list. Plugin registries contribute ids and
versions only.

**Project code runs without a trust step.** omp loads a repository's
`.omp/extensions/` and `.omp/hooks/` without asking whether the directory is
trusted (its extension API reports every project as trusted). The inventory
marks project-level extensions (`NoTrustStep`), and the analyzer reports
`OMP_PROJECT_CODE` so a cloned or agent-edited repository's code does not go
unnoticed.

For the reference checks below, an omp profile resolves omp skills and
agents plus the skills omp also loads from other tools: the repository's
`.claude/skills/` and `~/.agents/skills/`. omp does not read
`~/.claude/skills/`, Claude subagents or Claude/Codex plugin directories, so
those do not count. Claude and Codex profiles never resolve omp entries.

---

## Static analyzer (Phase 1)

Eleven production rules ship in `internal/skills/analyze.go`:

| Issue ID | Severity | What it catches |
|---|---|---|
| `DUPLICATE_SKILL` | info | Same skill name in multiple scopes (project + user, etc.) |
| `DUPLICATE_MCP` | warn | Same MCP server `command`/`url` registered twice (advisory only) |
| `UNUSED_PROFILE` | info | Profile defined but absent from recently-active set (with Fix → set `enabled: false`) |
| `BLOATED_PROFILE` | warn | Inventory carries > 20 MCP servers OR > 15 skills |
| `LARGE_CONTEXT` | warn | Estimated profile cost > 50K tokens |
| `INSTRUCTION_SHADOWING` | info | Same filename for the same provider in multiple scopes (project / user / system) |
| `ORPHAN_MCP` | info | Configured MCP server name never appears in any skill name, description, or body |
| `MISSING_SKILL_REF` | warn | A profile's `SOUL.md` / `INSTRUCTIONS.md` names a skill that is not found for that profile's backend (`internal/skills/validate_refs.go`) |
| `MISSING_SUBAGENT_REF` | warn | A profile prompt names a subagent that is not found, or any subagent from a Codex profile |
| `USER_SCOPE_REF_ON_SSH` | info | A referenced skill or subagent exists only in user scope or a user-installed plugin while SSH hosts are configured, so remote hosts may not have it |
| `OMP_PROJECT_CODE` | info | The repository's `.omp/` holds extension or hook modules, which omp runs without a trust step (`internal/skills/analyze_omp.go`) |

`STALE_SCHEDULE` remains in code as a reserved analyzer for future schedule
inventory sources, but v0.2.0 does not populate `Inventory.Schedules` from the
validated `WORKFLOW.md` automations config.

Seven additional rules from the original design draft (cross-runtime Jaccard similarity, Levenshtein hook similarity, model mismatch, teams-mode capability overlap, missing-action, instruction-shadowing-via-similarity, missing-skill-ref) are deferred to a follow-up release — each needs more validation against real operator inventories before shipping a non-advisory recommendation.

---

## Runtime analytics (Phase 2)

Set `CLAUDE_CODE_LOG_DIR` (or rely on the default `~/.itervox/logs/`) so every Claude Code session writes a JSONL log. The analyzer aggregates the most recent 25 sessions and produces:

- **Skill stats** — `RuntimeLoads` count + `LastSeenAt` for every configured skill.
- **Hook stats** — execution count per `(event, command)` tuple.
- **Profile costs** — per-profile token breakdown (instructions / skills / hooks / MCP / workflow).
- **Recommendations**:
  - `HIGH_COST_LOW_USAGE` (warn) — skill > 2K tokens but < 2 runtime loads.
  - `HOOK_STORM` (warn) — hook fired ≥ 50 times in the lookback window.
  - `CONFIGURED_NOT_LOADED` (info) — skill configured but never observed.
  - `LOADED_NOT_CONFIGURED` (info) — runtime-loaded skill not in static inventory.

Codex evidence is parsed from `~/.codex/history.jsonl` + `~/.codex/sessions/**` and merged into the same surface.

### Recommendations need representative runtime evidence

Runtime analytics are **evidence-based, not prescriptive** — every recommendation is derived from JSONL session logs the daemon writes during real dispatches, not from your config. This has three consequences operators should plan around:

1. **A fresh install gives static-analyzer output only.** With zero sessions in `~/.itervox/logs/` or Codex history, the analytics response has `HasRuntimeEvidence: false` and the runtime recommendation endpoint returns an empty list. Phase-2 signals (`HIGH_COST_LOW_USAGE`, `HOOK_STORM`, `CONFIGURED_NOT_LOADED`) need real runs to fire.
2. **The lookback window is 25 sessions by default** (defined in `parseClaudeRuntime`). Sessions older than that age out of the analysis. As your daemon runs more issues, the window shifts forward and stale evidence is discarded — so a skill that was heavy six months ago but trimmed last week will correctly fall off the warn list once enough new sessions accumulate.
3. **The signal sharpens as variety grows.** Multi-profile, multi-issue-type evidence catches `LOADED_NOT_CONFIGURED` (a capability observed in runtime logs but absent from static inventory) and `CONFIGURED_NOT_LOADED` (a static inventory skill not observed in runtime evidence). Run a representative cross-section of profiles before treating the recommendation list as final.

Operationally: leave the daemon running, accumulate evidence, then come back and act on the warnings once the recent-session lookback represents real work. v0.2.0 does not include a long-term learning store beyond the recent log lookback.

---

## HTTP API

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/skills/inventory` | Cached static inventory (503 before first scan) |
| `POST` | `/api/v1/skills/scan` | Force a re-scan; returns the fresh inventory |
| `GET` | `/api/v1/skills/issues` | Static analyzer output |
| `POST` | `/api/v1/skills/fix` | Apply a one-click Fix (`{ issueID, fix }`) |
| `GET` | `/api/v1/skills/analytics` | Runtime + cost projection |
| `GET` | `/api/v1/skills/analytics/recommendations` | Runtime-side recommendations |

All routes require the standard bearer-token authentication (`Authorization: Bearer <token>`).

Scanner failures are best-effort. If one scanner fails but another source succeeds, the daemon stores and returns the partial inventory with `Partial: true` and `ScanError: "<joined scanner errors>"`. Repo Analysis → Capabilities renders this as a warning while still showing successfully collected data. A later successful scan replaces the warning state.

### Scan freshness

Repo Analysis → Capabilities shows the last scan timestamp plus a status badge next to the **Re-scan** button. `Tracked files current` means the core config files and discovered inventory files watched during the previous scan have not changed. `Stale` means at least one tracked capability file changed or disappeared since `ScanTime`, or a watched file that was missing then has appeared (a file missing then and now does not count); click **Re-scan** to refresh the inventory and recommendations.

Automatic stale detection is intentionally limited to the files the scanner tracks from known roots. Subagents are the exception: every `.claude/agents` directory (and each subfolder in it) is watched, so adding an agent file marks the inventory stale. The omp roots are watched the same way: the `.omp/` path of the project and of every parent the walks look at (so a parent `.omp/` created later is noticed), the omp agent directory, their `skills/` (and each skill directory), `agents/`, `commands/`, `prompts/`, `rules/`, `tools/`, `extensions/`, `hooks/pre/` and `hooks/post/` directories, the optional `mcp.json`, `.mcp.json`, `settings.json`, `AGENTS.md`, `RULES.md`, `SYSTEM.md` and `SYSTEM_TEMPLATE.md` files, and the plugin registries. Newly-created skill files in previously-untracked directories can still require a manual **Re-scan**. Full directory-mtime tracking and periodic background rescans are deferred so v0.2.0 does not add a noisy filesystem watcher.

---

## One-click fixes

The dashboard's Recommendations panel renders a "Fix" button per issue when the analyzer attaches a `Fix` descriptor. The infrastructure is wired end-to-end (Zod schema, mutation hook, REST endpoint, server handler, `cmd/itervox/skills_adapter.go::ApplyFix` dispatch), but **as of v0.2.0 only one rule populates a Fix descriptor that actually works** — the rest of the recommendations are advisory.

| Rule | Fix label | Status |
|---|---|---|
| `UNUSED_PROFILE` | **Disable profile** | ✅ Working. Non-destructive `edit-yaml` action; calls `UpsertProfile` with `Enabled: false`; queues a re-scan. Covered by backend and UI mutation tests. |
| `DUPLICATE_MCP` | (none) | Advisory only. The analyzer does not emit a Fix descriptor because `remove-mcp` is intentionally rejected until four safety guards land — flock against concurrent edits + backup of prior settings.json + structured edit preserving comments and ordering + per-call confirm. None ship today. |
| `DUPLICATE_SKILL`, `BLOATED_PROFILE`, `LARGE_CONTEXT`, `INSTRUCTION_SHADOWING`, `ORPHAN_MCP` | (none) | Advisory only — no Fix descriptor populated. The recommendation tells you what to do; the edit is yours. |
| All Phase-2 (runtime) recommendations | (none) | Advisory only — `HIGH_COST_LOW_USAGE`, `HOOK_STORM`, `CONFIGURED_NOT_LOADED`, `LOADED_NOT_CONFIGURED` ship without Fix descriptors, and the analytics-recommendations section in `SkillsCard` passes a no-op `onApplyFix` stub regardless. |

Destructive fixes always trigger a `window.confirm` before the request goes out — relevant once a second working fix lands.

This skew is intentional for v0.2.0: the file edits the surviving rules would need (rewriting `~/.claude/settings.json`, deleting skill directories, mass-disabling profiles) all involve user-owned files where automated mutation is risky. The v0.2.0 cut ships the safest fix (toggling a profile's `enabled` flag in our own `WORKFLOW.md`) and surfaces every other recommendation as guidance with no auto-apply path.

---

## Architecture

```
internal/skills/
├── types.go             # Inventory, Skill, Capability, etc.
├── scan.go              # Public Scan(projectDir, homeDir, opts)
├── scan_skills.go       # Claude .claude/skills walker
├── scan_plugins.go      # Claude .claude/plugins walker
├── scan_mcp.go          # MCP server scanner (settings.json + .mcp.json)
├── scan_hooks.go        # Claude hooks (flat + nested form)
├── scan_instructions.go # CLAUDE.md / AGENTS.md (recursive, capped)
├── scan_codex.go        # Codex 8-path scanner + .skill-lock provenance
├── scan_omp.go          # Oh My Pi .omp/ + agent dir (skills, agents, commands, MCP, hooks, docs)
├── scan_omp_dirs.go     # per-directory omp readers (commands, MCP, hooks, rules, prompts, context files)
├── scan_omp_walk.go     # which parent .omp/ directories each omp kind is read from
├── scan_omp_code.go     # omp tools, extensions, rules, prompts, plugin registries (listed, never run)
├── analyze_omp.go       # OMP_PROJECT_CODE
├── runtime_claude.go    # Session-log JSONL parser
├── runtime_codex.go     # ~/.codex/history.jsonl + sessions/** parser
├── context_budget.go    # Per-profile cost estimator
├── analyze.go           # Static analyzer (10 production rules + reserved schedule rule)
├── analytics.go         # BuildAnalytics(inv, runtime, profiles)
├── recommend.go         # Runtime-side recommendation engine
└── cache.go             # Cache + mtime-based Stale() check
```

The orchestrator adapter (`cmd/itervox/skills_adapter.go`) implements the `server.SkillsClient` interface and runs the first scan synchronously at daemon startup so the dashboard sees populated data on first request.

---

## When to use the inventory

- **Before adding a new skill / plugin / MCP server** — check the recommendations panel for `BLOATED_PROFILE` or `HIGH_COST_LOW_USAGE` to make sure you're not piling onto an already-overloaded profile.
- **After a few weeks of use** — the runtime-side `CONFIGURED_NOT_LOADED` recommendations point at dead config that's silently inflating your context cost.
- **When debugging an unexpected agent answer** — the inventory shows the full set of CLAUDE.md / instruction docs the agent actually had access to.
- **Before a production cutover** — the `LARGE_CONTEXT` warning is a fast sanity check that no profile is silently > 50K tokens.

---

## Trade-offs and limitations

- **Token counts are approximate** (labelled "estimated" in the UI). They're useful for ratio comparisons, not absolute claims.
- **Runtime evidence depends on logs** — if `~/.itervox/logs/`, `~/.codex/history.jsonl`, and `~/.codex/sessions/**` are all empty, the Analytics tab falls back to the static heuristic and surfaces the "no runtime evidence" hint.
- **The MCP duplicate fix is intentionally manual.** Editing user-controlled config (`~/.claude/settings.json`) from a daemon is reversible only with explicit guards (lockfile, backup copy, structured-edit). Until those guards land, the recommendation surfaces without a Fix button and the operator edits manually.
- **The analyzer is not a substitute for runtime testing.** It catches structural issues (duplicates, dead config, oversized context) but not semantic problems (skill-vs-skill conflicts, prompt regressions). Pair with the Lane-2 route-mocked Playwright suite for those.
