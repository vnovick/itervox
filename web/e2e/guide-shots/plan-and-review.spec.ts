// Shots for site/src/content/docs/guides/plan-and-review.mdx: an issue's
// Plan tab, the plan's parts in the companion (flow, open questions, Done
// means), the companion's header, a split plan's sub-issues, and Review
// mode's plan vs. diff and change map.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import {
  RECEIPT_ID,
  ROUNDING_ID,
  SEARCH_ID,
  planMocks as mocks,
  planScenario as scenario,
} from './fixtures/plan-and-review';

const dialog = (p: Page, id: string) => p.getByRole('dialog', { name: id });
const region = (name: string | RegExp) => (p: Page) => p.getByRole('region', { name });
const drafted = (p: Page) => expect(p.getByTestId('plan-step-s1')).toBeVisible();
const companion = `/companion/${RECEIPT_ID}`;
const review = `/companion/${ROUNDING_ID}`;

async function planTab(p: Page, id: string) {
  await dialog(p, id).getByRole('tab', { name: 'Plan' }).click();
  await expect(dialog(p, id).getByTestId('plan-view')).toBeVisible();
}

defineGuideShots('plan-and-review', [
  {
    slug: '01-plan-tab',
    scenario,
    mocks,
    route: `/?issue=${RECEIPT_ID}`,
    viewport: { width: 1440, height: 1100 },
    ready: async (p) => {
      await planTab(p, RECEIPT_ID);
      await drafted(p);
      await expect(p.getByTestId('plan-flow')).toBeVisible();
    },
    crop: (p) => dialog(p, RECEIPT_ID),
    pad: 0,
  },
  {
    slug: '02-flow',
    scenario,
    mocks,
    route: companion,
    ready: (p) => expect(p.getByTestId('plan-flow')).toBeVisible(),
    crop: region('How the flow changes'),
  },
  {
    slug: '03-open-questions',
    scenario,
    mocks,
    route: companion,
    ready: drafted,
    crop: region(/^Open questions/),
  },
  {
    slug: '04-done-means',
    scenario,
    mocks,
    route: companion,
    ready: drafted,
    crop: region('Done means'),
  },
  {
    slug: '05-companion-header',
    scenario,
    mocks,
    route: companion,
    viewport: { width: 900, height: 600 },
    ready: drafted,
    crop: (p) => p.getByTestId('companion').locator('header'),
  },
  {
    slug: '06-split-sub-issues',
    scenario,
    mocks,
    route: `/companion/${SEARCH_ID}`,
    ready: (p) => expect(p.getByTestId('plan-children')).toBeVisible(),
    crop: (p) => p.getByTestId('plan-view'),
  },
  {
    slug: '07-plan-vs-diff',
    scenario,
    mocks,
    route: review,
    // Narrow, so the step pills wrap and stay readable.
    viewport: { width: 720, height: 900 },
    ready: (p) => expect(p.getByTestId('review-mode')).toBeVisible(),
    crop: region('Plan vs. diff'),
  },
  {
    slug: '08-change-map',
    scenario,
    mocks,
    route: review,
    ready: (p) => expect(p.getByTestId('review-mode')).toBeVisible(),
    crop: region('Change map'),
  },
]);
