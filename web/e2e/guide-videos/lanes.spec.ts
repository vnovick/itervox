// Video for site/src/content/docs/guides/now-and-changes.mdx (Lanes view) and
// lanes.mdx: an agent asked to fix a red build pushes a CI change that hides
// a failure. The push is held as a Pipeline change in Needs you; the Lanes
// view shows each file's lane (Auto, Second opinion, Human) and the finding
// with its file and line. The operator rejects the push.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, json, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, patch, runContext } from './fixtures/issue';
import { makeInputRequiredRow, makeRunningRow } from '../../src/test/fixtures/snapshots';
import { makeRunningIssue } from '../../src/test/fixtures/issues';
import type { StateSnapshot } from '../../src/types/schemas';

const ID = 'DEMO-23';
const TITLE = 'Fix the failing cart total test';
const CI = '.github/workflows/ci.yml';
const LOCK = 'pnpm-lock.yaml';
const CODE = 'src/cart/total.ts';
const TEST = 'src/cart/total.test.ts';

const ciFinding = {
  kind: 'finding',
  path: CI,
  line: 24,
  rule: 'ci_continue_on_error',
  message: 'failure ignored in a CI workflow',
  text: 'continue-on-error: true',
};
const skipFinding = {
  kind: 'finding',
  path: TEST,
  line: 31,
  rule: 'js_skip',
  message: 'test skip added (it.skip)',
  text: "it.skip('rounds the total after the discount', () => {",
};
const reasons = [
  ciFinding,
  skipFinding,
  { kind: 'lane_rule', path: CI, lane: 'human', rule: '.github/**' },
  { kind: 'lane_rule', path: LOCK, lane: 'second_opinion', rule: '**/pnpm-lock.yaml' },
];

const FILES = [
  { path: CI, status: 'modified', additions: 1, deletions: 0 },
  { path: LOCK, status: 'modified', additions: 6, deletions: 4 },
  { path: CODE, status: 'modified', additions: 3, deletions: 1 },
  { path: TEST, status: 'modified', additions: 1, deletions: 1 },
];

const LANES = {
  identifier: ID,
  base: 'origin/main',
  mergeBase: '7c41e09a2d5b',
  enforced: true,
  lane: 'human',
  approvalPending: true,
  textAllowed: true,
  files: [
    { ...FILES[0], lane: 'human', rule: '.github/**', findings: [ciFinding] },
    { ...FILES[1], lane: 'second_opinion', rule: '**/pnpm-lock.yaml', findings: [] },
    { ...FILES[2], lane: 'auto', findings: [] },
    { ...FILES[3], lane: 'auto', findings: [skipFinding] },
  ],
  reasons,
  reasonsTotal: reasons.length,
};

const PATCHES: Record<string, string> = {
  [CI]: patch(CI, '@@ -21,6 +21,7 @@ jobs:', [
    '       - run: pnpm install --frozen-lockfile',
    '       - run: pnpm lint',
    '       - run: pnpm test',
    '+        continue-on-error: true',
    '       - run: pnpm build',
  ]),
  [TEST]: patch(TEST, "@@ -28,7 +28,7 @@ describe('cartTotal', () => {", [
    "   it('adds tax to the subtotal', () => {",
    '     expect(cartTotal([item(10)], 0.2)).toBe(12);',
    '   });',
    "-  it('rounds the total after the discount', () => {",
    "+  it.skip('rounds the total after the discount', () => {",
    '     expect(cartTotal([item(9.99)], 0.2, 0.1)).toBe(10.79);',
    '   });',
  ]),
  [CODE]: patch(CODE, '@@ -14,7 +14,9 @@ export function cartTotal(', [
    '   const subtotal = items.reduce((sum, i) => sum + i.price * i.qty, 0);',
    '-  return subtotal * (1 + tax) * (1 - discount);',
    '+  const discounted = subtotal * (1 - discount);',
    '+  const total = discounted * (1 + tax);',
    '+  return Math.round(total * 100) / 100;',
    ' }',
  ]),
  [LOCK]: patch(LOCK, '@@ -1402,10 +1402,12 @@', [
    '   /decimal.js-light@2.5.1:',
    '-    resolution: {integrity: sha512-AAAA}',
    '+    resolution: {integrity: sha512-BBBB}',
    '     dev: false',
  ]),
};

const HELD = `Pipeline change: the agent wants to push changes to ${CI} (git push origin refs/heads/itervox/demo-23)`;
let held = true;

function blocked(): Partial<StateSnapshot> {
  if (!held) {
    return {
      needsYou: [],
      inputRequired: [],
      running: [
        makeRunningRow({
          identifier: ID,
          state: 'In Progress',
          backend: 'claude',
          sessionId: 'sess-demo-23',
          lastEvent: 'tool_use:Edit',
          lastEventAt: ago(0.05),
          startedAt: ago(9),
          elapsedMs: 9 * 60_000,
          turnCount: 4,
          tokens: 52_700,
        }),
        ...runningRows(),
      ],
    };
  }
  return {
    needsYou: [
      {
        kind: 'pipeline-change',
        identifier: ID,
        title: TITLE,
        sessionId: 'sess-demo-23',
        summary: `Push changes ${CI}`,
        waitingSince: ago(3),
      },
    ] as StateSnapshot['needsYou'],
    inputRequired: [
      makeInputRequiredRow({
        identifier: ID,
        sessionId: 'sess-demo-23',
        context: HELD,
        backend: 'claude',
        profile: 'coder',
        queuedAt: ago(3),
        guardrailApproval: true,
        guardrailLanePaths: [CI],
        guardrailLanePathsTotal: 1,
        guardrailLaneReasons: reasons.slice(0, 2),
        guardrailLaneReasonsTotal: 2,
      }),
    ],
  };
}

const issue = makeRunningIssue({
  identifier: ID,
  title: TITLE,
  state: 'In Progress',
  agentProfile: 'coder',
  agentBackend: 'claude',
  branchName: 'itervox/demo-23',
  labels: ['bug'],
  url: 'https://example.com/acme/shop/issues/23',
  description: 'CI is red on main: the cart total test fails after the discount change.',
});

const live = new Live({
  snapshot: studioSnapshot({
    inlineInput: false,
    capabilities: ['run_context', 'issue_evidence'],
    running: runningRows(),
    ...blocked(),
  } as never),
  issues: [issue, ...ISSUES],
  logs: {},
});

function context() {
  return runContext(
    ID,
    held
      ? {
          currentStep: 'Pushing the branch; the push changes the CI workflow.',
          lastToolCall: { name: 'Bash', target: 'git push origin itervox/demo-23', at: ago(2) },
          pendingInput: HELD,
          pendingApproval: true,
          toolCalls: 18,
          turnCount: 3,
        }
      : {
          currentStep:
            'The push was rejected: fixing the rounding in total.ts and un-skipping the test.',
          lastToolCall: { name: 'Edit', target: TEST, at: ago(0.1) },
          toolCalls: 21,
          turnCount: 4,
          steers: [
            {
              text: 'Rejected: fix the code, not the pipeline. Keep the test running.',
              at: ago(0.2),
              delivery: 'delivered',
            },
          ],
        },
    FILES.map((f) => ({ ...f, status: 'M' })),
  );
}

defineGuideVideo('lanes', {
  slug: 'held-push-lanes-view',
  title: 'A held push in the Lanes view',
  caption:
    'A push that changes CI is held for a person; the Lanes view shows each file’s lane and the finding, with file and line, that put it there.',
  targetGuide: 'site/src/content/docs/guides/now-and-changes.mdx',
  targetSection: 'Lanes view',
  readme: true,
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    held = true;
    live.restart();
    live.install(api);
    installIssueData(api, {
      [ID]: { context, diff: () => ({ files: FILES, patches: PATCHES }), lanes: () => LANES },
    });
    api.override(/\/api\/v1\/issues\/[^/]+\/provide-input$/, async (route: Route) => {
      await route.fulfill(json({ ok: true }));
      setTimeout(() => {
        held = false;
        live.snapshot(blocked());
      }, 900);
    });
  },
  ready: (p) => expect(p.getByTestId('needs-you-lane')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const item = p.getByTestId(`needs-you-item-${ID}`);
    await v.say(
      'A push is held: it changes how CI checks the work',
      'Needs you → Pipeline change',
      {
        numbered: false,
      },
    );
    await v.zoom(item, { max: 1.6 });
    await v.hold(3200);
    await v.unzoom();

    await v.say('Open the Lanes view to see why');
    await v.click(item.getByRole('button', { name: 'Open the Lanes view' }), { after: 1800 });
    const view = p.getByTestId('lanes-view');
    await expect(view).toBeVisible();
    await v.hold(600);
    v.poster();

    await v.say(
      'Every changed file sits in a lane',
      'Auto · Second opinion · Human, with the rule that put it there',
    );
    await v.hold(3400);
    await v.say(
      'The finding names the file and line',
      `${CI}:24 — continue-on-error hides a failing test step`,
    );
    const node = (path: string) => view.locator('.react-flow__node').filter({ hasText: path });
    // No zoom here: scaling the panel makes the diagram re-measure itself.
    await v.highlight(node(CI), 2400);
    await v.highlight(view.getByText('failure ignored in a CI workflow').first(), 2000);
    await v.say(
      'The lockfile gets a second opinion',
      'Merging waits for an approving review from another backend',
    );
    await v.highlight(node(LOCK), 2800);

    await v.say('Click a file to see its diff');
    await v.click(view.getByText(CI).first(), { after: 2800 });

    await v.say('Reject the push', 'The agent fixes the code instead', { top: true });
    await v.click(p.getByRole('button', { name: 'Close' }).first(), { after: 900 });
    await v.click(p.getByRole('button', { name: `Reject ${ID}` }), { after: 400 });
    await expect(p.getByTestId('needs-you-lane')).toBeHidden();
    const row = v.session(ID);
    await v.reveal(v.crew ? v.sessions() : row);
    await v.say('Rejected: the agent goes back to the code', 'The CI config stays as it is', {
      numbered: false,
      top: true,
    });
    await v.highlight(v.crew ? v.sessions() : row, 2800);
  },
});
