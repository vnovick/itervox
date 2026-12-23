import { useScopeAllows } from '../../../hooks/useCallerScope';
import { useIssue } from '../../../queries/issues';
import { useSkipTaskPlan } from '../../../queries/tasks';
import { plainButtonClass } from '../../ui/button/buttonRecipe';

const SECONDARY = plainButtonClass('secondary', 'xs', { pill: true });

/**
 * A task created with "Create and plan" waits for its plan to be approved:
 * say so above the plan, and let an operator start it without one.
 */
export function TaskPlanHold({ identifier }: { identifier: string }) {
  const { data: issue } = useIssue(identifier);
  const operator = useScopeAllows('operator');
  const skip = useSkipTaskPlan();
  if (!issue?.task?.planFirst || issue.task.started) return null;
  return (
    <div
      className="border-theme-line bg-theme-bg-elevated flex flex-wrap items-center gap-2 rounded-xl border px-3 py-2 text-xs"
      data-testid="task-plan-hold"
    >
      <span aria-hidden="true" className="status-dot dot-warn" />
      <span className="text-theme-text-secondary flex-1">
        This task waits for its plan: talk it through with the planner, then approve it to start.
      </span>
      {operator && (
        <button
          type="button"
          className={SECONDARY}
          disabled={skip.isPending}
          onClick={() => {
            skip.mutate(identifier);
          }}
        >
          Start without a plan
        </button>
      )}
    </div>
  );
}
