// Video for site/src/content/docs/guides/pause-and-feed.mdx: pause all
// dispatch from the status strip, see the running agents carry on, then
// resume.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { installPause, pauseLive } from './fixtures/pause';

const live = pauseLive();

defineGuideVideo('pause-and-feed', {
  slug: 'pause-and-resume',
  title: 'Pause and resume all dispatch',
  caption:
    'Pause dispatch from the status strip: running agents carry on, nothing new starts, then resume.',
  targetGuide: 'site/src/content/docs/guides/pause-and-feed.mdx',
  targetSection: 'Pause all dispatch',
  readme: false,
  scenario: live.scenario,
  route: '/?view=list',
  mocks: (api) => installPause(api, live),
  ready: (p) => expect(p.getByTestId('dispatch-pause-toggle')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const toggle = p.getByTestId('dispatch-pause-toggle');

    await v.say('Stop new work without stopping the daemon', 'a deploy freeze, a broken main', {
      numbered: false,
      hold: 1400,
    });
    await v.say('Pause dispatch', 'on the status strip');
    await v.click(toggle, { after: 1000 });
    const confirm = p.getByRole('dialog', { name: /Pause all dispatch/ });
    await expect(confirm).toBeVisible();
    await v.hold(1800);
    await v.click(confirm.getByRole('button', { name: 'Pause dispatch' }), { after: 800 });

    await v.say('The strip says it is paused', 'and the button now resumes');
    const chip = p.getByText('Dispatch paused', { exact: true }).first();
    await expect(chip).toBeVisible();
    await v.highlight(chip, 1800);
    v.poster();

    await v.say('Running agents carry on', 'nothing new starts until you resume');
    await v.highlight(p.getByText('Add a discount code field to checkout').first(), 1600);
    await v.highlight(p.getByText('Paginate the orders list').first(), 1600);

    await v.say('Resume dispatch', 'waiting work starts as slots allow');
    await v.click(p.getByRole('button', { name: 'Resume dispatch' }), { after: 1000 });
    const resume = p.getByRole('dialog', { name: /Resume dispatch/ });
    await expect(resume).toBeVisible();
    await v.click(resume.getByRole('button', { name: /Resume/ }).last(), { after: 900 });
    await expect(p.getByRole('button', { name: 'Pause dispatch' })).toBeVisible();
    await v.highlight(toggle, 1600);
  },
});
