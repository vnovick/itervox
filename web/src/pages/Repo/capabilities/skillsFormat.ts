// Shared labels and formatters for the skills inventory surfaces on the Repo
// Analysis page (#200; moved from Settings → SkillsCard).

import type { InventoryFix, SkillsInventory } from '../../../types/schemas';

/** The capability kinds that cost context, one bar each in the context budget. */
export type BudgetKey = 'skills' | 'subagents' | 'plugins' | 'mcp' | 'hooks' | 'instructions';

/** Every capability tile: the budget kinds plus commands and code (extensions, tools). */
export type SectionKey = BudgetKey | 'commands' | 'extensions';

export const BUDGET_KEYS: readonly BudgetKey[] = [
  'skills',
  'subagents',
  'plugins',
  'mcp',
  'hooks',
  'instructions',
];

export const SECTION_KEYS: readonly SectionKey[] = [...BUDGET_KEYS, 'commands', 'extensions'];

export const SECTION_LABELS: Record<SectionKey, string> = {
  skills: 'Skills',
  subagents: 'Subagents',
  plugins: 'Plugins',
  mcp: 'MCP Servers',
  hooks: 'Hooks',
  instructions: 'Instructions',
  commands: 'Commands',
  extensions: 'Extensions',
};

export const SEVERITY_BG: Record<string, string> = {
  error: 'pill-danger',
  warn: 'pill-warn',
  info: 'pill-accent',
};

// Display-time relabeling. The Go scanner's `Source` strings are designed
// for diffing/grouping; this map turns them into operator-friendly labels
// that say which provider owns the path.
const SOURCE_LABELS: Record<string, string> = {
  user: 'Claude (user)',
  project: 'Claude (project)',
  'user-codex': 'Codex (user)',
  'system-codex': 'Codex (system)',
  superpowers: 'Codex (superpowers)',
  'shared-agents': 'Shared (~/.agents)',
  system: 'Claude (system)',
  'project-omp': 'omp (project)',
  'user-omp': 'omp (user)',
};

export function labelSource(source: string): string {
  if (SOURCE_LABELS[source]) return SOURCE_LABELS[source];
  if (source.startsWith('plugin:')) return `Plugin (${source.slice('plugin:'.length)})`;
  if (source.startsWith('marketplace:'))
    return `Marketplace (${source.slice('marketplace:'.length)})`;
  return source;
}

/** The providers the skill cost split shows, in display order. */
export const SKILL_PROVIDERS = ['claude', 'codex', 'omp', 'shared'] as const;

export type SkillProvider = (typeof SKILL_PROVIDERS)[number];

/** Bar fill per provider: claude, shared, codex and omp keep one colour across the page. */
export const PROVIDER_FILL: Record<SkillProvider, string> = {
  claude: 'bg-theme-series-1',
  shared: 'bg-theme-series-2',
  codex: 'bg-theme-series-3',
  omp: 'bg-theme-series-4',
};

/** Bar fill per capability kind (context budget), one data series each. */
export const SECTION_FILL: Record<BudgetKey, string> = {
  skills: 'bg-theme-series-1',
  subagents: 'bg-theme-series-2',
  plugins: 'bg-theme-series-3',
  mcp: 'bg-theme-series-4',
  hooks: 'bg-theme-series-5',
  instructions: 'bg-theme-series-6',
};

export function classifyProvider(s: { Provider: string; Source: string }): SkillProvider {
  // Trust Source first — it carries higher-resolution truth than Provider.
  if (s.Provider === 'omp' || s.Source.endsWith('-omp')) return 'omp';
  if (s.Source.includes('codex') || s.Source === 'superpowers') return 'codex';
  if (s.Source === 'shared-agents') return 'shared';
  return s.Provider === 'codex' ? 'codex' : 'claude';
}

export function fmtTokens(n: number): string {
  if (n < 1000) return String(n);
  if (n < 10000) return `${(n / 1000).toFixed(1)}k`;
  return `${String(Math.round(n / 1000))}k`;
}

/** The Fix descriptor a recommendation row can apply. */
export type FixDescriptor = Pick<InventoryFix, 'Label' | 'Action' | 'Target' | 'Destructive'>;

/** Per-section counts and approximate context tokens of an inventory. */
export function inventoryTotals(inventory: SkillsInventory): {
  counts: Record<SectionKey, number>;
  tokens: Record<SectionKey, number>;
} {
  const commands = commandRows(inventory);
  const counts: Record<SectionKey, number> = {
    skills: inventory.Skills?.length ?? 0,
    subagents: inventory.Subagents?.length ?? 0,
    plugins: inventory.Plugins?.length ?? 0,
    mcp: inventory.MCPServers?.length ?? 0,
    hooks: inventory.Hooks?.length ?? 0,
    instructions: inventory.Instructions?.length ?? 0,
    commands: commands.length,
    extensions: (inventory.Extensions?.length ?? 0) + (inventory.Tools?.length ?? 0),
  };
  const tokens: Record<SectionKey, number> = {
    skills: (inventory.Skills ?? []).reduce((sum, s) => sum + s.ApproxTokens, 0),
    // Only a subagent's name and description sit in the main context; its
    // body loads when the subagent is invoked.
    subagents: (inventory.Subagents ?? []).reduce(
      (sum, a) => sum + Math.ceil(((a.Description ?? '').length + a.Name.length) / 4),
      0,
    ),
    plugins: (inventory.Plugins ?? []).reduce((sum, p) => sum + p.ApproxTokens, 0),
    mcp: counts.mcp * 800,
    hooks: (inventory.Hooks ?? []).reduce((sum, h) => sum + h.ApproxTokens, 0),
    instructions: (inventory.Instructions ?? []).reduce((sum, d) => sum + d.ApproxTokens, 0),
    // A command's body loads only when it is run; extensions and tools are
    // code, not prompt text. Neither joins the context budget.
    commands: commands.reduce((sum, c) => sum + (c.tokens ?? 0), 0),
    extensions: 0,
  };
  return { counts, tokens };
}

/** One row of the Commands section: how the command is run, and where it comes from. */
export interface CommandRow {
  key: string;
  invocation: string;
  source: string;
  description?: string;
  filePath?: string;
  tokens?: number;
}

/**
 * Every slash command the inventory carries, for each provider that has
 * them: omp commands (`/<name>`), Codex and omp prompt templates
 * (`/prompts:<name>`), and commands Claude plugins declare (`/<name>`).
 */
export function commandRows(inventory: SkillsInventory): CommandRow[] {
  const rows: CommandRow[] = [];
  for (const c of inventory.Commands ?? []) {
    rows.push({
      key: `command-${c.Source}-${c.Name}`,
      invocation: `/${c.Name}`,
      source: labelSource(c.Source),
      description: c.Description,
      filePath: c.FilePath,
      tokens: c.ApproxTokens,
    });
  }
  for (const p of inventory.Prompts ?? []) {
    rows.push({
      key: `prompt-${p.Source}-${p.Name}`,
      invocation: `/prompts:${p.Name}`,
      source: labelSource(p.Source),
      description: p.Description,
      filePath: p.FilePath,
      tokens: p.ApproxTokens,
    });
  }
  for (const plugin of inventory.Plugins ?? []) {
    for (const c of plugin.Commands ?? []) {
      rows.push({
        key: `plugin-${plugin.Source}-${plugin.Name}-${c.Name}`,
        invocation: `/${c.Name}`,
        source: `Plugin (${plugin.Name})`,
        description: c.Description,
        filePath: c.FilePath,
      });
    }
  }
  return rows;
}
