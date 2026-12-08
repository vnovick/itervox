// Skill cost split by provider (claude / codex / omp / shared), inferred from
// each skill's source path (#200; moved from Settings → SkillsCard).

import { useMemo } from 'react';
import type { Skill, SkillsInventory } from '../../../types/schemas';
import {
  PROVIDER_FILL,
  SKILL_PROVIDERS as PROVIDERS,
  type SkillProvider,
  classifyProvider,
  fmtTokens,
} from './skillsFormat';

export function ProviderBreakdown({ inventory }: { inventory: SkillsInventory }) {
  const stats = useMemo(() => {
    const allSkills: Skill[] = [...(inventory.Skills ?? [])];
    for (const p of inventory.Plugins ?? []) allSkills.push(...(p.Skills ?? []));

    const byProvider: Record<SkillProvider, { count: number; tokens: number }> = {
      claude: { count: 0, tokens: 0 },
      codex: { count: 0, tokens: 0 },
      omp: { count: 0, tokens: 0 },
      shared: { count: 0, tokens: 0 },
    };
    for (const s of allSkills) {
      const provider = classifyProvider(s);
      byProvider[provider].count += 1;
      byProvider[provider].tokens += s.ApproxTokens;
    }
    return byProvider;
  }, [inventory]);

  const total = PROVIDERS.reduce((sum, p) => sum + stats[p].tokens, 0);
  const max = Math.max(1, ...PROVIDERS.map((p) => stats[p].tokens));

  return (
    <div className="glass-panel px-5 py-[18px]">
      <p className="section-title mb-2">
        By provider <span className="text-theme-muted text-xs">(skill cost split)</span>
      </p>
      <div className="space-y-2">
        {PROVIDERS.map((p) => {
          const s = stats[p];
          const pct = Math.round((s.tokens / max) * 100);
          return (
            <div key={p} className="flex items-center gap-2 text-xs">
              <span className="text-theme-muted flex w-24 flex-shrink-0 items-center gap-1.5 capitalize">
                <span aria-hidden="true" className={`size-2 rounded-sm ${PROVIDER_FILL[p]}`} />
                {p}
              </span>
              <span className="text-theme-text w-10 flex-shrink-0 tabular-nums">{s.count}</span>
              <div className="subtle-fill relative h-2.5 flex-1 overflow-hidden rounded-full">
                <div
                  data-testid={`provider-bar-${p}`}
                  className={`absolute inset-y-0 left-0 rounded-full ${PROVIDER_FILL[p]}`}
                  style={{ width: `${String(pct)}%` }}
                />
              </div>
              <span className="text-theme-muted w-12 flex-shrink-0 text-right tabular-nums">
                {fmtTokens(s.tokens)}
              </span>
            </div>
          );
        })}
      </div>
      <p className="text-theme-muted mt-3 text-[10px] italic">
        Total skill cost: {fmtTokens(total)}. Provider is inferred from the source path:{' '}
        <code className="font-mono">~/.claude/skills/</code> = claude,{' '}
        <code className="font-mono">~/.codex/skills/</code> = codex,{' '}
        <code className="font-mono">.omp/skills/</code> = omp,{' '}
        <code className="font-mono">~/.agents/skills/</code> = shared (loaded by both).
      </p>
    </div>
  );
}
