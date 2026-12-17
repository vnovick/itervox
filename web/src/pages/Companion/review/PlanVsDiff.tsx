import type { PlanVsDiffRow } from './changeMapModel';

const TONE: Record<PlanVsDiffRow['progress'], string> = {
  done: 'pill-ok',
  partly: 'pill-warn',
  not_done: 'pill-danger',
  no_files: 'pill-neutral',
};

function mark(r: PlanVsDiffRow): string {
  if (r.progress === 'done') return ' ✓';
  if (r.progress === 'partly') return ': partly';
  if (r.progress === 'not_done') return ': not done';
  return ': no files named';
}

/**
 * Plan vs. diff: one chip per plan step (✓ every file it names changed,
 * "partly" some, "not done" none) and one per changed file no step names.
 */
export function PlanVsDiff({
  rows,
  unplanned,
}: {
  rows: readonly PlanVsDiffRow[];
  unplanned: readonly string[];
}) {
  if (rows.length === 0) return null;
  return (
    <section aria-label="Plan vs. diff" className="space-y-1.5">
      <h4 className="eyebrow text-theme-muted">Plan vs. diff</h4>
      <ul className="flex flex-wrap gap-1.5">
        {rows.map((r) => (
          <li
            key={r.stepId}
            data-testid={`plan-vs-diff-${r.stepId}`}
            className={`pill pill-sm ${TONE[r.progress]}`}
            title={`${r.title} — ${String(r.changed)} of ${String(r.total)} files changed`}
          >
            {r.number} {r.title.length > 28 ? `${r.title.slice(0, 27)}…` : r.title}
            {mark(r)}
          </li>
        ))}
        {unplanned.map((p) => (
          <li key={p} className="pill pill-sm pill-warn" data-testid="plan-vs-diff-unplanned">
            not planned: {p.slice(p.lastIndexOf('/') + 1)}
          </li>
        ))}
      </ul>
    </section>
  );
}
