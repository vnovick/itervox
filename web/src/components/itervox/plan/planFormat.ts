import type { Plan } from '../../../types/schemas';
import { fmtAge, fmtTokens } from '../../../utils/format';

const STATUS_PILL: Record<string, string> = {
  drafting: 'pill-accent',
  draft: 'pill-warn',
  failed: 'pill-danger',
  approved: 'pill-ok',
  split: 'pill-ok',
};

/** The pill tone of a plan status (an unknown status is neutral). */
export function planStatusPill(status: string): string {
  return STATUS_PILL[status] ?? 'pill-neutral';
}

/** "profile:planner" → "planner"; "agent.command" → "the agent command". */
export function draftedByLabel(draftedBy: string | undefined): string {
  if (!draftedBy) return '';
  if (draftedBy.startsWith('profile:')) return draftedBy.slice('profile:'.length);
  if (draftedBy === 'agent.command') return 'the agent command';
  return draftedBy;
}

/** "Plan v2 · drafted 4m ago by planner" (the parts the plan carries). */
export function planByline(plan: Plan, now: number): string {
  const parts = [`Plan v${String(plan.revision ?? 1)}`];
  const age = fmtAge(plan.updatedAt ?? plan.createdAt, now);
  const by = draftedByLabel(plan.draftedBy);
  if (age || by)
    parts.push(
      ['drafted', age ? `${age} ago` : '', by ? `by ${by}` : ''].filter(Boolean).join(' '),
    );
  if (plan.status === 'approved') {
    const at = fmtAge(plan.approvedAt, now);
    parts.push(at ? `approved ${at} ago` : 'approved');
  }
  return parts.join(' · ');
}

/** "41.0k in · 3.2k out" for the planner's token use; '' when unknown. */
export function planTokens(plan: Plan): string {
  const t = plan.tokens;
  if (!t || (!t.input && !t.output)) return '';
  return `${fmtTokens(t.input ?? 0)} in · ${fmtTokens(t.output ?? 0)} out`;
}

/** The answer each question gets: the operator's pick, else the recommended option. */
export function effectiveAnswers(
  plan: Plan,
  picked: Readonly<Partial<Record<string, string>>>,
): Record<string, string> {
  const out: Record<string, string> = {};
  const given: Partial<Record<string, string>> = plan.answers ?? {};
  for (const q of plan.questions) {
    const pick = picked[q.id] ?? given[q.id];
    const rec: string | undefined =
      q.recommended !== undefined ? q.options[q.recommended] : undefined;
    const answer = pick ?? rec;
    if (answer !== undefined) out[q.id] = answer;
  }
  return out;
}
