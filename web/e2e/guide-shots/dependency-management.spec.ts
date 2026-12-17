// Shots for site/src/content/docs/guides/dependency-management.mdx: a
// blocked issue on the board and in its detail (Blocked by, Not
// dispatchable), and the same issue running once its blocker is done.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { BLOCKED, depsMocks as mocks, depsScenario } from './fixtures/deps';

const issues = (p: Page) => p.getByRole('region', { name: 'Issues' });
defineGuideShots('dependency-management', [
  {
    slug: '01-blocked-on-the-board',
    scenario: depsScenario(),
    mocks,
    ready: (p) => expect(issues(p).getByTestId('issue-card-blocked-badge').first()).toBeVisible(),
    crop: issues,
  },
  {
    slug: '02-blocked-issue-detail',
    scenario: depsScenario(),
    mocks,
    route: `/?issue=${BLOCKED}`,
    ready: (p) =>
      expect(
        p.getByRole('dialog', { name: BLOCKED }).getByText('Blocked by', { exact: true }),
      ).toBeVisible(),
    crop: (p) => p.getByRole('dialog', { name: BLOCKED }),
    pad: 0,
  },
  {
    slug: '03-unblocked-and-running',
    scenario: depsScenario('Done'),
    mocks,
    ready: (p) => expect(issues(p).getByText('Serve GET /admin/orders')).toBeVisible(),
    crop: issues,
  },
]);
