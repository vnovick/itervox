// CommandsList — the expanded "Commands" section of SkillsCard: every slash
// command the inventory carries, per provider: omp commands (.omp/commands
// and the omp agent directory), Codex and omp prompt templates
// (/prompts:<name>), and commands Claude plugins declare.

import type { SkillsInventory } from '../../../types/schemas';
import { commandRows, fmtTokens } from './skillsFormat';

export function CommandsList({ inventory }: { inventory: SkillsInventory }) {
  const rows = commandRows(inventory);
  return (
    <ul className="border-theme-line mt-3 space-y-1 border-t pt-3" aria-label="Commands">
      {rows.map((c) => (
        <li
          key={c.key}
          className="flex items-center justify-between gap-2 text-xs"
          title={c.description ?? c.filePath}
        >
          <span className="text-theme-text font-mono" title={c.filePath}>
            {c.invocation}
          </span>
          <span className="text-theme-muted truncate">
            {c.source}
            {c.description ? ` · ${c.description}` : ''}
            {c.tokens !== undefined ? ` · ${fmtTokens(c.tokens)} tok` : ''}
          </span>
        </li>
      ))}
      {rows.length === 0 && (
        <li className="text-theme-muted text-xs">
          No commands found in .omp/commands, prompt directories or installed plugins.
        </li>
      )}
    </ul>
  );
}
