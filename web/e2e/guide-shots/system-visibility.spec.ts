// Shots for site/src/content/docs/guides/system-visibility.mdx: a run's
// resource use in the issue view's Now panel, its Activity audit, and the
// low-disk warning on the dashboard. Data: the visual tour's system fixtures,
// with documentation-range remote addresses.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import {
  SYSTEM_ACTIVITY,
  SYSTEM_STATUS,
  installRunContextData,
  installSystemVisibilityData,
} from '../fixtures/tourData';
import type { MockApiHandle } from '../fixtures/mockApi';
import { activeRunScenario, type Scenario } from '../fixtures/scenarios';
import { json } from './fixtures/common';

const scenario: Scenario = {
  ...activeRunScenario,
  snapshot: {
    ...activeRunScenario.snapshot,
    projectName: 'acme/shop',
    capabilities: [
      ...(activeRunScenario.snapshot.capabilities ?? []),
      'run_context',
      'dispatch_pause',
      'system_visibility',
    ],
    system: (() => {
      const sys = SYSTEM_STATUS(3.2);
      sys.machine.disk.path = '/work/itervox-workspaces';
      return sys;
    })(),
  },
};

// RFC 5737 documentation addresses instead of real service addresses.
function activity(api: MockApiHandle): void {
  api.override(/\/api\/v1\/issues\/[^/]+\/activity(\?|$)/, (route) => {
    const id = decodeURIComponent(
      new URL(route.request().url()).pathname.split('/issues/')[1]?.replace('/activity', '') ?? '',
    );
    const body = JSON.stringify(SYSTEM_ACTIVITY(id))
      .replaceAll('160.79.104.10', '203.0.113.10')
      .replaceAll('140.82.112.3', '198.51.100.7')
      .replaceAll('/home/dev/', '/work/');
    return route.fulfill(json(JSON.parse(body)));
  });
  installSystemVisibilityData(api);
}

const now = (p: Page) => p.getByTestId('focus-now');
const VIEW = { width: 1440, height: 1200 };

defineGuideShots('system-visibility', [
  {
    slug: '01-run-resources',
    scenario,
    mocks: activity,
    route: '/focus/DEMO-RUN-1',
    viewport: VIEW,
    ready: (p) => expect(p.getByRole('list', { name: 'Resource use' })).toBeVisible(),
    crop: (p) => p.getByRole('list', { name: 'Resource use' }).locator('..'),
    pad: 4,
  },
  {
    slug: '02-activity-audit',
    scenario,
    mocks: activity,
    route: '/focus/DEMO-RUN-1',
    viewport: VIEW,
    ready: async (p) => {
      await now(p).getByRole('button', { name: /Activity/ }).click();
      await expect(p.getByTestId('activity-mode')).toHaveText('sampled');
    },
    crop: (p) => p.getByTestId('activity-mode').locator('xpath=ancestor::section[1]'),
  },
  {
    slug: '03-low-disk',
    scenario,
    mocks: installRunContextData,
    viewport: { width: 1280, height: 860 },
    live: true,
    ready: (p) => expect(p.getByTestId('system-health-disk')).toBeVisible(),
    crop: (p) => p.getByTestId('system-health-disk'),
    pad: 16,
  },
]);
