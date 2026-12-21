// Video for site/src/content/docs/guides/automations.mdx: create a cron
// automation in the dashboard (profile, schedule, instructions, a state
// filter), save it, and watch it fire.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, json, runningRows, studioSnapshot } from './fixtures/studio';
import { makeAutomation, makeHistoryRow, makeRunningRow } from '../../src/test/fixtures/snapshots';
import { makeIssue } from '../../src/test/fixtures/issues';

const existing = [
  makeAutomation({
    id: 'answer-questions',
    profile: 'input-responder',
    trigger: { type: 'input_required' },
    instructions: 'Answer narrow, low-risk questions so the run can go on.',
    filter: { matchMode: 'all', states: [] },
    policy: { autoResume: true },
  }),
  makeAutomation({
    id: 'review-on-pr',
    profile: 'reviewer',
    trigger: { type: 'pr_opened' },
    instructions: 'Review the pull request and leave comments.',
    filter: { matchMode: 'all', states: [] },
  }),
];

const created = makeAutomation({
  id: 'qa-sweep',
  profile: 'qa',
  trigger: { type: 'cron', cron: '0 */2 * * 1-5' },
  instructions: 'Run the QA routine for this issue.',
  filter: { matchMode: 'all', states: ['Ready for QA'], limit: 5 },
});

const issues = [
  ...ISSUES,
  makeIssue({
    identifier: 'DEMO-11',
    title: 'Remember the last used shipping address',
    state: 'Ready for QA',
    labels: ['checkout'],
    url: 'https://example.com/acme/shop/issues/11',
  }),
];

const live = new Live({
  snapshot: studioSnapshot({ automations: existing }),
  issues,
  logs: {},
});

defineGuideVideo('automations', {
  slug: 'create-an-automation',
  title: 'Create an automation',
  caption:
    'Add a cron automation that runs the qa profile on issues in Ready for QA, save it, and watch it fire.',
  targetGuide: 'site/src/content/docs/guides/automations.mdx',
  targetSection: 'Add an automation',
  readme: true,
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    live.restart();
    live.install(api);
    api.override(/\/api\/v1\/settings\/automations$/, (route: Route) => {
      live.snapshot({ automations: [...existing, created] });
      return route.fulfill(json({ ok: true }));
    });
  },
  ready: (p) => expect(p.getByText('Running Sessions')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say(
      'Automations run an agent profile for you',
      'On a schedule, or when something happens',
      {
        numbered: false,
        hold: 1400,
      },
    );
    await v.click(p.getByRole('link', { name: 'Automations' }), { after: 900 });
    await v.say('Your rules, and templates to start from', '', { numbered: false, hold: 1600 });

    await v.say('Add an automation');
    await v.click(p.getByRole('button', { name: 'Add Automation' }), { after: 900 });
    const dialog = p.getByRole('dialog');
    const id = dialog.locator('#automation-id-input');
    await v.click(id, { after: 200 });
    await p.keyboard.press('ControlOrMeta+A');
    await v.type(id, 'qa-sweep', { click: false });

    await v.say(
      'Pick the profile that does the work',
      'qa: checks a change and comments a pass/fail report',
    );
    await v.select(dialog.locator('#automation-profile-select'), 'qa');

    await v.say('Set the schedule', 'Cron trigger: every 2 hours on weekdays');
    const hour = dialog.getByLabel('Hour', { exact: true });
    await v.click(hour, { after: 200 });
    await p.keyboard.press('ControlOrMeta+A');
    await v.type(hour, '*/2', { click: false, delay: 120, after: 300 });
    await v.highlight(dialog.getByText(/past every 2nd hour|every 2 hours/i).first(), 1800);

    await v.say(
      'Write the instructions',
      'Start from a template; they are layered on the profile prompt',
    );
    await v.click(dialog.getByRole('button', { name: /QA validation/ }), { after: 1600 });

    await v.say(
      'Narrow it to the issues it should touch',
      'Only issues in Ready for QA, at most 5 per run',
    );
    await v.click(dialog.getByRole('button', { name: 'Ready for QA', exact: true }), {
      after: 500,
    });
    await v.type(dialog.locator('#automation-filter-limit'), '5', { after: 900 });

    await v.say('Save it', 'Written to WORKFLOW.md; no restart needed', { top: true });
    await v.click(dialog.getByRole('button', { name: 'Create Automation' }), { after: 400 });
    const row = p.locator('[data-automation-row="qa-sweep"]');
    await expect(row).toBeVisible();
    await v.hold(400);
    await v.highlight(row, 2200);
    v.poster();

    // The next tick: the rule fires on the issue waiting in Ready for QA.
    live.snapshot({
      running: [
        ...runningRows(),
        makeRunningRow({
          identifier: 'DEMO-11',
          state: 'Ready for QA',
          backend: 'codex',
          sessionId: 'sess-demo-11-qa',
          kind: 'worker',
          automationId: 'qa-sweep',
          triggerType: 'cron',
          lastEvent: 'tool_use:Bash',
          lastEventAt: ago(0.1),
          startedAt: ago(0.3),
          elapsedMs: 20_000,
          turnCount: 1,
          tokens: 5_400,
        }),
      ],
      history: [
        ...(live.scenario.snapshot.history ?? []),
        makeHistoryRow({
          identifier: 'DEMO-9',
          title: 'Show stock levels on the product page',
          automationId: 'qa-sweep',
          triggerType: 'cron',
          status: 'succeeded',
          backend: 'codex',
          sessionId: 'sess-demo-9-qa',
          startedAt: ago(3),
          finishedAt: ago(1),
          elapsedMs: 2 * 60_000,
        }),
      ],
    });
    await v.say('It fires on the next matching tick', 'Activity shows every run of each rule');
    await v.click(p.getByRole('tab', { name: 'Activity' }), { after: 2600 });
    await v.click(p.getByRole('link', { name: 'Dashboard' }), { after: 600 });
    const run = v.session('DEMO-11');
    await v.reveal(v.crew ? v.sessions() : run);
    await v.say('The run shows up with the rest of your agents', 'DEMO-11 is in Ready for QA', {
      numbered: false,
      top: true,
    });
    if (v.crew) {
      // No zoom on the Floor: scaling the page makes its canvas re-measure.
      await v.highlight(v.sessions(), 3200);
    } else {
      await v.zoom(run, { max: 1.6 });
      await v.hold(2600);
    }
  },
});
