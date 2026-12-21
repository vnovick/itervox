import type { Plan } from '../../../types/schemas';
import type { StepProgress } from './planFiles';
import { PlanStepHotspots } from './PlanStepHotspots';

const MARK_TEXT: Record<StepProgress, string> = {
  done: '✓',
  partly: 'partly',
  not_done: '',
  no_files: '',
};

/**
 * The plan's steps, numbered: title, files and size, and (selected) the
 * step's detail. Clicking a step selects it (the parent lights up its
 * files); `marks` adds Run mode's progress per step id. A step whose files
 * fall on failure hotspots gets a line under it (PlanStepHotspots).
 */
export function PlanSteps({
  steps,
  selected,
  onSelect,
  marks,
}: {
  steps: Plan['steps'];
  selected?: string | null;
  onSelect?: (id: string | null) => void;
  marks?: Readonly<Record<string, StepProgress>>;
}) {
  if (steps.length === 0) {
    return <p className="text-theme-muted text-xs italic">The plan has no steps.</p>;
  }
  return (
    <section aria-label="Plan steps" className="space-y-1.5">
      <h4 className="eyebrow text-theme-muted">Steps · {steps.length}</h4>
      <ol className="space-y-1.5">
        {steps.map((s, i) => {
          const isSel = selected === s.id;
          const mark = marks?.[s.id];
          const after = s.dependsOn
            .map((d) => steps.findIndex((o) => o.id === d) + 1)
            .filter((n) => n > 0);
          const meta = [
            s.files.join(', '),
            s.size,
            s.shared ? 'shared code' : '',
            after.length > 0 ? `after ${after.join(', ')}` : '',
          ]
            .filter(Boolean)
            .join(' · ');
          return (
            <li key={s.id}>
              <button
                type="button"
                aria-pressed={isSel}
                data-testid={`plan-step-${s.id}`}
                onClick={() => onSelect?.(isSel ? null : s.id)}
                className={`glass-card flex w-full items-start gap-2.5 rounded-[14px] px-3 py-2 text-left ${
                  isSel ? 'ring-theme-accent ring-1' : ''
                }`}
              >
                <span
                  className={`mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full text-[11px] font-semibold ${
                    mark === 'done'
                      ? 'bg-theme-success-soft text-theme-success-text'
                      : 'bg-theme-bg-soft text-theme-text-secondary'
                  }`}
                >
                  {mark === 'done' ? '✓' : i + 1}
                </span>
                <span className="min-w-0 flex-1">
                  <span className="text-theme-text block text-[13px] leading-snug font-medium">
                    {s.title}
                    {mark && MARK_TEXT[mark] && mark !== 'done' && (
                      <span className="tag pill-warn ml-1.5">{MARK_TEXT[mark]}</span>
                    )}
                  </span>
                  {meta && (
                    <span className="text-theme-muted mt-0.5 block truncate font-mono text-[11px]">
                      {meta}
                    </span>
                  )}
                  {isSel && s.detail && (
                    <span className="text-theme-text-secondary mt-1.5 block text-xs leading-relaxed">
                      {s.detail}
                    </span>
                  )}
                </span>
              </button>
              <PlanStepHotspots stepId={s.id} matches={s.hotspots} />
            </li>
          );
        })}
      </ol>
      {onSelect && (
        <p className="text-theme-muted text-[11px]">Click a step to see its detail and files.</p>
      )}
    </section>
  );
}
