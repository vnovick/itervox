// Shots for site/src/content/docs/guides/status-history.mdx: the issue
// detail's status-change timeline (automation, worker and tracker rows).

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { depsMocks as mocks, depsScenario } from './fixtures/deps';

const ID = 'DEMO-32';
const timeline = (p: Page) =>
  p
    .getByRole('dialog', { name: ID })
    .getByRole('heading', { name: 'Status changes' })
    .locator('xpath=ancestor::section[1]');

defineGuideShots('status-history', [
  {
    slug: '01-status-changes',
    scenario: depsScenario('Done'),
    mocks,
    route: `/?issue=${ID}`,
    ready: (p) => expect(timeline(p)).toBeVisible(),
    crop: timeline,
  },
  {
    slug: '02-in-the-issue-panel',
    scenario: depsScenario('Done'),
    mocks,
    route: `/?issue=${ID}`,
    ready: (p) => expect(timeline(p)).toBeVisible(),
    crop: (p) => p.getByRole('dialog', { name: ID }),
    pad: 0,
  },
]);
