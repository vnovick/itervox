// The review data for DEMO-7 (fix rounding in the tax total): the changed
// files and their patches, the reviewer's verdict with its findings, the
// lanes and the evidence report. Shared by the plan-and-review video and
// the plan-and-review guide shots.

import type { MockApiHandle } from '../../fixtures/mockApi';
import { installIssueData, patch } from './issue';
import { ROUNDING_ID } from './plan';
import { ago } from './studio';

export const ROUNDING_PR = 'https://github.com/acme/shop/pull/41';
export const TAX = 'src/cart/tax.ts';
export const TAX_TEST = 'src/cart/tax.test.ts';
export const RECEIPT = 'src/email/receipt.tsx';
export const DISCOUNT = 'src/cart/discount.ts';
export const REVIEW_FILES = [
  { path: TAX, status: 'modified', additions: 14, deletions: 9 },
  { path: TAX_TEST, status: 'modified', additions: 32, deletions: 0 },
  { path: DISCOUNT, status: 'modified', additions: 3, deletions: 2 },
  { path: RECEIPT, status: 'modified', additions: 4, deletions: 4 },
];
export const REVIEW_PATCHES: Record<string, string> = {
  [TAX]: patch(TAX, '@@ -31,16 +31,21 @@ export function cartTax(items: Item[], rate: number) {', [
    '   const lines = items.map((item) => item.price * item.quantity);',
    '-  const taxed = lines.map((amount) => roundCents(amount * rate));',
    '-  return taxed.reduce((sum, t) => sum + t, 0);',
    '+  // Round once, on the total: per-line rounding drifts by a cent',
    '+  // on carts with many small items.',
    '+  const subtotal = lines.reduce((sum, amount) => sum + amount, 0);',
    '+  return roundCents(subtotal * rate);',
    ' }',
    ' ',
    ' export function roundCents(value: number): number {',
    '-  return Math.round(value * 100) / 100;',
    '+  return Math.round((value + Number.EPSILON) * 100) / 100;',
    ' }',
  ]),
  [DISCOUNT]: patch(
    DISCOUNT,
    '@@ -12,7 +12,8 @@ export function applyDiscount(total: number, code: Code) {',
    [
      '   if (!code.active) return total;',
      '-  return total - roundCents(total * code.percent);',
      '+  const off = total * code.percent;',
      '+  return total - roundCents(off);',
      ' }',
    ],
  ),
  [TAX_TEST]: patch(TAX_TEST, "@@ -1,3 +1,35 @@ import { cartTax } from './tax';", [
    "+it('rounds once for many small items', () => {",
    '+  const items = Array.from({ length: 40 }, () => item(0.35));',
    '+  expect(cartTax(items, 0.2)).toBe(2.8);',
    '+});',
  ]),
  [RECEIPT]: patch(RECEIPT, '@@ -20,4 +20,4 @@ export function Receipt({ order }: Props) {', [
    '-      <Row label="Tax" value={order.lineTax} />',
    '+      <Row label="Tax" value={order.tax} />',
  ]),
};

export function evidenceReport() {
  return {
    identifier: ROUNDING_ID,
    title: 'Fix rounding in the tax total',
    generatedAt: ago(0),
    scope: 'admin',
    runs: [
      {
        runId: 'run-demo-7-1',
        kind: 'worker',
        profile: 'coder',
        backend: 'claude',
        profileModel: 'claude-sonnet-4-6',
        status: 'succeeded',
        startedAt: ago(70),
        finishedAt: ago(52),
        elapsedMs: 18 * 60_000,
        turnCount: 6,
        branchName: 'itervox/demo-7',
        prUrl: ROUNDING_PR,
        checks: {
          signed: {
            required: ['test', 'lint'],
            passed: true,
            checkedAt: ago(53),
            attestRunId: 'att-demo-7-coder',
          },
        },
      },
    ],
    reviews: {
      verdicts: [
        {
          profile: 'reviewer',
          verdict: 'approve',
          backend: 'codex',
          recordedAt: ago(44),
          reasons: 1,
          comments: 2,
        },
      ],
      outcome: { blocked: false, approvals: 1, blocks: 0, quorum: 'any_block' },
    },
    signedChecks: [
      {
        attestRunId: 'att-demo-7-coder',
        profile: 'coder',
        checks: [
          {
            name: 'test',
            passed: true,
            exitCode: 0,
            verified: true,
            startedAt: ago(54),
            durationMs: 38_000,
          },
          {
            name: 'lint',
            passed: true,
            exitCode: 0,
            verified: true,
            startedAt: ago(53),
            durationMs: 5_400,
          },
        ],
        sealed: true,
        verified: true,
      },
    ],
    guardrailBlocks: [],
    approvals: [],
    pullRequests: [
      { url: ROUNDING_PR, branch: 'itervox/demo-7', state: 'recorded', recordedAt: ago(52) },
    ],
    limits: {
      feedSince: ago(60 * 24 * 7),
      feedMaxAgeHours: 168,
      historyRuns: 1,
      reviewsSessionOnly: true,
    },
  };
}

/** The issue's review: the reviewer's verdict and its findings. */
export function roundingReview() {
  return {
    verdicts: [
      {
        profile: 'reviewer',
        verdict: 'approve',
        recordedAt: ago(44),
        comments: [
          {
            path: TAX,
            line: 36,
            priority: 'P2',
            body: 'Round half to even here, as the payment provider does, or totals can differ by a cent.',
          },
          {
            path: DISCOUNT,
            line: 14,
            priority: 'P3',
            body: 'Not in the plan: the discount rounding change needs its own test.',
          },
        ],
      },
    ],
    outcome: { blocked: false, approvals: 1, blocks: 0 },
  };
}

/** `/issues/DEMO-7/lanes`: the discount change needs a second opinion. */
export function roundingLanes() {
  return {
    identifier: ROUNDING_ID,
    base: 'origin/main',
    mergeBase: '7c41e09a2d5b',
    enforced: true,
    lane: 'second_opinion',
    approvalPending: false,
    textAllowed: true,
    files: [
      { ...REVIEW_FILES[0], lane: 'auto', findings: [] },
      { ...REVIEW_FILES[1], lane: 'auto', findings: [] },
      {
        ...REVIEW_FILES[2],
        lane: 'second_opinion',
        rule: 'src/cart/discount.ts',
        findings: [],
      },
      { ...REVIEW_FILES[3], lane: 'auto', findings: [] },
    ],
    reasons: [
      {
        kind: 'lane_rule',
        path: DISCOUNT,
        lane: 'second_opinion',
        rule: 'src/cart/discount.ts',
      },
    ],
    reasonsTotal: 1,
  };
}

/** The issue detail's routes for DEMO-7: the diff, the lanes and the evidence. */
export function installRoundingReview(api: MockApiHandle): void {
  installIssueData(api, {
    [ROUNDING_ID]: {
      diff: () => ({ files: REVIEW_FILES, patches: REVIEW_PATCHES, prUrl: ROUNDING_PR }),
      lanes: roundingLanes,
      evidence: evidenceReport,
    },
  });
}
