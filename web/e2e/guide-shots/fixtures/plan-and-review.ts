// Plan & review guide: the plan data the guide videos use
// (guide-videos/fixtures/plan.ts and review.ts), as fixed scenarios for
// still shots: DEMO-17 with a drafted plan, DEMO-22 split into sub-issues,
// DEMO-7 in review against its approved plan.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import type { TrackerIssue } from '../../../src/types/schemas';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import {
  PlanStore,
  RECEIPT_ID,
  ROUNDING_ID,
  SEARCH_CHILDREN,
  SEARCH_ID,
  installPlans,
  receiptPlan,
  roundingPlan,
  searchSplit,
} from '../../guide-videos/fixtures/plan';
import { installRoundingReview, roundingReview } from '../../guide-videos/fixtures/review';

export { RECEIPT_ID, ROUNDING_ID, SEARCH_ID };

const CAPS = ['run_context', 'issue_evidence', 'issue_plan'];

const CHILD_TITLES = [
  'Index orders by number and email',
  'Add the search box to the orders page',
  'Serve GET /admin/orders?q= and wire the box to it',
];

function issues(over: Record<string, Partial<TrackerIssue>>, extra: TrackerIssue[] = []) {
  return [...ISSUES.map((i) => ({ ...i, ...(over[i.identifier] ?? {}) })), ...extra];
}

const searchIssue = makeIssue({
  identifier: SEARCH_ID,
  title: 'Add order search to the admin',
  state: 'Backlog',
  labels: ['admin'],
  url: 'https://example.com/acme/shop/issues/22',
});

const children = SEARCH_CHILDREN.map((identifier, i) =>
  makeIssue({
    identifier,
    title: CHILD_TITLES[i],
    state: 'Todo',
    labels: ['admin'],
    url: `https://example.com/acme/shop/issues/${identifier.slice(5)}`,
  }),
);

export const planScenario: Scenario = {
  snapshot: studioSnapshot({ capabilities: CAPS, maxConcurrentAgents: 4 }),
  issues: issues(
    {
      [RECEIPT_ID]: { state: 'Backlog' },
      [ROUNDING_ID]: { branchName: 'itervox/demo-7', review: roundingReview() },
    },
    [searchIssue, ...children],
  ),
  logs: {},
};

/** The plans (a draft, a split and an approved one) and DEMO-7's review data. */
export function planMocks(api: MockApiHandle): void {
  // The issue detail's routes, with DEMO-7's diff, lanes and evidence.
  installRoundingReview(api);
  installPlans(
    api,
    new PlanStore({
      [RECEIPT_ID]: receiptPlan('Reuse the order email layout'),
      [SEARCH_ID]: searchSplit({ q1: 'Whole address' }),
      [ROUNDING_ID]: roundingPlan(),
    }),
  );
}
