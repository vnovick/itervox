// Video for site/src/content/docs/guides/command-palette.mdx: open the
// palette, find an issue by a fuzzy query and open it, then run an action
// (Pause dispatch) from the keyboard.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { installPause, pauseLive } from './fixtures/pause';

const live = pauseLive();

defineGuideVideo('command-palette', {
  slug: 'search-and-run',
  title: 'Search and run from the command palette',
  caption:
    'Open the palette, find an issue with a fuzzy query, then pause dispatch from the keyboard.',
  targetGuide: 'site/src/content/docs/guides/command-palette.mdx',
  targetSection: 'Search and open anything',
  readme: false,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => installPause(api, live),
  ready: (p) => expect(p.getByText('Running Sessions')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const palette = p.getByRole('dialog', { name: 'Command palette' });
    const box = palette.getByRole('combobox', { name: 'Search commands and issues' });

    await v.say('Press Ctrl/Cmd+K on any page', 'or click Commands in the top bar');
    await v.click(p.getByRole('button', { name: /^Commands/ }), { after: 1400 });

    await v.say('Type a few letters', 'd17 finds DEMO-17: the letters match in order');
    await v.type(box, 'd17', { delay: 160 });
    await expect(palette.getByRole('option', { name: /DEMO-17/ }).first()).toBeVisible();
    await v.hold(1400);

    await v.say('Return opens it');
    await p.keyboard.press('Enter');
    await expect(p.getByRole('dialog', { name: 'DEMO-17' })).toBeVisible();
    await v.hold(2200);
    await p.keyboard.press('Escape');
    await v.hold(600);

    await v.say('> searches actions', 'Pause dispatch, the theme, the running issues');
    await p.keyboard.press('ControlOrMeta+k');
    await expect(box).toBeFocused();
    await v.type(box, '>pause', { delay: 140 });
    await expect(
      palette.getByRole('option', { name: 'Pause dispatch', exact: true }),
    ).toBeVisible();
    await v.hold(1200);

    await v.say('Run it', 'Pause dispatch asks first, like the button');
    await v.click(palette.getByRole('option', { name: 'Pause dispatch', exact: true }), {
      after: 1400,
    });
    await expect(palette.getByText(/Pause all dispatch\?/)).toBeVisible();
    await v.click(palette.getByRole('button', { name: 'Pause dispatch' }), { after: 900 });
    const chip = p.getByText('Dispatch paused', { exact: false }).first();
    await expect(chip).toBeVisible();
    await v.highlight(chip, 1800);
    v.poster();
    await v.hold(1500);
  },
});
