// Shots for site/src/content/docs/guides/needs-you.mdx: the dashboard's
// Needs you lane with a question, a held command and a held pipeline push,
// and the reply box a question's Answer opens.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { ISSUES, Live, ago, runningRows, studioSnapshot } from '../guide-videos/fixtures/studio';
import { installIssueData } from '../guide-videos/fixtures/issue';
import { makeInputRequiredRow } from '../../src/test/fixtures/snapshots';
import type { StateSnapshot } from '../../src/types/schemas';

const QUESTION = 'Should the discount apply before or after tax?';
const APPROVAL = 'Agent wants to run: `pnpm db:migrate --env staging`';
const PIPELINE =
  'Pipeline change: the agent wants to push changes to .github/workflows/ci.yml (git push origin refs/heads/itervox/demo-9)';
const LANE_PATHS = ['.github/workflows/ci.yml'];

const needsYou = [
  {
    kind: 'question',
    identifier: 'DEMO-12',
    title: 'Add a discount code field to checkout',
    sessionId: 'sess-demo-12',
    summary: QUESTION,
    waitingSince: ago(134),
  },
  {
    kind: 'approval',
    identifier: 'DEMO-15',
    title: 'Paginate the orders list',
    sessionId: 'sess-demo-15',
    summary: APPROVAL,
    waitingSince: ago(40),
  },
  {
    kind: 'pipeline-change',
    identifier: 'DEMO-9',
    title: 'Show stock levels on the product page',
    sessionId: 'sess-demo-9',
    summary: PIPELINE,
    waitingSince: ago(8),
  },
] as StateSnapshot['needsYou'];

const inputRequired = [
  makeInputRequiredRow({
    identifier: 'DEMO-12',
    sessionId: 'sess-demo-12',
    context: QUESTION,
    backend: 'claude',
    profile: 'coder',
    queuedAt: ago(134),
  }),
  makeInputRequiredRow({
    identifier: 'DEMO-15',
    sessionId: 'sess-demo-15',
    context: APPROVAL,
    backend: 'codex',
    profile: 'coder',
    queuedAt: ago(40),
    guardrailApproval: true,
  }),
  makeInputRequiredRow({
    identifier: 'DEMO-9',
    sessionId: 'sess-demo-9',
    context: PIPELINE,
    backend: 'claude',
    profile: 'coder',
    queuedAt: ago(8),
    guardrailApproval: true,
    guardrailLanePaths: LANE_PATHS,
    guardrailLanePathsTotal: LANE_PATHS.length,
    guardrailLaneReasons: [
      {
        kind: 'finding',
        path: '.github/workflows/ci.yml',
        line: 31,
        rule: 'continue-on-error',
        message: 'turns off a failing step',
      },
    ],
    guardrailLaneReasonsTotal: 1,
  }),
];

const waiting = new Set(['DEMO-12', 'DEMO-15', 'DEMO-9']);
const live = new Live({
  snapshot: studioSnapshot({
    inlineInput: false,
    needsYou,
    inputRequired,
    running: runningRows().filter((r) => !waiting.has(r.identifier)),
  } as never),
  issues: ISSUES.map((i) =>
    waiting.has(i.identifier) ? { ...i, orchestratorState: 'input_required' as const } : i,
  ),
  logs: {},
});

const VIEW = { width: 1280, height: 900 };
const mocks = (api: Parameters<typeof installIssueData>[0]) => {
  live.install(api);
  installIssueData(api, {});
};
const lane = (p: import('@playwright/test').Page) => p.getByTestId('needs-you-lane');

defineGuideShots('needs-you', [
  {
    slug: '01-lane',
    scenario: live.scenario,
    mocks,
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await expect(lane(p)).toBeVisible();
      await expect(p.getByTestId('needs-you-item-DEMO-9')).toBeVisible();
    },
    crop: lane,
  },
  {
    slug: '02-answer',
    scenario: live.scenario,
    mocks,
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await expect(lane(p)).toBeVisible();
      await p.getByRole('button', { name: 'Answer DEMO-12' }).click();
      await p
        .getByRole('textbox', { name: /Reply to the agent/ })
        .fill('After tax. Round to the cent, and show the discount as its own line.');
    },
    crop: (p) => p.getByTestId('needs-you-item-DEMO-12'),
  },
]);
