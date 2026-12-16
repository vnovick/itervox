import { describe, expect, it } from 'vitest';
import {
  PlanApproveResultSchema,
  PlanSchema,
  QueuedReviewRowSchema,
} from '../../../../types/schemas';
import { draftPlanJson } from './planFixture';

describe('PlanSchema', () => {
  it('parses the contract sample', () => {
    const plan = PlanSchema.parse(draftPlanJson);
    expect(plan.status).toBe('draft');
    expect(plan.steps).toHaveLength(3);
    expect(plan.flow?.edges[1]).toEqual({ from: 'n2', to: 'n3', label: 'on retry', new: true });
    expect(plan.questions[0]?.recommended).toBe(0);
    expect(plan.tokens?.input).toBe(41000);
  });

  it('accepts a minimal drafting plan with every optional list absent or null', () => {
    const plan = PlanSchema.parse({
      identifier: '#12',
      status: 'drafting',
      steps: null,
      questions: undefined,
    });
    expect(plan.steps).toEqual([]);
    expect(plan.questions).toEqual([]);
    expect(plan.assumptions).toEqual([]);
    expect(plan.risks).toEqual([]);
    expect(plan.checks).toEqual([]);
    expect(plan.flow).toBeUndefined();
  });

  it('keeps an unknown status as a string', () => {
    expect(PlanSchema.parse({ identifier: 'A-1', status: 'superseded' }).status).toBe('superseded');
  });

  it('defaults a step without files to an empty list', () => {
    const plan = PlanSchema.parse({
      identifier: 'A-1',
      status: 'draft',
      steps: [{ id: 's', title: 't' }],
    });
    expect(plan.steps[0]?.files).toEqual([]);
  });

  it('rejects malformed plans', () => {
    expect(PlanSchema.safeParse({ status: 'draft' }).success).toBe(false); // no identifier
    expect(PlanSchema.safeParse({ identifier: 'A-1' }).success).toBe(false); // no status
    expect(
      PlanSchema.safeParse({ identifier: 'A-1', status: 'draft', steps: [{ id: 's1' }] }).success,
    ).toBe(false); // a step without a title
    expect(
      PlanSchema.safeParse({
        identifier: 'A-1',
        status: 'draft',
        questions: [{ id: 'q', text: 't', options: ['a'], recommended: -1 }],
      }).success,
    ).toBe(false);
    expect(
      PlanSchema.safeParse({ identifier: 'A-1', status: 'draft', flow: { nodes: [{ id: 'n' }] } })
        .success,
    ).toBe(false); // a node without a label
  });

  it('parses the approve result and the queued row hasPlan flag', () => {
    const res = PlanApproveResultSchema.parse({
      plan: { ...draftPlanJson, status: 'approved' },
      queuedAt: '2026-12-09T09:00:00Z',
      movedTo: 'In Progress',
    });
    expect(res.plan.status).toBe('approved');
    expect(
      QueuedReviewRowSchema.parse({
        identifier: 'A-1',
        comments: 0,
        moveToActive: true,
        queuedAt: 'x',
        hasPlan: true,
      }).hasPlan,
    ).toBe(true);
  });
});
