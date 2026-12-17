// Shots for site/src/content/docs/guides/dashboard-deps.mdx: the Deps tab's
// graph (tracker, resolved and inferred edges; state and gating badges) and
// a node's issue detail.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { BLOCKED, depsMocks as mocks, depsScenario } from './fixtures/deps';

const scenario = depsScenario();
const issues = (p: Page) => p.getByRole('region', { name: 'Issues' });

async function deps(p: Page) {
  await issues(p).getByRole('button', { name: 'Deps', exact: true }).click();
  await expect(p.getByTestId('deps-graph-canvas')).toBeVisible();
  await p.waitForTimeout(800);
}

defineGuideShots('dashboard-deps', [
  {
    slug: '01-graph',
    scenario,
    mocks,
    viewport: { width: 1440, height: 1300 },
    ready: deps,
    crop: issues,
  },
  {
    slug: '02-node-opens-the-issue',
    scenario,
    mocks,
    ready: async (p) => {
      await deps(p);
      await p.getByTestId('deps-graph-canvas').getByText(BLOCKED, { exact: true }).click();
      await expect(p.getByRole('dialog', { name: BLOCKED })).toBeVisible();
    },
  },
]);
