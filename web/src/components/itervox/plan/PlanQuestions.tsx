import type { ReactNode } from 'react';
import type { Plan } from '../../../types/schemas';

function Block({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-1.5">
      <h4 className="eyebrow text-theme-muted">{title}</h4>
      {children}
    </section>
  );
}

function Lines({ items, mono = false }: { items: readonly string[]; mono?: boolean }) {
  return (
    <ul className="space-y-1">
      {items.map((t) => (
        <li
          key={t}
          // .code-line brings its own text colour for its dark strip; the
          // theme's secondary text would be dark on it in the light theme.
          className={`text-xs leading-relaxed ${mono ? 'code-line font-mono' : 'text-theme-text-secondary'}`}
        >
          {t}
        </li>
      ))}
    </ul>
  );
}

/**
 * The plan's right-hand column: open questions (option buttons, the
 * planner's pick marked; `answers` holds the chosen option per question),
 * assumptions, risks and the "Done means" checks.
 */
export function PlanQuestions({
  plan,
  answers,
  onAnswer,
}: {
  plan: Plan;
  answers: Readonly<Record<string, string>>;
  /** Absent: the answers are read-only (approved, or no operator scope). */
  onAnswer?: (questionId: string, option: string) => void;
}) {
  return (
    <div className="space-y-4">
      {plan.questions.length > 0 && (
        <Block
          title={`Open question${plan.questions.length === 1 ? '' : 's'} · ${String(plan.questions.length)}`}
        >
          {plan.questions.map((q) => (
            <div key={q.id} className="space-y-1.5" data-testid={`plan-question-${q.id}`}>
              <p className="text-theme-text text-[13px] leading-snug">{q.text}</p>
              <div role="group" aria-label={q.text} className="flex flex-wrap gap-1.5">
                {q.options.map((opt, i) => {
                  const chosen = answers[q.id] === opt;
                  return (
                    <button
                      key={opt}
                      type="button"
                      aria-pressed={chosen}
                      disabled={!onAnswer}
                      onClick={() => onAnswer?.(q.id, opt)}
                      className={`rounded-full border px-2.5 py-1 text-xs ${
                        chosen
                          ? 'border-theme-accent bg-theme-accent-soft text-theme-text font-medium'
                          : 'border-theme-line text-theme-text-secondary hover:border-theme-line-strong'
                      } disabled:cursor-default`}
                    >
                      {opt}
                      {q.recommended === i && (
                        <span className="text-theme-muted ml-1">(planner&apos;s pick)</span>
                      )}
                    </button>
                  );
                })}
              </div>
            </div>
          ))}
        </Block>
      )}
      {plan.assumptions.length > 0 && (
        <Block title="Assumptions">
          <Lines items={plan.assumptions} />
        </Block>
      )}
      {plan.risks.length > 0 && (
        <Block title="Risks">
          <Lines items={plan.risks} />
        </Block>
      )}
      {plan.checks.length > 0 && (
        <Block title="Done means">
          <Lines items={plan.checks} mono />
          <p className="text-theme-muted text-[11px]">
            Once approved, the issue&apos;s runs must prove each one as evidence (
            <span className="whitespace-nowrap">plan-1</span>,{' '}
            <span className="whitespace-nowrap">plan-2</span>, …) before it moves on.
          </p>
        </Block>
      )}
    </div>
  );
}
