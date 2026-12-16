// Shots for site/src/content/docs/guides/plan-and-review.mdx: an issue held
// for a plan, the drafted plan (steps, flow, questions, Done means), the
// split into sub-issues, and the companion's Review mode.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import {
  draftMocks,
  draftScenario,
  draftingMocks,
  ISSUE,
  reviewMocks,
  reviewScenario,
  splitMocks,
} from './fixtures/plan-and-review';

const companion = `/companion/${ISSUE}`;
const planView = (p: Page) => p.getByTestId('plan-view');

async function planReady(p: Page) {
  await expect(planView(p).getByTestId('plan-step-s4')).toBeVisible();
  await expect(planView(p).getByTestId('plan-flow')).toBeVisible();
}

defineGuideShots('plan-and-review', [
  {
    slug: '01-held-for-a-plan',
    scenario: draftScenario,
    mocks: draftMocks,
    ready: async (p) => {
      await p.getByRole('region', { name: 'Issues' }).scrollIntoViewIfNeeded();
      await expect(
        p.getByTestId('why-idle-chip').filter({ hasText: 'Needs an approved plan' }),
      ).toBeVisible();
    },
    crop: (p) => p.getByRole('region', { name: 'Issues' }),
    viewport: { width: 1280, height: 900 },
  },
  {
    slug: '02-plan-tab',
    scenario: draftScenario,
    mocks: draftMocks,
    route: `/?issue=${ISSUE}`,
    ready: async (p) => {
      await p.getByRole('tab', { name: 'Plan' }).click();
      await planReady(p);
    },
    crop: (p) => p.getByRole('dialog'),
  },
  {
    slug: '03-companion-plan',
    scenario: draftScenario,
    mocks: draftMocks,
    route: `${companion}?mode=plan`,
    ready: planReady,
  },
  {
    slug: '04-flow',
    scenario: draftScenario,
    mocks: draftMocks,
    route: `${companion}?mode=plan`,
    ready: planReady,
    crop: (p) => p.getByTestId('plan-flow'),
  },
  {
    slug: '05-questions-and-approve',
    scenario: draftScenario,
    mocks: draftMocks,
    route: `${companion}?mode=plan`,
    ready: async (p) => {
      await planReady(p);
      await p
        .getByTestId('plan-question-q2')
        .getByRole('button', { name: /Every comment/ })
        .click();
      await p.getByTestId('plan-actions').scrollIntoViewIfNeeded();
    },
    crop: (p) => p.getByTestId('plan-actions').locator('xpath=..'),
  },
  {
    slug: '06-drafting',
    scenario: draftScenario,
    mocks: draftingMocks,
    route: `${companion}?mode=plan`,
    ready: (p) => expect(planView(p).getByTestId('plan-status')).toBeVisible(),
    crop: planView,
  },
  {
    slug: '07-split',
    scenario: draftScenario,
    mocks: splitMocks,
    route: `${companion}?mode=plan`,
    ready: (p) => expect(p.getByTestId('plan-children')).toBeVisible(),
    viewport: { width: 1280, height: 720 },
  },
  {
    slug: '08-review',
    scenario: reviewScenario,
    mocks: reviewMocks,
    route: `${companion}?mode=review`,
    ready: async (p) => {
      await expect(p.getByTestId('review-mode')).toBeVisible();
      await expect(p.getByTestId('plan-vs-diff-s1')).toBeVisible();
    },
  },
  {
    slug: '09-review-file',
    scenario: reviewScenario,
    mocks: reviewMocks,
    route: `${companion}?mode=review`,
    ready: async (p) => {
      await p.getByRole('button', { name: 'flush.go', exact: true }).click();
      await expect(p.getByTestId('diff-viewer')).toBeVisible();
    },
  },
]);
