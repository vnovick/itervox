// Shots for site/src/content/docs/guides/evidence.mdx: an issue's Evidence
// tab (what ran, what was checked, who approved, the pull request), and its
// Who approved section on its own.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { ISSUE, mocks, scenario } from './fixtures/evidence';

const panel = (p: Page) => p.getByRole('dialog', { name: ISSUE });

async function openEvidence(p: Page) {
  await panel(p).getByRole('tab', { name: 'Evidence' }).click();
  await expect(panel(p).getByTestId('issue-evidence')).toBeVisible();
  await expect(panel(p).getByTestId('evidence-approval').first()).toBeVisible();
  // The tab's last line names the caller's scope with "a" before a vowel
  // ("Shown as a admin sees it"); the guide says the same in words.
  await p.addStyleTag({ content: '[data-testid="issue-evidence"] > p:last-child{display:none}' });
}

defineGuideShots('evidence', [
  {
    slug: '01-evidence-tab',
    scenario,
    mocks,
    route: `/?issue=${ISSUE}`,
    // A window about as tall as the report, so the panel ends with it.
    viewport: { width: 960, height: 870 },
    ready: openEvidence,
    crop: panel,
  },
  {
    slug: '02-who-approved',
    scenario,
    mocks,
    route: `/?issue=${ISSUE}`,
    viewport: { width: 960, height: 1500 },
    ready: openEvidence,
    crop: (p) => panel(p).getByRole('region', { name: 'Who approved' }),
    pad: 6,
  },
]);
