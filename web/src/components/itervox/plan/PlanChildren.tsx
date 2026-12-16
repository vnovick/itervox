import type { Plan } from '../../../types/schemas';
import { companionHref } from '../../../pages/Companion/companionPath';

/**
 * The sub-issues a split plan became, in step order: each opens its own
 * companion, with a link to the tracker when the adapter gave one. A split
 * that stopped part way shows why; Continue split (PlanActions) resumes it.
 */
export function PlanChildren({ plan }: { plan: Plan }) {
  const titles = new Map(plan.steps.map((s, i) => [s.id, `${String(i + 1)}. ${s.title}`]));
  return (
    <section aria-label="Sub-issues" className="space-y-1.5" data-testid="plan-children">
      <h4 className="eyebrow text-theme-muted">
        Split into {plan.children.length} of {plan.steps.length} sub-issues
      </h4>
      {plan.status === 'split' && plan.error && (
        <p className="banner-danger rounded-lg px-3 py-2 text-xs" role="alert">
          {plan.error}
        </p>
      )}
      <ul className="space-y-1">
        {plan.children.map((c) => (
          <li
            key={`${c.stepId}-${c.identifier}`}
            className="flex flex-wrap items-baseline gap-2 text-xs"
          >
            <a
              href={companionHref(c.identifier)}
              className="text-theme-accent font-mono font-semibold hover:underline"
            >
              {c.identifier}
            </a>
            <span className="text-theme-text-secondary">{titles.get(c.stepId) ?? c.stepId}</span>
            {c.url && (
              <a
                href={c.url}
                target="_blank"
                rel="noopener noreferrer"
                className="text-theme-muted hover:underline"
              >
                tracker
              </a>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}
