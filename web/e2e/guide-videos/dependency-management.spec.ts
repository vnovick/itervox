// Video for site/src/content/docs/guides/dependency-management.mdx: DEMO-33
// is held by its blocker DEMO-32 (in review); the blocker is observed as
// done, the audit marks DEMO-33 unblocked and the next tick dispatches it.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { Live } from './fixtures/studio';
import { BLOCKED, BLOCKER, depsMocks, depsScenario } from '../guide-shots/fixtures/deps';

const live = new Live(depsScenario());
const TITLE = 'Serve GET /admin/orders?q= and wire the box to it';

defineGuideVideo('dependency-management', {
  slug: 'blocked-issue-unblocks',
  title: 'A blocked issue unblocks',
  caption:
    'DEMO-33 is not dispatched while its blocker DEMO-32 is in review; when DEMO-32 is observed as done, the audit marks DEMO-33 unblocked and the next tick starts it.',
  targetGuide: 'site/src/content/docs/guides/dependency-management.mdx',
  targetSection: 'Watch an issue wait, then start',
  readme: false,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    live.install(api);
    depsMocks(api);
  },
  ready: (p) => expect(p.getByRole('button', { name: TITLE })).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const board = p.getByRole('region', { name: 'Issues' });
    const card = () =>
      board.locator('.issue-card').filter({ has: p.getByRole('button', { name: TITLE }) });

    await v.say(
      `${BLOCKED} waits for ${BLOCKER}`,
      'A blocker that is not done keeps it from dispatch',
      {
        numbered: false,
        hold: 400,
      },
    );
    await v.reveal(board);
    await v.highlight(card(), 2400);

    await v.say('Why it is not dispatched', 'The issue panel names the blocker and its state');
    await v.click(p.getByRole('button', { name: TITLE }), { after: 1000 });
    const panel = p.getByRole('dialog', { name: BLOCKED });
    const why = panel.getByText('Not dispatchable');
    await v.reveal(why);
    await v.highlight(why.locator('xpath=..'), 1800);
    await v.highlight(panel.getByText('Blocked by', { exact: true }).locator('xpath=..'), 1800);
    await v.click(panel.getByRole('button', { name: 'Close' }).first(), { after: 600 });

    await v.say('The Deps tab', 'Blocker → blocked, with each issue’s state');
    await v.reveal(board);
    await v.click(board.getByRole('button', { name: 'Deps', exact: true }), { after: 1400 });
    await expect(p.getByTestId('deps-graph-canvas')).toBeVisible();
    await v.highlight(p.getByTestId('deps-graph-canvas'), 2200);

    await v.say(`${BLOCKER} lands`, 'The tracker reports it Done; the next audit sees it');
    live.update(() => depsScenario('Done'));
    await expect(
      p.getByTestId('deps-graph-canvas').getByText('Done', { exact: true }).nth(1),
    ).toBeVisible({ timeout: 8_000 });
    await v.hold(2600);

    await v.say(
      `${BLOCKED} is unblocked and starts`,
      'Dispatched by the next tick, like any issue',
    );
    await v.click(board.getByRole('button', { name: 'Board', exact: true }), { after: 1000 });
    await expect(card().getByText('Running')).toBeVisible();
    await v.reveal(card());
    await v.highlight(card(), 2400);
    v.poster();
    await v.hold(1200);
  },
});
