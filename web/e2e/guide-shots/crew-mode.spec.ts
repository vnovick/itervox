// Crew mode, off and on, on the dashboard the site videos use.

import { expect, type Page } from '@playwright/test';
import { defineGuideShotsCrewOff } from './shoot';
import { dashboardMocks, dashboardScenario, RUNNING } from '../guide-videos/fixtures/dashboard';
import { crewAgentsMocks, crewAgentsScenario } from './fixtures/crewAgents';

const crewOn = async (p: Page) => {
  await p.getByRole('button', { name: 'Crew' }).click();
  await expect(p.getByTestId('pixel-agent').first()).toBeVisible();
};
const issues = (p: Page) => p.getByRole('region', { name: 'Issues' });
const ready = (p: Page) => expect(issues(p)).toBeVisible();
// The List rows say how long ago each run was last active: from now, not
// from the fixtures' fixed clock.
const freshScenario = {
  ...dashboardScenario,
  snapshot: {
    ...dashboardScenario.snapshot,
    running: dashboardScenario.snapshot.running.map((r) => ({
      ...r,
      lastEventAt: new Date(Date.now() - 15_000).toISOString(),
    })),
  },
};

defineGuideShotsCrewOff('crew-mode', [
  {
    // The top bar with Crew on: the button that turns crew mode on and off.
    slug: '00-crew-button',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
    },
    crop: (p) => p.locator('header').first(),
  },
  { slug: '01-dashboard-off', scenario: dashboardScenario, mocks: dashboardMocks, ready },
  {
    slug: '02-dashboard-crew',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
    },
  },
  {
    slug: '03-board-off',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await issues(p).scrollIntoViewIfNeeded();
    },
    crop: issues,
  },
  {
    slug: '04-board-crew',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await issues(p).scrollIntoViewIfNeeded();
    },
    crop: issues,
  },
  {
    // Crew mode shows the running sessions as the Floor (the List switch
    // brings the rows back); the board stays below.
    slug: '05-floor',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await expect(p.getByTestId('floor-view')).toBeVisible();
    },
    crop: (p) => p.getByRole('region', { name: 'Running Sessions' }),
  },
  {
    slug: '05b-floor-and-board',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: { width: 1280, height: 1900 },
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await p.getByRole('region', { name: 'Running Sessions' }).evaluate((el) => {
        el.scrollIntoView({ block: 'start' });
        window.scrollBy(0, -88); // clear the sticky top bar
      });
    },
  },
  {
    // Folded, the Floor keeps a strip of small agents and the board comes
    // up: what a 1280×800 screen shows.
    slug: '05c-floor-folded',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    viewport: { width: 1280, height: 800 },
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await p.getByRole('button', { name: 'Collapse Running Sessions' }).click();
      await expect(p.getByTestId('crew-strip')).toBeVisible();
      await p.getByRole('region', { name: 'Running Sessions' }).evaluate((el) => {
        el.scrollIntoView({ block: 'start' });
        window.scrollBy(0, -88); // clear the sticky top bar
      });
    },
  },
  {
    slug: '05d-board-folded',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await p.getByRole('button', { name: 'Collapse Issues' }).click();
      await expect(p.getByRole('list', { name: 'Issues per column' })).toBeVisible();
    },
    crop: issues,
  },
  {
    slug: '06-running-crew',
    scenario: freshScenario,
    live: true,
    mocks: dashboardMocks,
    ready: async (p) => {
      await ready(p);
      await crewOn(p);
      await p
        .getByRole('group', { name: 'Show running sessions as' })
        .getByRole('button', { name: 'List' })
        .click();
    },
    crop: (p) => p.getByRole('region', { name: 'Running Sessions' }),
  },
  {
    slug: '07-now-crew',
    scenario: dashboardScenario,
    live: true,
    mocks: dashboardMocks,
    route: `/?issue=${RUNNING}`,
    ready: async (p) => {
      // The dialog covers the top bar: turn crew mode on by its saved setting.
      await p.evaluate(() => localStorage.setItem('itervox.crewMode', '1'));
      await p.reload();
      await expect(p.getByTestId('issue-now-panel')).toBeVisible();
      await expect(p.getByTestId('pixel-agent').first()).toBeVisible();
    },
    crop: (p) => p.getByRole('dialog', { name: RUNNING }),
  },
  {
    slug: '08-agents-crew',
    scenario: crewAgentsScenario,
    live: true,
    mocks: crewAgentsMocks,
    route: '/agents',
    // Tall enough that the roster fits under the sticky top bar.
    viewport: { width: 1280, height: 1500 },
    ready: async (p) => {
      await p.evaluate(() => localStorage.setItem('itervox.crewMode', '1'));
      await p.reload();
      await expect(p.getByTestId('crew-card').first()).toBeVisible();
      await expect(p.getByText('Runs').first()).toBeVisible();
    },
    crop: (p) => p.getByTestId('crew-roster'),
  },
  {
    slug: '09-agents-off',
    scenario: crewAgentsScenario,
    live: true,
    mocks: crewAgentsMocks,
    route: '/agents',
    viewport: { width: 1280, height: 1500 },
    ready: async (p) => {
      await expect(p.getByTestId('profile-record-reviewer')).toBeVisible();
      await expect(p.getByTestId('crew-roster')).toHaveCount(0);
    },
    crop: (p) => p.locator('section[aria-labelledby="section-profiles"]'),
  },
]);
