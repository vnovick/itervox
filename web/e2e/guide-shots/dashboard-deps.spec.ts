// Shots for site/src/content/docs/guides/dashboard-deps.mdx: the Deps tab's
// graph (tracker, resolved and inferred edges; state and gating badges), a
// node's issue detail, the panel that dismisses an issue's inferred
// blockers, and the banner of an inferred cycle.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { BLOCKED, depsMocks as mocks, depsScenario } from './fixtures/deps';
import { INFERRED_TARGET, gatingScenario, inferredCycleScenario } from './fixtures/dashboard-deps';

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
  {
    slug: '03-dismiss-inferred',
    scenario: gatingScenario(),
    mocks,
    viewport: { width: 1440, height: 1400 },
    ready: async (p) => {
      await deps(p);
      await p.getByTestId('deps-graph-canvas').getByText(INFERRED_TARGET, { exact: true }).click();
      const panel = p.getByRole('dialog', { name: INFERRED_TARGET });
      await expect(panel).toBeVisible();
      // Clicking a node opens its issue panel and selects it in the graph;
      // close the panel to show the graph's own override control.
      await panel.getByRole('button', { name: 'Close panel' }).click();
      await expect(p.getByRole('dialog')).toHaveCount(0);
      await p.waitForTimeout(600);
      await expect(p.getByRole('dialog')).toHaveCount(0);
      await expect(p.getByRole('button', { name: 'Dismiss inferred blockers' })).toBeVisible();
    },
    crop: issues,
  },
  {
    slug: '04-inferred-cycle',
    scenario: inferredCycleScenario(),
    mocks,
    viewport: { width: 1440, height: 1400 },
    ready: async (p) => {
      await deps(p);
      await expect(p.getByTestId('deps-cycle-banner')).toBeVisible();
    },
    crop: issues,
  },
]);
