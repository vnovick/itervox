// Shots for site/src/content/docs/guides/change-review.mdx: reading the PR
// diff side by side with a viewed tick, and the draft's Send to agent bar
// (no run is live) with Review the PR.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { installChangesData } from '../fixtures/tourData';
import { activeRunScenario, type Scenario } from '../fixtures/scenarios';
import { makeIssue } from '../../src/test/fixtures/issues';

const ID = 'DEMO-REV-1';
// An idle issue in review whose PR the Changes tab reads.
const scenario: Scenario = {
  ...activeRunScenario,
  snapshot: {
    ...activeRunScenario.snapshot,
    capabilities: [...(activeRunScenario.snapshot.capabilities ?? []), 'run_context'],
  },
  issues: [
    ...activeRunScenario.issues,
    makeIssue({ identifier: ID, title: 'Trim the greeting', state: 'In Review' }),
  ],
};
const dialog = (p: Page) => p.getByRole('dialog', { name: ID });
const VIEW = { width: 1440, height: 1000 };
const TALL = { width: 1440, height: 1400 };

async function openFile(p: Page) {
  const d = dialog(p);
  await d.getByRole('tab', { name: 'Changes' }).click();
  await d.getByRole('button', { name: /^M ?internal\/greeting\/greeting\.go/ }).click();
  await expect(d.getByRole('button', { name: 'Select line 10', exact: true })).toBeVisible();
}

async function draft(p: Page) {
  await openFile(p);
  const d = dialog(p);
  await d.getByRole('button', { name: 'Select line 10', exact: true }).click();
  await d.getByRole('button', { name: 'Select line 12', exact: true }).click({ modifiers: ['Shift'] });
  await d.getByRole('textbox', { name: 'Comment' }).fill('Name the fallback constant in the doc comment.');
  await d.getByRole('button', { name: 'Add to review' }).click();
  await d.getByRole('textbox', { name: 'Overall note' }).fill('Close; also cover blank names in the test.');
  await expect(d.getByTestId('review-draft-count')).toHaveText('1 comment');
}

defineGuideShots('change-review', [
  {
    slug: '01-read-the-diff',
    scenario,
    mocks: installChangesData,
    route: `/?issue=${ID}`,
    viewport: TALL,
    ready: async (p) => {
      await openFile(p);
      const d = dialog(p);
      await d.getByRole('button', { name: 'Side by side' }).click();
      await d.getByRole('checkbox', { name: 'Viewed internal/greeting/greeting_test.go' }).check();
      await d.getByRole('button', { name: /^M ?internal\/greeting\/greeting\.go/ }).click();
    },
    crop: (p) => dialog(p).getByRole('tabpanel'),
    pad: 2,
  },
  {
    slug: '02-send-to-agent',
    scenario,
    mocks: installChangesData,
    route: `/?issue=${ID}`,
    viewport: VIEW,
    ready: draft,
    crop: (p) => dialog(p).getByTestId('review-draft'),
  },
]);
