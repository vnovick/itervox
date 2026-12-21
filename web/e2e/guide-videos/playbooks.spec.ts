// Video for site/src/content/docs/guides/playbooks.mdx: a bug report gets
// the bug-fix playbook from its title, the operator pins it, the run starts
// with it, logs its decisions, and a steering chip nudges it.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, json, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, runContext } from './fixtures/issue';
import {
  PLAYBOOK_ID as ID,
  PLAYBOOK_TITLE as TITLE,
  installPlaybookData,
} from './fixtures/playbooks';
import { makeIssue, makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const BASE = {
  identifier: ID,
  title: TITLE,
  labels: ['checkout'],
  url: 'https://example.com/acme/shop/issues/21',
  description:
    'Opening checkout with an empty cart crashes the page: a blank screen and a TypeError in the console.',
};

const live = new Live({
  snapshot: studioSnapshot({ maxConcurrentAgents: 3 }),
  issues: [
    makeIssue({ ...BASE, state: 'Todo', playbook: 'bug-fix', playbookSource: 'keyword' }),
    ...ISSUES,
  ],
  logs: {},
});

let stage = 0; // 0 idle, 1 running, 2 decided more, 3 steered
const STEPS = [
  '',
  'Reproducing: a failing test for checkout with an empty cart.',
  'Fixing the division by the item count in tax.ts.',
  'Running the checkout tests with the fix.',
];

function context() {
  if (stage === 0) return runContext(ID, null);
  return runContext(
    ID,
    {
      profile: 'coder',
      playbook: 'bug-fix',
      currentStep: STEPS[stage],
      lastToolCall: {
        name: stage === 1 ? 'Edit' : 'Bash',
        target: stage === 1 ? 'src/checkout/tax.test.ts' : 'pnpm test checkout',
        at: new Date().toISOString(),
      },
      toolCalls: 3 + stage * 4,
      turnCount: stage,
      totalTokens: 9_000 + stage * 8_000,
      steers:
        stage >= 3
          ? [{ text: 'Prove it works', at: new Date().toISOString(), delivery: 'delivered' }]
          : [],
    },
    stage >= 2
      ? [
          { path: 'src/checkout/tax.ts', status: 'M', additions: 6, deletions: 2 },
          { path: 'src/checkout/tax.test.ts', status: 'M', additions: 19, deletions: 0 },
        ]
      : [],
  );
}

function pinned() {
  live.update((s) => ({
    ...s,
    issues: s.issues.map((i) =>
      i.identifier === ID
        ? { ...i, playbook: 'bug-fix', playbookSource: 'override', playbookOverride: 'bug-fix' }
        : i,
    ),
  }));
}

function started() {
  stage = 1;
  live.update((s) => ({
    ...s,
    issues: s.issues.map((i) =>
      i.identifier === ID
        ? makeRunningIssue({
            ...BASE,
            state: 'In Progress',
            agentProfile: 'coder',
            agentBackend: 'claude',
            playbook: 'bug-fix',
            playbookSource: 'override',
            playbookOverride: 'bug-fix',
          })
        : i,
    ),
  }));
  live.snapshot({
    running: [
      makeRunningRow({
        identifier: ID,
        state: 'In Progress',
        backend: 'claude',
        sessionId: 'sess-demo-21',
        lastEvent: 'tool_use:Edit',
        lastEventAt: ago(0.05),
        startedAt: ago(0.1),
        elapsedMs: 4_000,
      }),
      ...runningRows(),
    ],
  });
}

defineGuideVideo('playbooks', {
  slug: 'run-a-playbook-on-an-issue',
  title: 'Run a playbook on an issue',
  caption:
    'The bug-fix playbook is chosen from the issue’s title, pinned in the issue detail, and the run that starts with it logs its decisions and takes a steering chip.',
  targetGuide: 'site/src/content/docs/guides/playbooks.mdx',
  targetSection: 'Pick a playbook for an issue',
  readme: false,
  scenario: live.scenario,
  route: `/?issue=${ID}`,
  mocks: (api) => {
    live.install(api);
    installPlaybookData(api, () => (stage === 0 ? 0 : stage === 1 ? 1 : 3));
    api.override(new RegExp(`/api/v1/issues/${ID}/playbook$`), async (route: Route) => {
      pinned();
      await route.fulfill(json({ ok: true }));
    });
    api.override(/\/api\/v1\/sessions\/[^/]+\/message$/, async (route: Route) => {
      stage = 3;
      await route.fulfill(json({ ok: true, delivery: 'delivered' }));
    });
    installIssueData(api, { [ID]: { context } });
  },
  ready: (p) =>
    expect(p.getByTestId('issue-playbook-summary')).toHaveText(/from the title and description/),
  play: async (v) => {
    const p = v.page;
    const panel = p.getByRole('dialog');
    await v.say(
      'A playbook tells the run how to approach its kind of work',
      'bug-fix: reproduce first, fix the root cause, prove it',
      {
        numbered: false,
        hold: 1400,
      },
    );

    await v.say('Itervox picked one from the title', '“crashes” is a bug-fix keyword');
    const picker = p.getByTestId('issue-playbook');
    await v.reveal(picker);
    await v.highlight(p.getByTestId('issue-playbook-summary'), 1800);

    await v.say('Pin it for this issue', 'Or pick another, or None');
    await v.select(picker.getByRole('combobox', { name: 'Playbook' }), 'bug-fix', { after: 1200 });

    await v.say('The run starts with the playbook in its prompt');
    started();
    await expect(panel.getByTestId('issue-now-panel')).toBeVisible();
    await v.scrollTo(panel.getByTestId('issue-now-panel'), { block: 'start', after: 1400 });

    await v.say('It logs each decision and why', 'The Decisions timeline, per run');
    stage = 2;
    const decisions = panel.getByTestId('decisions-timeline');
    await v.reveal(decisions);
    await expect(decisions.getByText('Keep the fix in tax.ts only')).toBeVisible({
      timeout: 8_000,
    });
    v.poster();
    await v.highlight(decisions, 2000);

    await v.say('Steer it with one click', 'Prove it works: run the tests and show the output');
    const chip = panel
      .getByRole('group', { name: 'Steering phrases' })
      .getByRole('button', { name: 'Prove it works' });
    await v.reveal(chip);
    await v.click(chip, { after: 1800 });
  },
});
