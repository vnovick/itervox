// Crew mode's activity: what each running agent is doing, read from the
// daemon's run-activity route, and an agent's sub-agents as holograms at
// its desk. Generic sample data; nothing talks to a daemon.

import { expect, type Page } from '@playwright/test';
import { defineGuideShotsCrewOff } from './shoot';
import { dashboardMocks, dashboardScenario } from '../guide-videos/fixtures/dashboard';
import type { MockApiHandle } from '../fixtures/mockApi';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const at = '2026-12-17T10:00:00Z';
const later = '2026-12-17T10:00:05Z';
const LOCAL = [
  { identifier: 'DEMO-RUN-1', backend: 'claude', profile: 'lead' },
  { identifier: 'DEMO-RUN-3', backend: 'codex', profile: 'implementer' },
  { identifier: 'DEMO-RUN-4', backend: 'opencode', profile: 'fixer' },
  { identifier: 'DEMO-RUN-5', backend: 'cursor', profile: 'researcher' },
  { identifier: 'DEMO-RUN-6', backend: 'omp', profile: 'writer' },
];
const remote = dashboardScenario.snapshot.running.find((r) => r.workerHost);

const scenario: typeof dashboardScenario = {
  ...dashboardScenario,
  snapshot: {
    ...dashboardScenario.snapshot,
    maxConcurrentAgents: 5,
    running: [
      // lastEvent is the agent's last message, as the daemon sends it.
      ...LOCAL.map((r) => makeRunningRow({ ...r, lastEvent: 'Working through the plan.' })),
      ...(remote ? [{ ...remote, lastEvent: 'Checking the tests against the plan.' }] : []),
    ],
  },
};

const activity = {
  runs: [
    {
      identifier: 'DEMO-RUN-1',
      runId: 'r1',
      kind: 'worker',
      lastTool: 'Task',
      lastToolAt: at,
      updatedAt: at,
      subagents: 3,
    },
    {
      identifier: 'DEMO-RUN-2',
      runId: 'r2',
      kind: 'reviewer',
      lastTool: 'Read',
      lastToolAt: at,
      updatedAt: at,
    },
    {
      identifier: 'DEMO-RUN-3',
      runId: 'r3',
      kind: 'worker',
      lastTool: 'apply_patch',
      lastToolAt: at,
      updatedAt: at,
    },
    {
      identifier: 'DEMO-RUN-4',
      runId: 'r4',
      kind: 'worker',
      lastTool: 'bash',
      lastToolAt: at,
      updatedAt: at,
    },
    {
      identifier: 'DEMO-RUN-5',
      runId: 'r5',
      kind: 'worker',
      lastTool: 'codebase_search',
      lastToolAt: at,
      updatedAt: at,
    },
    {
      identifier: 'DEMO-RUN-6',
      runId: 'r6',
      kind: 'worker',
      lastTool: 'read',
      lastToolAt: at,
      updatedAt: later,
    },
  ],
};

const mocks = (api: MockApiHandle) => {
  // Registered first: the first override for a URL wins.
  api.override(/\/api\/v1\/run-activity$/, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(activity) }),
  );
  dashboardMocks(api);
};

const sessions = (p: Page) => p.getByRole('region', { name: 'Running Sessions' });
const crewOn = async (p: Page) => {
  await expect(p.getByRole('region', { name: 'Issues' })).toBeVisible();
  await p.getByRole('button', { name: 'Crew' }).click();
  await expect(p.getByTestId('pixel-agent').first()).toBeVisible();
};

defineGuideShotsCrewOff('crew-activity', [
  {
    slug: 'a01-floor-activity',
    scenario,
    live: true,
    mocks,
    ready: async (p) => {
      await crewOn(p);
      await expect(p.getByTestId('floor-view')).toBeVisible();
      // The activity poll answers and the holograms bob into place.
      await p.waitForTimeout(1500);
    },
    crop: sessions,
  },
  {
    slug: 'a02-list-activity',
    scenario,
    live: true,
    mocks,
    ready: async (p) => {
      await crewOn(p);
      await p
        .getByRole('group', { name: 'Show running sessions as' })
        .getByRole('button', { name: 'List', exact: true })
        .click();
      await p.waitForTimeout(1200);
    },
    crop: sessions,
  },
]);
