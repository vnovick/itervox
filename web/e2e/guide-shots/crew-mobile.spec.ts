// Crew mode on a phone (390×844, the mobile UI suite's iPhone 14 width).

import { expect, type Page } from '@playwright/test';
import { defineGuideShotsCrewOff } from './shoot';
import { dashboardMocks, dashboardScenario, RUNNING } from '../guide-videos/fixtures/dashboard';
import { crewAgentsMocks, crewAgentsScenario } from './fixtures/crewAgents';

const PHONE = { width: 390, height: 844 };
/** Tall enough that a cropped panel is never under the sticky top bar. */
const TALL = { width: 390, height: 2600 };

// The header's Crew button is in the overflow on a phone: turn crew mode on
// by its saved setting instead.
const crewOn = async (p: Page) => {
  await p.evaluate(() => {
    localStorage.setItem('itervox.crewMode', '1');
  });
  await p.reload();
  await expect(p.getByRole('main')).toBeVisible();
  await expect(p.getByTestId('pixel-agent').first()).toBeVisible();
  // Let the first snapshot settle before the capture.
  await p.waitForTimeout(800);
};
const sessions = (p: Page) => p.getByRole('region', { name: 'Running Sessions' });

defineGuideShotsCrewOff('crew-mobile', [
  {
    slug: 'm01-dashboard',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: PHONE,
    ready: crewOn,
  },
  {
    slug: 'm02-floor',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: TALL,
    ready: async (p) => {
      await crewOn(p);
      await expect(p.getByTestId('floor-view')).toBeVisible();
      await expect(p.locator('canvas[data-orientation="portrait"]')).toBeVisible();
    },
    crop: sessions,
  },
  {
    slug: 'm03-floor-folded',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: TALL,
    ready: async (p) => {
      await crewOn(p);
      await p.getByRole('button', { name: 'Collapse Running Sessions' }).click();
      await expect(p.getByTestId('crew-strip')).toBeVisible();
    },
    crop: sessions,
  },
  {
    slug: 'm04-board',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: TALL,
    ready: async (p) => {
      await crewOn(p);
      await p.getByRole('region', { name: 'Issues' }).scrollIntoViewIfNeeded();
    },
    crop: (p) => p.getByRole('region', { name: 'Issues' }),
  },
  {
    slug: 'm05-agents',
    scenario: crewAgentsScenario,
    live: true,
    mocks: crewAgentsMocks,
    viewport: TALL,
    route: '/agents',
    ready: async (p) => {
      await crewOn(p);
      await expect(p.getByTestId('crew-card').first()).toBeVisible();
    },
    crop: (p) => p.getByTestId('crew-roster'),
  },
  {
    slug: 'm06-now',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: PHONE,
    route: `/?issue=${RUNNING}`,
    ready: async (p) => {
      await crewOn(p);
      await expect(p.getByTestId('issue-now-panel')).toBeVisible();
    },
    crop: (p) => p.getByTestId('issue-now-panel'),
  },
]);
