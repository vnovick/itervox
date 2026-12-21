// Shots for site/src/content/docs/guides/hub.mdx (and slack.mdx): the hub's
// project list, a project's dashboard through the hub, and the
// notification settings.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { hubMocks, shopScenario } from './fixtures/hub';

const VIEW = { width: 1280, height: 860 };

defineGuideShots('hub', [
  {
    slug: '01-projects',
    scenario: shopScenario,
    mocks: hubMocks,
    route: '/hub/',
    viewport: { width: 1280, height: 312 },
    ready: async (p) => {
      await expect(p.getByText('acme-docs', { exact: true }).first()).toBeVisible();
      await expect(p.getByText('Open dashboard').first()).toBeVisible();
    },
  },
  {
    slug: '02-project-through-the-hub',
    scenario: shopScenario,
    mocks: hubMocks,
    route: '/hub/p/acme-shop/',
    viewport: VIEW,
    live: true,
    ready: (p) => expect(p.getByText('Running Sessions')).toBeVisible(),
  },
  {
    slug: '03-notifications',
    scenario: shopScenario,
    mocks: hubMocks,
    route: '/hub/?view=notifications',
    viewport: { width: 1280, height: 760 },
    ready: (p) => expect(p.getByText(/Send test/).first()).toBeVisible(),
  },
]);
