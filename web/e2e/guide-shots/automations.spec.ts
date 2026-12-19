// Shots for site/src/content/docs/guides/automations.mdx: the Automations
// page's Activity tab (each rule's runs this week), and the editor of a
// PR-event rule (PR Check Completed with its check-name and conclusion
// filters). The Configure tab and the cron editor are the landing page's
// itervox-automations and itervox-automation-editor captures.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { automationsMocks, automationsScenario } from './fixtures/automations';
import { hideTopBar } from './fixtures/agents';

const activity = (p: Page) => p.locator('#automations-panel-activity');

defineGuideShots('automations', [
  {
    slug: '01-activity',
    scenario: automationsScenario,
    mocks: automationsMocks,
    route: '/automations?tab=activity',
    viewport: { width: 1280, height: 1300 },
    ready: async (p) => {
      await expect(activity(p).getByTestId('automation-activity-qa-sweep')).toBeVisible();
      await expect(activity(p).getByTestId('automation-runs-red-checks')).toBeVisible();
      await hideTopBar(p);
    },
    crop: activity,
  },
  {
    slug: '02-pr-event-rule',
    scenario: automationsScenario,
    mocks: automationsMocks,
    route: '/automations?openAutomation=red-checks',
    viewport: { width: 1280, height: 1040 },
    ready: async (p) => {
      const dialog = p.getByRole('dialog');
      await expect(dialog.getByText('Check names', { exact: true })).toBeVisible();
      await expect(dialog.locator('#automation-trigger-select')).toHaveValue('pr_check_completed');
    },
    crop: (p) => p.getByRole('dialog'),
  },
]);
