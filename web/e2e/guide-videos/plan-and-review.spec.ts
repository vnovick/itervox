// Videos for site/src/content/docs/guides/plan-and-review.mdx: the plan &
// review companion. Draft a plan for an issue and approve it; split a
// multi-step plan into sub-issues; review the finished change against the
// plan (plan vs. diff, the change map, a file's diff and the evidence).

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, runContext } from './fixtures/issue';
import { DISCOUNT, TAX, installRoundingReview, roundingReview } from './fixtures/review';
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
  targetSection: 'Draft and approve a plan',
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

const reviewLive = new Live({
  snapshot: studioSnapshot({ capabilities: CAPS }),
  issues: issues({
    [ROUNDING_ID]: {
      branchName: 'itervox/demo-7',
      review: roundingReview(),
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
    installRoundingReview(api);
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
