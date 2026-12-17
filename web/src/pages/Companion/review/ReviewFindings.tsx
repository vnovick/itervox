import { isBlocking, type FileFinding } from './changeMapModel';

/**
 * The reviewers' comments (the issue's latest review): all of them, or
 * those on the selected file. Read-only.
 */
export function ReviewFindings({
  findings,
  file,
}: {
  findings: readonly FileFinding[];
  file: string | null;
}) {
  const shown = file ? findings.filter((f) => f.path === file) : findings;
  if (findings.length === 0) return null;
  return (
    <section aria-label="Findings" className="space-y-1.5">
      <h4 className="eyebrow text-theme-muted">
        Findings · {shown.length}
        {file ? ' on this file' : ''}
      </h4>
      {shown.length === 0 ? (
        <p className="text-theme-muted text-xs">No reviewer comment on this file.</p>
      ) : (
        <ul className="space-y-1.5">
          {shown.map((f) => (
            <li
              key={`${f.profile}-${f.path}-${String(f.line ?? 0)}-${f.body.slice(0, 40)}`}
              className="glass-card space-y-0.5 rounded-[12px] px-3 py-2 text-xs"
            >
              <p className="flex flex-wrap items-center gap-1.5">
                {isBlocking(f) ? (
                  <span className="tag pill-danger">Blocking</span>
                ) : f.priority ? (
                  <span className="tag pill-warn">{f.priority}</span>
                ) : null}
                <span className="text-theme-muted font-mono">
                  {f.profile} · {f.path}
                  {f.line ? `:${String(f.line)}` : ''}
                </span>
              </p>
              <p className="text-theme-text leading-relaxed">{f.body}</p>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
