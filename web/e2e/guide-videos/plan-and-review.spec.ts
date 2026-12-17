// Videos for site/src/content/docs/guides/plan-and-review.mdx: the plan &
// review companion. Draft a plan for an issue and approve it; split a
// multi-step plan into sub-issues; review the finished change against the
// plan (plan vs. diff, the change map, a file's diff and the evidence).

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, patch, runContext } from './fixtures/issue';
import {
  PlanStore,
  RECEIPT_ID,
  ROUNDING_ID,
  SEARCH_CHILDREN,
  SEARCH_ID,
  installPlans,
  receiptDrafting,
  receiptPlan,
  roundingPlan,
  searchPlan,
  searchSplit,
} from './fixtures/plan';
import { makeIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';
import type { TrackerIssue } from '../../src/types/schemas';

const GUIDE = 'site/src/content/docs/guides/plan-and-review.mdx';
const CAPS = ['run_context', 'issue_evidence', 'issue_plan'];

/** The studio's issues with `over` applied by identifier, plus `extra`. */
function issues(over: Record<string, Partial<TrackerIssue>>, extra: TrackerIssue[] = []) {
  return [...ISSUES.map((i) => ({ ...i, ...(over[i.identifier] ?? {}) })), ...extra];
}

// --- 1. Draft and approve a plan --------------------------------------------

const RECEIPT_TITLE = 'Email receipt after payment';
const draftLive = new Live({
  snapshot: studioSnapshot({ capabilities: CAPS }),
  issues: issues({ [RECEIPT_ID]: { state: 'Backlog' } }),
  logs: {},
});
const draftPlans = new PlanStore();
let receiptRunning = false;

defineGuideVideo('plan-and-review', {
  slug: 'draft-and-approve-a-plan',
  title: 'Draft and approve a plan',
  caption:
    'Have a planner draft the issue’s plan (steps, a flow diagram, open questions, Done means), answer its questions, and approve it to start the worker.',
  targetGuide: GUIDE,
  targetSection: 'Plan',
  readme: true,
  scenario: draftLive.scenario,
  route: '/',
  mocks: async (api, page) => {
    draftLive.install(api);
    installIssueData(api, {
      // Run mode's Now panel: nothing until the approved plan's run starts.
      [RECEIPT_ID]: {
        context: () =>
          receiptRunning
            ? runContext(
                RECEIPT_ID,
                {
                  currentStep: 'Rendering the receipt email from the order email layout.',
                  lastToolCall: { name: 'Edit', target: 'src/email/receipt.tsx', at: ago(0) },
                  toolCalls: 6,
                  turnCount: 2,
                  totalTokens: 14_800,
                },
                [{ path: 'src/email/receipt.tsx', status: 'added', additions: 48, deletions: 0 }],
              )
            : runContext(RECEIPT_ID, null),
      },
    });
    installPlans(api, draftPlans, {
      onDraft: (_id, note) => {
        // The planner takes a few seconds: drafting, then the draft.
        setTimeout(() => draftPlans.set(RECEIPT_ID, receiptPlan(note)), 3200);
        return receiptDrafting(note);
      },
      onApprove: (id, answers) => {
        draftLive.update((s) => ({
          ...s,
          issues: s.issues.map((i) => (i.identifier === id ? { ...i, state: 'Todo' } : i)),
        }));
        return {
          plan: { ...receiptPlan(''), status: 'approved', answers, approvedAt: ago(0) },
          movedTo: 'Todo',
        };
      },
    });
    // Open companion opens a new window; for the video it opens in this one.
    await page.addInitScript(() => {
      window.open = (url?: string | URL) => {
        if (url) window.location.assign(String(url));
        return null;
      };
    });
  },
  ready: (p) => expect(p.getByRole('button', { name: RECEIPT_TITLE })).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say('DEMO-17 is next in the backlog', 'Plan it before an agent writes any code', {
      numbered: false,
      hold: 600,
    });
    await v.click(p.getByRole('button', { name: RECEIPT_TITLE }), { after: 900 });
    const panel = p.getByRole('dialog', { name: RECEIPT_ID });
    await v.say('Open the issue’s Plan tab', 'or the companion: one window per issue');
    await v.click(panel.getByRole('tab', { name: 'Plan' }), { after: 1200 });
    await v.click(panel.getByRole('button', { name: /Open companion/ }), { after: 600 });
    await expect(p.getByTestId('companion')).toBeVisible();
    await expect(p.getByRole('button', { name: 'Draft plan' })).toBeVisible();
    await v.hold(300);

    await v.say('Draft plan', 'Optional guidance for the planner');
    await v.click(p.getByRole('button', { name: 'Add guidance' }), { after: 400 });
    await v.type(p.getByRole('textbox'), 'Reuse the order email layout', { delay: 45 });
    await v.click(p.getByRole('button', { name: 'Draft plan' }), { after: 200 });
    await v.say('The planner reads a throwaway checkout', 'Read only; deleted afterwards', {
      numbered: false,
    });
    await expect(p.getByText('Planning…')).toBeVisible();
    await expect(p.getByTestId('plan-step-s1')).toBeVisible({ timeout: 15_000 });
    await v.hold(300);

    await v.say('Read the plan', 'Steps with their files and size, and how the flow changes');
    await v.highlight(p.getByRole('region', { name: 'How the flow changes' }), 2000);
    await v.click(p.getByTestId('plan-step-s2'), { after: 1500 });

    await v.say('Answer the open questions', 'The planner’s pick is marked');
    const q2 = p.getByTestId('plan-question-q2');
    await v.reveal(q2);
    await v.click(q2.getByRole('button', { name: 'The email given at checkout' }), {
      after: 700,
    });
    v.poster();
    await v.say('Done means', 'The checks the worker will run');
    await v.highlight(p.getByRole('region', { name: 'Done means' }), 1500);

    await v.say('Approve & dispatch', 'The plan is the worker’s first handoff');
    await v.click(p.getByRole('button', { name: 'Approve & dispatch' }), { after: 400 });
    await expect(p.getByTestId('plan-status')).toHaveText('approved');
    await v.hold(1000);
    // The tick picks it up; the companion follows the issue into Run mode.
    receiptRunning = true;
    draftLive.snapshot({
      running: [
        ...runningRows(),
        makeRunningRow({
          identifier: RECEIPT_ID,
          state: 'Todo',
          backend: 'claude',
          sessionId: 'sess-demo-17',
          lastEvent: 'tool_use:Read',
          lastEventAt: ago(0),
          startedAt: ago(0),
          elapsedMs: 4_000,
          turnCount: 1,
          tokens: 3_100,
        }),
      ],
    });
    await expect(p.getByTestId('run-mode')).toBeVisible({ timeout: 8_000 });
    await v.say('The run starts', 'Run mode ticks off each step as its files change', {
      numbered: false,
    });
    await v.hold(2000);
  },
});

// --- 2. Split into sub-issues -----------------------------------------------

const SEARCH_TITLE = 'Add order search to the admin';
const SEARCH_ISSUE = makeIssue({
  identifier: SEARCH_ID,
  title: SEARCH_TITLE,
  state: 'Backlog',
  labels: ['admin'],
  url: 'https://example.com/acme/shop/issues/22',
});
const CHILD_TITLES = [
  'Index orders by number and email',
  'Add the search box to the orders page',
  'Serve GET /admin/orders?q= and wire the box to it',
];
const splitLive = new Live({
  // Room for the two sub-issues the split starts beside the two running.
  snapshot: studioSnapshot({ capabilities: CAPS, maxConcurrentAgents: 4 }),
  issues: issues({}, [SEARCH_ISSUE]),
  logs: {},
});
const splitPlans = new PlanStore({ [SEARCH_ID]: searchPlan() });

function children(): TrackerIssue[] {
  return SEARCH_CHILDREN.map((identifier, i) =>
    makeIssue({
      identifier,
      title: CHILD_TITLES[i],
      state: 'Todo',
      labels: ['admin'],
      url: `https://example.com/acme/shop/issues/${identifier.slice(5)}`,
      ...(i === 2
        ? {
            blockedBy: [SEARCH_CHILDREN[1]],
            blockedByDetails: [{ identifier: SEARCH_CHILDREN[1], state: 'Todo' }],
          }
        : {}),
    }),
  );
}

defineGuideVideo('plan-and-review', {
  slug: 'split-into-sub-issues',
  title: 'Split a plan into sub-issues',
  caption:
    'Split a multi-step plan into one tracker issue per step: independent steps start in parallel, a step that depends on another waits for it.',
  targetGuide: GUIDE,
  targetSection: 'Split into sub-issues',
  scenario: splitLive.scenario,
  route: '/',
  mocks: (api) => {
    splitLive.install(api);
    installIssueData(api, {});
    installPlans(api, splitPlans, {
      onSplit: (id, answers) => {
        splitLive.update((s) => ({ ...s, issues: [...s.issues, ...children()] }));
        return searchSplit(answers);
      },
    });
  },
  ready: (p) => expect(p.getByRole('button', { name: SEARCH_TITLE })).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say('DEMO-22 has a drafted plan', 'Three steps, two of them independent', {
      numbered: false,
      hold: 900,
    });
    await v.click(p.getByRole('button', { name: SEARCH_TITLE }), { after: 1200 });
    const panel = p.getByRole('dialog', { name: SEARCH_ID });
    await v.click(panel.getByRole('tab', { name: 'Plan' }), { after: 1400 });

    await v.say('Steps and what they depend on', 'Step 3 runs after 1 and 2');
    const steps = panel.getByRole('region', { name: 'Plan steps' });
    await v.highlight(steps, 2600);

    await v.say('Split into 3 sub-issues', 'One tracker issue per step');
    await v.click(panel.getByRole('button', { name: 'Split into 3 sub-issues' }), { after: 900 });
    await v.click(panel.getByRole('button', { name: 'Yes, create 3 issues' }), { after: 400 });
    const made = panel.getByTestId('plan-children');
    await expect(made).toBeVisible();
    await v.say('The sub-issues', 'Each has its step, the files and the whole plan');
    await v.highlight(made, 2600);
    v.poster();

    await v.say('Back on the board', 'Independent steps start in parallel');
    await v.click(panel.getByRole('button', { name: 'Close' }).first(), { after: 800 });
    // The next tick dispatches the two independent sub-issues.
    splitLive.update((s) => ({
      ...s,
      issues: s.issues.map((i) =>
        i.identifier === SEARCH_CHILDREN[0] || i.identifier === SEARCH_CHILDREN[1]
          ? { ...i, state: 'In Progress', orchestratorState: 'running' }
          : i,
      ),
    }));
    splitLive.snapshot({
      running: [
        ...runningRows(),
        ...SEARCH_CHILDREN.slice(0, 2).map((identifier, i) =>
          makeRunningRow({
            identifier,
            state: 'In Progress',
            backend: i === 0 ? 'claude' : 'codex',
            sessionId: `sess-${identifier.toLowerCase()}`,
            lastEvent: 'tool_use:Read',
            lastEventAt: ago(0),
            startedAt: ago(0),
            elapsedMs: 3_000,
            turnCount: 1,
            tokens: 2_400,
          }),
        ),
      ],
    });
    const blocked = p
      .getByRole('button', { name: CHILD_TITLES[2] })
      .locator('xpath=ancestor::*[.//*[@data-testid="issue-card-blocked-badge"]][1]');
    await expect(blocked).toBeVisible({ timeout: 8_000 });
    await v.hold(1200);
    await v.say('A dependent step waits', 'DEMO-33 is blocked by DEMO-32 until it lands');
    await v.highlight(blocked, 2800);
    await v.hold(800);
  },
});

// --- 3. Review the change ----------------------------------------------------

const ROUNDING_PR = 'https://github.com/acme/shop/pull/41';
const TAX = 'src/cart/tax.ts';
const TAX_TEST = 'src/cart/tax.test.ts';
const RECEIPT = 'src/email/receipt.tsx';
const DISCOUNT = 'src/cart/discount.ts';
const REVIEW_FILES = [
  { path: TAX, status: 'modified', additions: 14, deletions: 9 },
  { path: TAX_TEST, status: 'modified', additions: 32, deletions: 0 },
  { path: DISCOUNT, status: 'modified', additions: 3, deletions: 2 },
  { path: RECEIPT, status: 'modified', additions: 4, deletions: 4 },
];
const REVIEW_PATCHES: Record<string, string> = {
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

function evidenceReport() {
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

const reviewLive = new Live({
  snapshot: studioSnapshot({ capabilities: CAPS }),
  issues: issues({
    [ROUNDING_ID]: {
      branchName: 'itervox/demo-7',
      review: {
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
      },
    },
  }),
  logs: {},
});
const reviewPlans = new PlanStore({ [ROUNDING_ID]: roundingPlan() });

defineGuideVideo('plan-and-review', {
  slug: 'review-the-change',
  title: 'Review the change against the plan',
  caption:
    'The companion’s Review mode: each plan step done or not, files the plan did not mention, the change map, and a file’s diff with its findings and the evidence.',
  targetGuide: GUIDE,
  targetSection: 'Review',
  scenario: reviewLive.scenario,
  route: `/companion/${ROUNDING_ID}`,
  mocks: (api) => {
    reviewLive.install(api);
    installPlans(api, reviewPlans);
    installIssueData(api, {
      [ROUNDING_ID]: {
        diff: () => ({ files: REVIEW_FILES, patches: REVIEW_PATCHES, prUrl: ROUNDING_PR }),
        lanes: () => ({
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
        }),
        evidence: evidenceReport,
      },
    });
  },
  ready: (p) => expect(p.getByTestId('review-mode')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say(
      'DEMO-7 is in review',
      'The companion follows the issue: Review once there is a diff',
      {
        numbered: false,
        hold: 1200,
      },
    );
    await v.say(
      'Plan vs. diff',
      'Each step done, partly done or not done; unplanned files flagged',
    );
    const vs = p.getByRole('region', { name: 'Plan vs. diff' });
    await v.zoom(vs, { max: 1.6 });
    await v.hold(3200);
    await v.unzoom();

    await v.say('The change map', 'Files by package, lines to scale, the step each belongs to');
    const map = p.getByRole('region', { name: 'Change map' });
    await v.zoom(map, { max: 1.5 });
    await v.hold(3000);
    await v.unzoom();

    await v.say('Open a file’s diff', 'with the reviewers’ findings on it');
    await v.click(p.getByTestId(`change-row-${TAX}`).getByRole('button'), { after: 1500 });
    v.poster();
    await v.hold(1800);
    await v.click(p.getByTestId(`change-row-${DISCOUNT}`).getByRole('button'), { after: 1500 });
    await v.highlight(p.getByRole('region', { name: 'Findings' }), 2000);

    await v.say('The evidence', 'What ran, what was checked, the pull request');
    const ev = p.getByRole('region', { name: 'Evidence' });
    await v.reveal(ev);
    await v.hold(2800);
  },
});
