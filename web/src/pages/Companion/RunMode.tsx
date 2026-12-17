import { useMemo } from 'react';
import { IssueNowPanel } from '../../components/itervox/changes/IssueNowPanel';
import { PlanSteps } from '../../components/itervox/plan/PlanSteps';
import type { StepProgress } from '../../components/itervox/plan/planFiles';
import { useRunContext } from '../../queries/changes';
import { usePlan } from '../../queries/plan';
import { planVsDiff } from './review/changeMapModel';

/**
 * The companion's Run mode: the run's live context (the Changes tab's Now
 * panel) beside the plan's steps, each ticked off once every file it names
 * has changed in the worktree.
 */
export function RunMode({ identifier, live }: { identifier: string; live: boolean }) {
  const { data: plan } = usePlan(identifier);
  // The same query (and poll) the Now panel reads.
  const { data: ctx } = useRunContext(identifier, { enabled: true, live });
  const marks = useMemo(() => {
    const paths = (ctx?.changedFiles ?? []).map((f) => f.path);
    const out: Record<string, StepProgress> = {};
    for (const r of planVsDiff(plan, paths)) out[r.stepId] = r.progress;
    return out;
  }, [plan, ctx?.changedFiles]);

  return (
    <div className="@container" data-testid="run-mode">
      <div className="grid gap-5 @4xl:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)]">
        <div className="min-w-0">
          <IssueNowPanel identifier={identifier} live={live} />
          {!ctx?.run && (
            <p className="text-theme-muted text-sm italic">
              No run yet — the run&apos;s progress shows here once it starts.
            </p>
          )}
        </div>
        <div className="min-w-0">
          {plan ? (
            <PlanSteps steps={plan.steps} marks={marks} />
          ) : (
            <p className="text-theme-muted text-xs italic">This issue has no plan.</p>
          )}
        </div>
      </div>
    </div>
  );
}
