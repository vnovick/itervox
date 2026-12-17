// Shots for site/src/content/docs/guides/local-issues.mdx: the board over
// issue files (ITX-n), New task creating a local issue, and an issue file's
// detail with its comments and the comment box.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { LOCAL_ISSUE, localMocks as mocks, localScenario as scenario } from './fixtures/trackers';

const issues = (p: Page) => p.getByRole('region', { name: 'Issues' });

defineGuideShots('local-issues', [
  {
    slug: '01-board',
    scenario,
    mocks,
    ready: (p) => expect(issues(p).getByText('Add a --json flag')).toBeVisible(),
    crop: issues,
  },
  {
    slug: '02-new-local-issue',
    scenario,
    mocks,
    viewport: { width: 1100, height: 900 },
    ready: async (p) => {
      await p
        .getByRole('button', { name: /New task/ })
        .first()
        .click();
      const form = p.getByRole('form', { name: 'New task' });
      await form.getByRole('textbox').first().fill('Colour the diff output');
      await form
        .locator('textarea')
        .first()
        .fill('Added lines green, removed lines red. Respect NO_COLOR.');
      await expect(form.getByRole('radio', { name: /Local issue/ })).toBeChecked();
    },
    crop: (p) => p.getByRole('form', { name: 'New task' }),
  },
  {
    slug: '03-issue-detail',
    scenario,
    mocks,
    route: `/?issue=${LOCAL_ISSUE}`,
    viewport: { width: 1440, height: 1200 },
    ready: async (p) => {
      const panel = p.getByRole('dialog', { name: LOCAL_ISSUE });
      await expect(panel.getByTestId('issue-comment-composer')).toBeVisible();
      await panel.getByTestId('issue-comment-composer').scrollIntoViewIfNeeded();
    },
    crop: (p) => p.getByRole('dialog', { name: LOCAL_ISSUE }),
    pad: 0,
  },
]);
