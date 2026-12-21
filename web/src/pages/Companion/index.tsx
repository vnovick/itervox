import { useEffect, type ReactNode } from 'react';
import { useItervoxSSE } from '../../hooks/useItervoxSSE';
import { useIssue } from '../../queries/issues';
import { PLAN_CAPABILITY } from '../../queries/plan';
import { useItervoxStore } from '../../store/itervoxStore';
import { PlanView } from '../../components/itervox/plan/PlanView';
import { COMPANION_MODES, companionIdentifier, type CompanionMode } from './companionPath';
import { useCompanionMode } from './useCompanionMode';
import { RunMode } from './RunMode';
import { ReviewMode } from './review/ReviewMode';

const MODE_LABEL: Record<CompanionMode, string> = { plan: 'Plan', run: 'Run', review: 'Review' };

function Notice({ children }: { children: ReactNode }) {
  return <p className="text-theme-muted px-1 py-3 text-sm">{children}</p>;
}

/**
 * Plan & review companion — one issue, full window, no dashboard chrome:
 * Plan (the planner's proposal, approve & dispatch), Run (what the run is
 * doing beside the plan's steps) and Review (change map, plan vs. diff,
 * findings, evidence). The mode follows the issue unless the operator (or
 * `?mode=`) picks one. App renders it before the main router, like the
 * terminal window; it keeps its own snapshot stream.
 */
export default function Companion({ identifier = companionIdentifier() }: { identifier?: string }) {
  useItervoxSSE();
  const { data: issue } = useIssue(identifier);
  const project = useItervoxStore((s) => s.snapshot?.projectName ?? '');
  const snapshotLoaded = useItervoxStore((s) => s.snapshot !== null);
  const planSupported = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(PLAN_CAPABILITY) ?? false,
  );
  const { mode, setMode, live, following } = useCompanionMode(identifier);

  useEffect(() => {
    document.title = [`${MODE_LABEL[mode]} · ${identifier}`, project, 'Companion']
      .filter(Boolean)
      .join(' — ');
  }, [mode, identifier, project]);

  let body: ReactNode;
  if (!snapshotLoaded) body = <Notice>Connecting…</Notice>;
  else if (mode === 'plan') {
    body = planSupported ? (
      <PlanView identifier={identifier} />
    ) : (
      <Notice>This daemon does not draft plans (it predates the plan companion).</Notice>
    );
  } else if (mode === 'run') body = <RunMode identifier={identifier} live={live} />;
  else body = <ReviewMode identifier={identifier} issue={issue} live={live} />;

  return (
    <div
      data-testid="companion"
      className="bg-theme-bg flex min-h-screen flex-col gap-3 p-4 sm:p-6"
    >
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-1">
          <p className="flex flex-wrap items-center gap-2 text-xs">
            <span
              className="text-theme-text font-mono font-semibold"
              data-testid="companion-identifier"
            >
              {identifier}
            </span>
            {issue?.state && <span className="pill pill-sm pill-neutral">{issue.state}</span>}
            {live && <span className="pill pill-sm pill-ok">running</span>}
            {project && <span className="text-theme-muted">{project}</span>}
          </p>
          <h1 className="text-theme-text text-xl leading-tight font-semibold tracking-[-0.01em]">
            {issue?.title ?? identifier}
          </h1>
        </div>
        <div className="flex flex-col items-end gap-1">
          <div role="tablist" aria-label="Companion mode" className="segmented text-sm">
            {COMPANION_MODES.map((m) => (
              <button
                key={m}
                type="button"
                role="tab"
                aria-selected={mode === m}
                onClick={() => {
                  setMode(m);
                }}
                className="min-h-8 px-4 py-1"
              >
                {MODE_LABEL[m]}
              </button>
            ))}
          </div>
          {following && (
            <span className="text-theme-muted text-[11px]">
              Follows the issue: Run while it runs, Review once it has changes
            </span>
          )}
        </div>
      </header>
      <main className="glass-panel min-h-0 flex-1 rounded-[22px] px-4 py-4 sm:px-5" role="tabpanel">
        {body}
      </main>
    </div>
  );
}
