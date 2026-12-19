// Shots for site/src/content/docs/guides/command-palette.mdx: the actions
// (`>`), the prefix list (`?`) and a fuzzy issue match.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { installPause, pauseLive } from '../guide-videos/fixtures/pause';

const live = pauseLive();
const scenario = live.scenario;
const mocks = (api: Parameters<typeof installPause>[0]) => installPause(api, live);
const palette = (p: Page) => p.getByRole('dialog', { name: 'Command palette' });
const VIEW = { width: 1280, height: 860 };

async function search(p: Page, query: string, expectRow: RegExp) {
  await expect(p.getByText('Running Sessions')).toBeVisible();
  await p.getByRole('button', { name: /^Commands/ }).click();
  const box = palette(p).getByRole('combobox', { name: 'Search commands and issues' });
  await box.fill(query);
  await expect(palette(p).getByRole('option', { name: expectRow }).first()).toBeVisible();
}

defineGuideShots('command-palette', [
  {
    slug: '01-actions',
    scenario,
    mocks,
    viewport: VIEW,
    live: true,
    ready: (p) => search(p, '>', /Pause dispatch/),
    crop: palette,
  },
  {
    slug: '02-prefixes',
    scenario,
    mocks,
    viewport: VIEW,
    live: true,
    ready: (p) => search(p, '?', /issues/i),
    crop: palette,
  },
  {
    slug: '03-fuzzy-issue',
    scenario,
    mocks,
    viewport: VIEW,
    live: true,
    ready: (p) => search(p, 'd17', /DEMO-17/),
    crop: palette,
  },
]);
