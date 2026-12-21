// Shots for site/src/content/docs/guides/github-issues.mdx: the board over
// a repository's issues (#n, state labels, a blocker phrase), and the
// Settings page's tracker states and tracker scope for GitHub.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { githubScenario as scenario, scopeMocks } from './fixtures/trackers';

const mocks = scopeMocks('github');
const issues = (p: Page) => p.getByRole('region', { name: 'Issues' });
const tracker = (p: Page) => p.locator('section[aria-labelledby="section-tracker"]');

// The sticky app header would float over a region scrolled to the top.
const unstick = (p: Page) =>
  p.addStyleTag({ content: '.sticky{position:static!important}' }).then(() => undefined);
const scopeCard = (p: Page) =>
  tracker(p)
    .getByRole('heading', { name: 'Tracker Scope' })
    .locator('xpath=ancestor::div[contains(@class,"border-t")][1]');
const statesCard = (p: Page) => tracker(p).locator(':scope > *').nth(1);

defineGuideShots('github-issues', [
  {
    slug: '01-board',
    scenario,
    mocks,
    ready: (p) => expect(issues(p).getByText('Send a receipt email after payment')).toBeVisible(),
    crop: issues,
  },
  {
    slug: '02-tracker-states',
    scenario,
    mocks,
    route: '/settings',
    viewport: { width: 1440, height: 1600 },
    ready: async (p) => {
      await expect(tracker(p).getByTestId('filter-summary')).toBeVisible();
      await unstick(p);
    },
    crop: statesCard,
  },
  {
    slug: '03-tracker-scope',
    scenario,
    mocks,
    route: '/settings',
    // One settings column, so the group builder has room (in the
    // three-column layout a group's card is wider than its column and is
    // cut off).
    viewport: { width: 740, height: 2600 },
    ready: async (p) => {
      await expect(tracker(p).getByTestId('filter-summary')).toBeVisible();
      await unstick(p);
    },
    crop: scopeCard,
  },
]);
