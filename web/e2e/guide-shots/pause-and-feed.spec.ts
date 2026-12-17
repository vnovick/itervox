// Shots for site/src/content/docs/guides/pause-and-feed.mdx: the status
// strip's Pause dispatch confirm, the paused strip with Resume dispatch, and
// an idle issue that says why it is not running.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { installPause, pauseLive, setPaused } from '../guide-videos/fixtures/pause';

const running = pauseLive();
const paused = pauseLive();
setPaused(paused, true);
// As `itervox pause --reason "Deploy freeze" --for 2h` sets it.
paused.snapshot({
  dispatchPaused: {
    pausedAt: new Date().toISOString(),
    reason: 'Deploy freeze',
    until: new Date(Date.now() + 2 * 3600_000).toISOString(),
  },
});
const VIEW = { width: 1280, height: 860 };
const strip = (p: Page) => p.getByTestId('dispatch-pause-toggle').locator('..');

defineGuideShots('pause-and-feed', [
  {
    slug: '01-pause-confirm',
    scenario: running.scenario,
    mocks: (api) => installPause(api, running),
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await p.getByTestId('dispatch-pause-toggle').click();
      await expect(p.getByRole('dialog', { name: /Pause all dispatch/ })).toBeVisible();
    },
    crop: (p) => p.getByRole('dialog', { name: /Pause all dispatch/ }),
    pad: 24,
  },
  {
    slug: '02-paused',
    scenario: paused.scenario,
    mocks: (api) => installPause(api, paused),
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await expect(p.getByRole('button', { name: 'Resume dispatch' })).toBeVisible();
    },
    crop: strip,
  },
  {
    slug: '03-idle-reason',
    scenario: paused.scenario,
    mocks: (api) => installPause(api, paused),
    route: '/?view=list',
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await expect(p.getByText('Dispatch paused').nth(1)).toBeVisible();
    },
    crop: (p) => p.getByText('Email receipt after payment').first().locator('xpath=ancestor::*[self::li or self::tr or @role="row"][1]'),
    pad: 40,
  },
]);
