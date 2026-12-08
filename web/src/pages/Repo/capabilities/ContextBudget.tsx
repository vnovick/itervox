// Approximate context cost per capability kind, as bars (#200; moved from
// Settings → SkillsCard). Commands and extensions are not context: a
// command's body loads only when it runs, and extensions are code.

import {
  BUDGET_KEYS,
  SECTION_FILL,
  SECTION_LABELS,
  fmtTokens,
  type BudgetKey,
} from './skillsFormat';

export function ContextBudget({ tokens }: { tokens: Record<BudgetKey, number> }) {
  const totalTokens = BUDGET_KEYS.reduce((s, key) => s + tokens[key], 0);
  const maxTokens = Math.max(1, ...BUDGET_KEYS.map((key) => tokens[key]));
  return (
    <div className="glass-panel px-5 py-[18px]">
      <p className="section-title mb-2">
        Context budget{' '}
        <span className="text-theme-muted text-xs">(approx {fmtTokens(totalTokens)} total)</span>
      </p>
      <div className="space-y-2">
        {BUDGET_KEYS.map((key) => {
          const pct = Math.round((tokens[key] / maxTokens) * 100);
          return (
            <div key={key} className="flex items-center gap-2 text-xs">
              <span className="text-theme-muted flex w-24 flex-shrink-0 items-center gap-1.5">
                <span aria-hidden="true" className={`size-2 rounded-sm ${SECTION_FILL[key]}`} />
                {SECTION_LABELS[key]}
              </span>
              <div className="subtle-fill relative h-2.5 flex-1 overflow-hidden rounded-full">
                <div
                  data-testid={`budget-bar-${key}`}
                  className={`absolute inset-y-0 left-0 rounded-full ${SECTION_FILL[key]}`}
                  style={{ width: `${String(pct)}%` }}
                />
              </div>
              <span className="text-theme-muted w-12 flex-shrink-0 text-right tabular-nums">
                {fmtTokens(tokens[key])}
              </span>
            </div>
          );
        })}
      </div>
      <p className="text-theme-muted mt-3 text-[10px] italic">
        Token counts are approximate (skill body bytes ÷ 4, 800 × MCP server count, hook command
        bytes × 2 ÷ 4, subagent name + description ÷ 4). Useful for ratio comparisons, not absolute
        claims. Run sessions with <code className="font-mono">CLAUDE_CODE_LOG_DIR</code> set to
        refine the MCP figure with observed tool loads.
      </p>
    </div>
  );
}
