import type { ChangeMapGroup, WhyLook } from './changeMapModel';

const DOT: Record<WhyLook['kind'], string> = {
  blocking: 'bg-theme-danger',
  finding: 'bg-theme-warning',
  tests: 'bg-theme-success',
  lane: 'bg-theme-accent',
};

function Bar({ add, del, scale }: { add: number; del: number; scale: number }) {
  return (
    <span className="flex items-center gap-1.5" aria-label={`+${String(add)} −${String(del)}`}>
      <span className="flex h-1.5 w-24 overflow-hidden rounded-full">
        <span
          className="bg-theme-success h-full"
          style={{ width: `${String((add / scale) * 100)}%` }}
        />
        <span
          className="bg-theme-danger h-full"
          style={{ width: `${String((del / scale) * 100)}%` }}
        />
      </span>
      <span className="text-theme-success-text font-mono text-[11px]">+{add}</span>
      {del > 0 && <span className="text-theme-danger-text font-mono text-[11px]">−{del}</span>}
    </span>
  );
}

/**
 * The Review mode's change map: changed files grouped by package, each with
 * the plan step(s) that name it ("none", highlighted, when the plan names it
 * nowhere), its added/removed lines to scale and why it deserves a look.
 * Clicking a row selects the file (its diff opens beside the map).
 */
export function ChangeMap({
  groups,
  scale,
  hasPlan,
  selected,
  onSelect,
}: {
  groups: readonly ChangeMapGroup[];
  scale: number;
  hasPlan: boolean;
  selected: string | null;
  onSelect?: (path: string) => void;
}) {
  return (
    <section aria-label="Change map" className="space-y-1.5">
      <div className="flex items-baseline justify-between gap-2">
        <h4 className="eyebrow text-theme-muted">Change map</h4>
        <span className="text-theme-muted text-[11px]">
          Grouped by package{hasPlan ? ' · step = the plan step it belongs to' : ''}
        </span>
      </div>
      <table className="w-full text-xs">
        <thead className="text-theme-muted text-left text-[11px]">
          <tr>
            <th className="w-[40%] py-1 font-medium">File</th>
            {hasPlan && <th className="py-1 font-medium">Step</th>}
            <th className="py-1 font-medium">Lines, to scale</th>
            <th className="py-1 font-medium">Why look</th>
          </tr>
        </thead>
        {groups.map((g) => (
          <tbody key={g.dir || '(root)'}>
            <tr>
              <th
                colSpan={hasPlan ? 4 : 3}
                scope="rowgroup"
                className="text-theme-text-secondary pt-2 pb-0.5 text-left font-mono text-[11px] font-semibold"
              >
                {g.dir || 'repo root'}
              </th>
            </tr>
            {g.rows.map((r) => {
              const isSel = selected === r.file.path;
              return (
                <tr
                  key={r.file.path}
                  data-testid={`change-row-${r.file.path}`}
                  className={`border-theme-line border-t ${isSel ? 'bg-theme-accent-soft' : ''}`}
                >
                  <td className="max-w-0 py-1 pr-2">
                    {onSelect ? (
                      <button
                        type="button"
                        aria-pressed={isSel}
                        onClick={() => {
                          onSelect(r.file.path);
                        }}
                        className="text-theme-text block w-full truncate text-left font-mono hover:underline"
                        title={r.file.path}
                      >
                        {r.name}
                      </button>
                    ) : (
                      <span
                        className="text-theme-text block truncate font-mono"
                        title={r.file.path}
                      >
                        {r.name}
                      </span>
                    )}
                  </td>
                  {hasPlan && (
                    <td className="py-1 pr-2 whitespace-nowrap">
                      {r.unplanned ? (
                        <span className="tag pill-warn">none</span>
                      ) : (
                        <span className="text-theme-text-secondary">{r.steps.join(' · ')}</span>
                      )}
                    </td>
                  )}
                  <td className="py-1 pr-2">
                    <Bar add={r.file.additions} del={r.file.deletions} scale={scale} />
                  </td>
                  <td className="py-1">
                    <span className="flex flex-wrap gap-x-2 gap-y-0.5">
                      {r.why.map((w) => (
                        <span
                          key={w.kind}
                          className="text-theme-text-secondary flex items-center gap-1"
                        >
                          <span
                            aria-hidden="true"
                            className={`h-2 w-2 rounded-full ${DOT[w.kind]}`}
                          />
                          {w.label}
                        </span>
                      ))}
                    </span>
                  </td>
                </tr>
              );
            })}
          </tbody>
        ))}
      </table>
    </section>
  );
}
