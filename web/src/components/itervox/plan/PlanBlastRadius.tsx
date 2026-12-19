import { useMemo } from 'react';
import type { Plan } from '../../../types/schemas';
import { blastArea, blastRadius } from './planFiles';

/**
 * The plan's blast radius: the files its steps name, counted per area (top
 * two path segments), with a bar to scale. The selected step's areas are
 * highlighted.
 */
export function PlanBlastRadius({
  steps,
  selectedStep,
}: {
  steps: Plan['steps'];
  selectedStep?: string | null;
}) {
  const rows = useMemo(() => blastRadius(steps), [steps]);
  const lit = useMemo(() => {
    const step = steps.find((s) => s.id === selectedStep);
    return new Set((step?.files ?? []).map(blastArea));
  }, [steps, selectedStep]);
  if (rows.length === 0) return null;
  const max = Math.max(...rows.map((r) => r.files));
  return (
    <section aria-label="Blast radius" className="space-y-1.5">
      <h4 className="eyebrow text-theme-muted">Blast radius</h4>
      <ul className="space-y-1">
        {rows.map((r) => (
          <li
            key={r.area}
            data-testid={`blast-${r.area}`}
            className={`grid grid-cols-[minmax(0,10rem)_1fr_auto] items-center gap-2 text-xs ${
              lit.has(r.area) ? 'text-theme-text font-medium' : 'text-theme-text-secondary'
            }`}
          >
            <code className="truncate font-mono">{r.area}</code>
            <span className="bg-theme-bg-soft h-1.5 overflow-hidden rounded-full">
              <span
                className={`block h-full rounded-full ${lit.has(r.area) ? 'bg-theme-accent' : 'bg-theme-muted'}`}
                style={{ width: `${String((r.files / max) * 100)}%` }}
              />
            </span>
            <span className="text-theme-muted">
              {r.files} {r.files === 1 ? 'file' : 'files'}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}
