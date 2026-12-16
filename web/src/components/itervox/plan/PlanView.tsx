import { lazy, Suspense, useState } from 'react';
import { useApprovePlan, usePlan, useSplitPlan } from '../../../queries/plan';
import { useScopeAllows } from '../../../hooks/useCallerScope';
import { useNow } from '../../../hooks/useNow';
import type { Plan } from '../../../types/schemas';
import { PlanActions } from './PlanActions';
import { PlanBlastRadius } from './PlanBlastRadius';
import { PlanChildren } from './PlanChildren';
import { PlanQuestions } from './PlanQuestions';
import { PlanSteps } from './PlanSteps';
import { effectiveAnswers, planByline, planStatusPill, planTokens } from './planFormat';

// The diagram pulls in @xyflow/react: its own chunk, loaded with a flow.
const PlanFlow = lazy(() => import('./PlanFlow'));

function PlanBody({ identifier, plan }: { identifier: string; plan: Plan }) {
  const operator = useScopeAllows('operator');
  const approve = useApprovePlan(identifier);
  const split = useSplitPlan(identifier);
  const [selected, setSelected] = useState<string | null>(null);
  // The operator's picks belong to one revision; a redraft starts over.
  const rev = `${plan.identifier}:${String(plan.revision ?? 0)}`;
  const [picks, setPicks] = useState<{ rev: string; answers: Record<string, string> }>({
    rev,
    answers: {},
  });
  const picked = picks.rev === rev ? picks.answers : {};
  const answers = effectiveAnswers(plan, picked);
  const editable = operator && plan.status === 'draft';
  const hasFlow = (plan.flow?.nodes.length ?? 0) > 0;
  const tokens = planTokens(plan);

  return (
    <div className="space-y-4">
      <PlanActions
        identifier={identifier}
        plan={plan}
        approving={approve.isPending}
        onApprove={() => {
          approve.mutate({ answers });
        }}
        splitting={split.isPending}
        onSplit={() => {
          split.mutate({ answers });
        }}
      />
      {plan.children.length > 0 && <PlanChildren plan={plan} />}
      {plan.status === 'drafting' && (
        <p className="text-theme-text-secondary flex items-center gap-2 text-sm" role="status">
          <span aria-hidden="true" className="status-dot dot-warn animate-pulse" />
          Planning…
        </p>
      )}
      {plan.status === 'failed' && (
        <p className="banner-danger rounded-lg px-3 py-2 text-sm" role="alert">
          The plan could not be drafted{plan.error ? `: ${plan.error}` : '.'} Redraft to try again.
        </p>
      )}
      {plan.note && (
        <p className="text-theme-muted text-xs">
          Guidance: <span className="text-theme-text-secondary">{plan.note}</span>
        </p>
      )}
      {plan.grounded === false && (
        <p className="text-theme-warning-text text-xs" data-testid="plan-not-grounded">
          Planned from the issue text only.
        </p>
      )}
      {plan.summary && <p className="text-theme-text text-sm leading-relaxed">{plan.summary}</p>}
      {plan.status !== 'drafting' && (
        <div className="@container">
          {hasFlow && plan.flow && (
            <div className="mb-5">
              <Suspense fallback={<p className="text-theme-muted text-xs">Loading the flow…</p>}>
                <PlanFlow flow={plan.flow} />
              </Suspense>
            </div>
          )}
          <div className="grid gap-5 @4xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1fr)]">
            <PlanSteps steps={plan.steps} selected={selected} onSelect={setSelected} />
            <PlanBlastRadius steps={plan.steps} selectedStep={selected} />
            <PlanQuestions
              plan={plan}
              answers={answers}
              onAnswer={
                editable
                  ? (q, opt) => {
                      setPicks({ rev, answers: { ...picked, [q]: opt } });
                    }
                  : undefined
              }
            />
          </div>
        </div>
      )}
      {(tokens || plan.status === 'approved') && (
        <p className="text-theme-muted border-theme-line border-t pt-2 text-[11px]">
          {plan.status === 'approved'
            ? "The approved plan is the next worker run's first handoff (.itervox/handoff/…_plan.md)."
            : "Approving makes the plan the next worker run's first handoff."}
          {tokens ? ` · Planner used ${tokens} tokens` : ''}
        </p>
      )}
    </div>
  );
}

/**
 * Plan & review companion — the issue's plan (the companion's Plan mode and
 * the issue detail's Plan tab): status, steps, the flow diagram, blast
 * radius, open questions, assumptions, risks and the checks, with Draft /
 * Redraft, Approve & dispatch and Discard. Re-reads every 2 s while
 * drafting.
 */
export function PlanView({ identifier }: { identifier: string }) {
  const { data: plan, isLoading, error } = usePlan(identifier);
  const now = useNow(30_000);
  if (isLoading) return <p className="text-theme-muted text-sm">Loading the plan…</p>;
  if (error) return <p className="text-theme-danger-text text-sm">{error.message}</p>;
  return (
    <div className="space-y-3" data-testid="plan-view">
      {plan ? (
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <span className={`pill pill-sm ${planStatusPill(plan.status)}`} data-testid="plan-status">
            {plan.status}
          </span>
          <span className="text-theme-muted">{planByline(plan, now)}</span>
        </div>
      ) : null}
      {plan ? (
        <PlanBody identifier={identifier} plan={plan} />
      ) : (
        <div className="space-y-3">
          <p className="text-theme-muted text-sm">
            No plan yet. A planner reads the issue (and the code, when it has a checkout) and
            proposes steps, a flow and open questions before any agent runs.
          </p>
          <PlanActions identifier={identifier} plan={null} approving={false} onApprove={() => {}} />
        </div>
      )}
    </div>
  );
}
